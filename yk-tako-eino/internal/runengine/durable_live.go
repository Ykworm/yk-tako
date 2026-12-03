package runengine

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"gorm.io/gorm"
)

// 帧和令牌在 Postgres 模式放 Redis（tk:runlive / tk:runepoch）。
// durable 没有 Redis，改放这两张表。过期不扫，读的时候看 expires_at。
// 时间写成 UTC 的 'YYYY-MM-DD HH:MM:SS'，字符串顺序就是时间顺序。

const durableTimeLayout = "2006-01-02 15:04:05"

type durableLiveFrame struct {
	RunID     string `gorm:"primaryKey;column:run_id"`
	Off       int64  `gorm:"primaryKey;column:off"`
	Body      string `gorm:"not null"`
	ExpiresAt string `gorm:"not null;column:expires_at;index"`
}

func (durableLiveFrame) TableName() string { return "durable_live_frames" }

type durableEpoch struct {
	RunID     string `gorm:"primaryKey;column:run_id"`
	Epoch     int64  `gorm:"not null"`
	ExpiresAt string `gorm:"not null;column:expires_at"`
}

func (durableEpoch) TableName() string { return "durable_run_epochs" }

func durableStamp(t time.Time) string {
	return t.UTC().Format(durableTimeLayout)
}

func durableRunliveStartTx(tx *gorm.DB, lease time.Duration, runID RunID, epoch int64, startJSON string) error {
	exp := durableStamp(time.Now().Add(lease))
	id := string(runID)
	if err := tx.Exec(`DELETE FROM durable_live_frames WHERE run_id = ?`, id).Error; err != nil {
		return err
	}
	if err := tx.Exec(`DELETE FROM durable_run_epochs WHERE run_id = ?`, id).Error; err != nil {
		return err
	}
	if err := tx.Create(&durableEpoch{RunID: id, Epoch: epoch, ExpiresAt: exp}).Error; err != nil {
		return err
	}
	return tx.Create(&durableLiveFrame{RunID: id, Off: 1, Body: startJSON, ExpiresAt: exp}).Error
}

func (s *Store) durableReadFrames(ctx context.Context, runID RunID, from, w int) (frames []Frame, nextOffset int, exists bool, err error) {
	frames = []Frame{}
	nextOffset = from
	now := durableStamp(time.Now())
	var n int64
	if err = s.db.WithContext(ctx).Model(&durableLiveFrame{}).
		Where("run_id = ? AND expires_at > ?", string(runID), now).
		Count(&n).Error; err != nil {
		return frames, nextOffset, false, err
	}
	exists = n > 0
	if w <= 0 || !exists {
		return frames, nextOffset, exists, nil
	}
	var rows []durableLiveFrame
	if err = s.db.WithContext(ctx).
		Where("run_id = ? AND expires_at > ? AND off > ?", string(runID), now, from).
		Order("off").Limit(w).Find(&rows).Error; err != nil {
		return nil, 0, false, err
	}
	for _, row := range rows {
		var f Frame
		if err = json.Unmarshal([]byte(row.Body), &f); err != nil {
			return nil, 0, false, err
		}
		f.EventOffset = int(row.Off)
		frames = append(frames, f)
		nextOffset = int(row.Off)
	}
	return frames, nextOffset, exists, nil
}

func (s *Store) durableAppendFrame(ctx context.Context, runID RunID, epoch int64, frame Frame) (bool, error) {
	body, err := json.Marshal(frame)
	if err != nil {
		return false, err
	}
	accepted := false
	err = s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var ep durableEpoch
		q := tx.Where("run_id = ?", string(runID)).Take(&ep)
		if errors.Is(q.Error, gorm.ErrRecordNotFound) {
			return nil
		}
		if q.Error != nil {
			return q.Error
		}
		if ep.Epoch != epoch || ep.ExpiresAt <= durableStamp(time.Now()) {
			return nil
		}
		var maxOff int64
		if err := tx.Raw(`SELECT COALESCE(MAX(off), 0) FROM durable_live_frames WHERE run_id = ?`, string(runID)).
			Scan(&maxOff).Error; err != nil {
			return err
		}
		accepted = true
		return tx.Create(&durableLiveFrame{
			RunID: string(runID), Off: maxOff + 1, Body: string(body), ExpiresAt: ep.ExpiresAt,
		}).Error
	})
	return accepted, err
}

func (s *Store) durableFinish(ctx context.Context, runID RunID, terminalJSON string) (int, error) {
	off := 0
	err := s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var maxOff int64
		if err := tx.Raw(`SELECT COALESCE(MAX(off), 0) FROM durable_live_frames WHERE run_id = ?`, string(runID)).
			Scan(&maxOff).Error; err != nil {
			return err
		}
		off = int(maxOff + 1)
		exp := durableStamp(time.Now().Add(s.ttl))
		if err := tx.Create(&durableLiveFrame{
			RunID: string(runID), Off: maxOff + 1, Body: terminalJSON, ExpiresAt: exp,
		}).Error; err != nil {
			return err
		}
		if err := tx.Exec(`UPDATE durable_live_frames SET expires_at = ? WHERE run_id = ?`, exp, string(runID)).Error; err != nil {
			return err
		}
		return tx.Exec(`DELETE FROM durable_run_epochs WHERE run_id = ?`, string(runID)).Error
	})
	return off, err
}

func (s *Store) durableSeedResume(ctx context.Context, runID RunID, epoch int64, frameJSON string) error {
	exp := durableStamp(time.Now().Add(s.leaseTTL))
	return s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := tx.Exec(`DELETE FROM durable_live_frames WHERE run_id = ?`, string(runID)).Error; err != nil {
			return err
		}
		if err := tx.Exec(`DELETE FROM durable_run_epochs WHERE run_id = ?`, string(runID)).Error; err != nil {
			return err
		}
		if err := tx.Create(&durableEpoch{RunID: string(runID), Epoch: epoch, ExpiresAt: exp}).Error; err != nil {
			return err
		}
		return tx.Create(&durableLiveFrame{RunID: string(runID), Off: 1, Body: frameJSON, ExpiresAt: exp}).Error
	})
}

func (s *Store) durableRenewEpoch(ctx context.Context, runID RunID, epoch int64) (bool, error) {
	exp := durableStamp(time.Now().Add(s.leaseTTL))
	now := durableStamp(time.Now())
	res := s.db.WithContext(ctx).Exec(
		`UPDATE durable_run_epochs SET expires_at = ? WHERE run_id = ? AND epoch = ? AND expires_at > ?`,
		exp, string(runID), epoch, now)
	if res.Error != nil {
		return false, res.Error
	}
	if res.RowsAffected == 0 {
		return false, nil
	}
	err := s.db.WithContext(ctx).Exec(
		`UPDATE durable_live_frames SET expires_at = ? WHERE run_id = ?`,
		exp, string(runID)).Error
	return err == nil, err
}
