package runengine

import (
	"context"
	"errors"
	"time"
)

var (
	errFlowNotFound         = ErrFlowV2NotFound
	errFlowCallNotFound     = errors.New("flow_call_not_found")
	errFlowStateConflict    = ErrFlowV2StateConflict
	errFlowBadCursor        = ErrFlowV2CursorInvalid
	errFlowCreateUsed       = errors.New("flow_create_key_used")
	errFlowIncidentStale    = errors.New("flow_incident_stale")
	errFlowRepublishState   = errors.New("flow_republish_state")
)

func (s *Store) ReconcilePendingResultPublish(ctx context.Context) error {
	stale := 2 * s.leaseTTL
	if stale <= 0 {
		stale = 2 * time.Minute
	}
	if err := s.db.WithContext(ctx).Exec(
		`UPDATE flow_runs SET result_publish_status='pending', updated_at=now()
		 WHERE result_publish_status='publishing' AND updated_at < now()-make_interval(secs=>?)`, stale.Seconds()).Error; err != nil {
		return err
	}
	var flows []FlowRun
	if err := s.db.WithContext(ctx).Raw(
		`SELECT id,tenant_id FROM flow_runs WHERE status='succeeded' AND result_publish_status='pending'
		 AND deleted_at IS NULL ORDER BY updated_at LIMIT 16`).Scan(&flows).Error; err != nil {
		return err
	}
	for _, f := range flows {
		changed, _, err := s.publishFlowResult(ctx, f.ID)
		if err != nil {
			continue
		}
		if changed {
			s.PublishEvent(ctx, f.TenantID, FlowEventStreamFlowsChanged, f.ID)
		}
	}
	return nil
}

func (s *Store) RunExecutionMode(ctx context.Context, runID RunID) (string, error) {
	var mode string
	if err := s.db.WithContext(ctx).Raw(`SELECT execution_mode FROM runs WHERE id=?`, runID).Scan(&mode).Error; err != nil {
		return "", err
	}
	if mode == "" {
		return runModeAgent, nil
	}
	return mode, nil
}

func newFlowID() (string, error) { return newRowID("fl_") }
