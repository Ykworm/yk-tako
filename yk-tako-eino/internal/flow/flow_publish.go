// 本文件是 Flow 终态结果的发布器（方案真源 = doc/89 §2.1/§2.2）。
//
// 业务链路：Flow succeeded 的终态事务（flow_steps.go flowFinishSucceeded）同事务置
// result_publish_status='pending' → 本文件把它发布成项目 content/ 下一个人话命名的
// .md 文件（元信息头 + 正文：终值 JSON 顶层非空字符串 report_md 用它，否则 pretty-printed
// JSON 兜底）→ published + result_path；写盘失败落 blocked + result_publish_error，
// 等详情页「重新发布」（POST /api/flows/:id/republish → pending，reconcile 领走）。
//
// 多副本纪律（AGENTS.md「闸放数据库不放进程」）：并发双发布的防重靠单行 CAS
// （pending/blocked → publishing 的 UPDATE，RowsAffected 就是闸），不是靠进程互斥；
// 两个副本同时 reconcile 也只有一个能抢到。幂等靠文件头第 3 行
// `Flow: \`<flowId>\“ 的逐字比对——同一 flowId 的文件已存在 = 已发布，直接置
// published 复用该路径，不重复建文件。文件写入走 atomicWriteFile（temp+rename），
// 读者只见完整旧版或完整新版。
package flow

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"
	"yk-tako-eino/internal/runengine"
)

// errFlowResultNameExhausted：同日同标题的候选名 -1…-99 全被别的 Flow（或无 flowId 头
// 的用户文件）占住。落 blocked 等人工处理（挪走文件后 republish），不无限递增。
var errFlowResultNameExhausted = errors.New("结果文件名候选耗尽（-99）")

// flowResultHeaderIDRE 从已发布文件的头里找回 flowId（doc/89 §2.2：第 3 行
// `Flow: \`<flowId>\“）。幂等判定与「这份文件是不是本 Flow 发的」都靠它。
var flowResultHeaderIDRE = regexp.MustCompile("(?m)^Flow: `(fl_[0-9A-Za-z]+)`")

// fileRefLogText 是交付 run 的 file_ref 日志行 text（doc/89 §2.3，键序 path→title 即契约）。
// 已发布写 {"path":…,"title":…}；未发布（pending/blocked/空，罕见竞态）只写 {"status":"pending"}，
// 前端不渲染文件行，reply 照常说明结果在详情页。
type fileRefLogText struct {
	Path   string `json:"path,omitempty"`
	Title  string `json:"title,omitempty"`
	Status string `json:"status,omitempty"`
}

// flowResultTitle 把 Flow 目标变成文件标题（doc/89 §2.2）：truncateTitle 截 80 字
// （与会话标题、Flow 卡同一来源，三处一致）→ 删掉文件名非法字符（路径分隔符、跨平台
// 保留字、反引号）与控制字符 → 连续空白合一并 trim → 去点开头（. 开头是隐藏文件）；
// 空结果回退 flow-result。标题永不进路径分隔符——物理路径永远由程序从 content 根拼出。
func flowResultTitle(goal string) string {
	title := runengine.TruncateTitle(goal)
	var b strings.Builder
	space := false
	for _, r := range title {
		if r < 0x20 || r == 0x7f {
			space = true
			continue
		}
		switch r {
		case '/', '\\', ':', '*', '?', '"', '<', '>', '|', '`':
			space = true
			continue
		}
		if r == ' ' || r == '\t' {
			space = true
			continue
		}
		if b.Len() == 0 && space {
			space = false // 前导空白不变成分隔符，直接丢弃
		}
		if space && b.Len() > 0 {
			b.WriteByte(' ')
		}
		space = false
		b.WriteRune(r)
	}
	out := strings.TrimLeft(b.String(), ".")
	out = strings.TrimSpace(out)
	if out == "" {
		return "flow-result"
	}
	return out
}

// flowResultFileName 是发布文件的逻辑路径：<完成日本地日期>-<标题>.md（doc/89 §2.2）。
// 日期取 finishedAt 的本地日期（与 finishedAt 展示口径一致，不做 UTC 换算）。
func flowResultFileName(finishedAt time.Time, title string) string {
	return finishedAt.Format("2006-01-02") + "-" + title + ".md"
}

// flowResultMarkdown 生成发布文件的全部字节（doc/89 §2.2，两段）：
//
//  1. 固定元信息头（字节逐字钉住——第 3 行的 flowId 是幂等判定与溯源的依据）；
//  2. 正文：终值先过 parseStrictJSONText（与终态事务同一严格校验）；顶层对象的非空
//     字符串 report_md 用它（脚本作者的人话报告约定），否则 ```json 代码块包
//     MarshalIndent 全量兜底——任何形状的结果都能落成文件，只是好看程度不同。
func flowResultMarkdown(f FlowRun) ([]byte, error) {
	if f.FinalResult == nil || *f.FinalResult == "" {
		return nil, fmt.Errorf("flow %s 没有最终结果，不能发布", f.ID)
	}
	v, _, err := parseStrictJSONText(*f.FinalResult, flowMaxJSONDepth)
	if err != nil {
		return nil, fmt.Errorf("flow %s 最终结果不是合法 JSON：%w", f.ID, err)
	}
	body := ""
	if m, ok := v.(map[string]any); ok {
		if rm, ok := m["report_md"].(string); ok && strings.TrimSpace(rm) != "" {
			body = strings.TrimSpace(rm)
		}
	}
	if body == "" {
		pretty, err := json.MarshalIndent(v, "", "  ")
		if err != nil {
			return nil, fmt.Errorf("flow %s 结果编码失败：%w", f.ID, err)
		}
		body = "```json\n" + string(pretty) + "\n```"
	}
	finishedAt := time.Now()
	if f.FinishedAt != nil && !f.FinishedAt.IsZero() {
		finishedAt = *f.FinishedAt
	}
	// 目标原文单行化（换行/制表折成空格），保证头 5 行结构不被 goal 里的换行打破。
	goal := strings.Join(strings.Fields(f.Goal), " ")
	return []byte("# " + flowResultTitle(f.Goal) + "\n\n" +
		"Flow: `" + f.ID + "`\n" +
		"目标: " + goal + "\n" +
		"终态: " + f.Status + "\n" +
		"完成时间: " + finishedAt.Format(time.RFC3339) + "\n" +
		"来源 run: `" + string(f.SourceRunID) + "`\n\n" +
		"---\n\n" +
		body + "\n"), nil
}

// flowResultUniqueName 从候选基名起步找空位（doc/89 §2.2 同日同名冲突规则）：
// taken(name) 返回 (头里的 flowId, 是否已存在)；已存在且 flowId 相同 = 本 Flow 已发布
// （幂等，already=true）；已存在但不同（或没有 flowId 头，那是用户文件）→ 追加 -2、-3…
// 永不覆盖已有文件。99 个候选全占 → errFlowResultNameExhausted（落 blocked）。
func flowResultUniqueName(taken func(name string) (string, bool), base, flowID string) (name string, already bool, err error) {
	const maxCandidates = 99
	stem := strings.TrimSuffix(base, ".md")
	for i := 1; i <= maxCandidates; i++ {
		candidate := base
		if i > 1 {
			candidate = fmt.Sprintf("%s-%d.md", stem, i)
		}
		id, exists := taken(candidate)
		if !exists {
			return candidate, false, nil
		}
		if id == flowID {
			return candidate, true, nil
		}
	}
	return "", false, errFlowResultNameExhausted
}

type flowPublicationAdmission struct {
	flow       FlowRun
	epoch      int64
	contentDir string
}

// publishFlowResult 把 succeeded Flow 的结果发布进项目 content/（doc/89 §2.1、doc/92 §13.1）。
// 新领取只允许 pending；publishing 仅同 flow:<id> 标记且同 epoch 时续跑。共享 flock 在
// 准入事务提交前取得，跨过文件写入，直到带 epoch 的最终状态事务提交后才释放。
func (s *Store) publishFlowResult(ctx context.Context, flowID string) (changed bool, path string, err error) {
	admission, unlock, err := s.admitFlowPublication(ctx, flowID)
	if err != nil {
		return false, "", err
	}
	if unlock != nil {
		defer unlock()
	}
	if admission == nil {
		return false, "", nil
	}
	f, epoch := admission.flow, admission.epoch
	md, cause := flowResultMarkdown(f)
	if cause != nil {
		return s.finishFlowPublication(ctx, f, epoch, "", cause)
	}
	finishedAt := time.Now()
	if f.FinishedAt != nil && !f.FinishedAt.IsZero() {
		finishedAt = *f.FinishedAt
	}
	base := flowResultFileName(finishedAt, flowResultTitle(f.Goal))
	taken := func(name string) (string, bool) {
		b, readErr := os.ReadFile(filepath.Join(admission.contentDir, name))
		if readErr != nil {
			return "", false
		}
		m := flowResultHeaderIDRE.FindSubmatch(b)
		if m == nil {
			return "", true
		}
		return string(m[1]), true
	}
	name, already, cause := flowResultUniqueName(taken, base, f.ID)
	if cause != nil {
		return s.finishFlowPublication(ctx, f, epoch, "", cause)
	}
	if !already {
		if cause = runengine.AtomicWriteFile(filepath.Join(admission.contentDir, name), md, 0o644); cause != nil {
			return s.finishFlowPublication(ctx, f, epoch, "", cause)
		}
	}
	return s.finishFlowPublication(ctx, f, epoch, name, nil)
}

// admitFlowPublication 按 workspace 行 → advisory → flock → Flow 的顺序受理发布。
// 锁忙/活写者/别人的有效标记都保持 pending；publishing 的标记丢失或冲突落 blocked。
func (s *Store) admitFlowPublication(ctx context.Context, flowID string) (*flowPublicationAdmission, func(), error) {
	var admission *flowPublicationAdmission
	var unlock func()
	err := s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var f FlowRun
		if err := tx.Where("id = ? AND deleted_at IS NULL", flowID).Take(&f).Error; err != nil {
			return err
		}
		if f.Status != flowStatusSucceeded || (f.ResultPublishStatus != flowPublishPending && f.ResultPublishStatus != flowPublishPublishing) {
			return nil
		}
		var ws runengine.Workspace
		if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).Where("id = ?", f.WorkspaceID).Take(&ws).Error; err != nil {
			return err
		}
		if err := runengine.LockWorkspacePublicationTx(tx, f.WorkspaceID); err != nil {
			return err
		}
		contentDir, _, err := runengine.EnsureProjectLayout(s.core.WorkspaceRoot(), f.TenantID, f.WorkspaceID)
		if err != nil {
			return err
		}
		lockPath, err := runengine.WorkspacePublicationLockPath(s.core.WorkspaceRoot(), f.TenantID, f.WorkspaceID)
		if err != nil {
			return err
		}
		unlock, err = runengine.LockWorkspacePublicationFile(lockPath)
		if err != nil {
			return err
		}
		if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).Where("id = ?", flowID).Take(&f).Error; err != nil {
			return err
		}
		if f.Status != flowStatusSucceeded || (f.ResultPublishStatus != flowPublishPending && f.ResultPublishStatus != flowPublishPublishing) {
			return nil
		}
		var flowEpoch int64
		if err := tx.Raw(`SELECT publication_epoch FROM flow_runs WHERE id = ?`, flowID).Scan(&flowEpoch).Error; err != nil {
			return err
		}
		mark := ws.PublicationOrchestrationID
		if mark != "" && !strings.HasPrefix(mark, "flow:") {
			return nil
		}
		if mark != "" {
			otherID := strings.TrimPrefix(mark, "flow:")
			var other struct {
				Status string
				Epoch  int64 `gorm:"column:publication_epoch"`
			}
			err := tx.Raw(`SELECT result_publish_status AS status, publication_epoch FROM flow_runs WHERE id = ?`, otherID).Scan(&other).Error
			if err != nil {
				return err
			}
			stale := other.Status != flowPublishPublishing || other.Epoch != ws.PublicationEpoch
			if stale {
				if err := runengine.ClearPublicationMarkTx(tx, ws.ID, mark, ws.PublicationEpoch); err != nil {
					return err
				}
				mark, ws.PublicationEpoch = "", 0
			}
		}
		var live int64
		if err := tx.Raw(`SELECT COUNT(*) FROM runs WHERE workspace_id = ? AND status = 'running' AND lease_until > now()`, ws.ID).Scan(&live).Error; err != nil {
			return err
		}
		if live == 0 {
			live, err = runengine.CountLiveFlowWritersTx(tx, ws.ID)
			if err != nil {
				return err
			}
		}
		if live > 0 {
			return nil
		}
		ownMark := "flow:" + flowID
		if f.ResultPublishStatus == flowPublishPublishing {
			switch {
			case mark == ownMark && ws.PublicationEpoch == flowEpoch:
				admission = &flowPublicationAdmission{flow: f, epoch: flowEpoch, contentDir: contentDir}
				return nil
			case mark == "":
				return s.blockFlowPublishingTx(tx, flowID, "发布标记丢失，请重新发布")
			default:
				return s.blockFlowPublishingTx(tx, flowID, "发布标记冲突，请重新发布")
			}
		}
		if mark != "" {
			return nil
		}
		epoch := ws.PublicationEpoch + 1
		res := tx.Model(&FlowRun{}).
			Where("id = ? AND result_publish_status = 'pending'", flowID).
			Updates(map[string]any{
				"result_publish_status": flowPublishPublishing,
				"result_publish_error":  "",
				"publication_epoch":     epoch,
				"updated_at":            runengine.NowUTC(),
			})
		if res.Error != nil {
			return res.Error
		}
		if res.RowsAffected == 0 {
			return nil
		}
		if err := tx.Model(&runengine.Workspace{}).Where("id = ?", ws.ID).
			Updates(map[string]any{"publication_orchestration_id": ownMark, "publication_epoch": epoch}).Error; err != nil {
			return err
		}
		if err := tx.Raw(`SELECT publication_epoch FROM flow_runs WHERE id = ?`, flowID).Scan(&flowEpoch).Error; err != nil {
			return err
		}
		f.ResultPublishStatus, f.ResultPublishError = flowPublishPublishing, ""
		admission = &flowPublicationAdmission{flow: f, epoch: flowEpoch, contentDir: contentDir}
		return nil
	})
	if err != nil {
		if unlock != nil {
			unlock()
		}
		return nil, nil, err
	}
	return admission, unlock, nil
}

func (s *Store) blockFlowPublishingTx(tx *gorm.DB, flowID, reason string) error {
	return tx.Model(&FlowRun{}).
		Where("id = ? AND result_publish_status = 'publishing'", flowID).
		Updates(map[string]any{"result_publish_status": flowPublishBlocked, "result_publish_error": reason, "updated_at": runengine.NowUTC()}).Error
}

// finishFlowPublication 用新短事务按本场 epoch 收尾。条件更新为 0 行时绝不清 workspace
// 标记，旧发布者不能覆盖新状态或清掉别人的标记。事务提交后调用方才释放 flock。
func (s *Store) finishFlowPublication(ctx context.Context, f FlowRun, epoch int64, name string, cause error) (bool, string, error) {
	status := flowPublishPublished
	reason := ""
	if cause != nil {
		status, reason = flowPublishBlocked, oneLineReason(cause, 200)
	}
	committed := false
	err := s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var ws runengine.Workspace
		if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).Where("id = ?", f.WorkspaceID).Take(&ws).Error; err != nil {
			return err
		}
		if err := runengine.LockWorkspacePublicationTx(tx, f.WorkspaceID); err != nil {
			return err
		}
		res := tx.Model(&FlowRun{}).
			Where("id = ? AND result_publish_status = 'publishing' AND publication_epoch = ?", f.ID, epoch).
			Updates(map[string]any{
				"result_publish_status": status,
				"result_path":           name,
				"result_publish_error":  reason,
				"updated_at":            runengine.NowUTC(),
			})
		if res.Error != nil {
			return res.Error
		}
		if res.RowsAffected == 0 {
			return nil
		}
		committed = true
		return runengine.ClearPublicationMarkTx(tx, f.WorkspaceID, "flow:"+f.ID, epoch)
	})
	if err != nil {
		return false, "", err
	}
	if !committed {
		return false, "", nil
	}
	if cause != nil {
		log.Printf("flow %s result publish blocked: %s", f.ID, reason)
		return true, "", errors.New(reason)
	}
	log.Printf("flow %s result published: %s", f.ID, name)
	return true, name, nil
}

// oneLineReason 把错误原因收成单行短文案（换行/制表折空格、按 rune 截断）：
// result_publish_error 进详情页展示，多行会打破错误体的展示结构。
func oneLineReason(cause error, maxRunes int) string {
	one := strings.Join(strings.Fields(cause.Error()), " ")
	r := []rune(one)
	if len(r) <= maxRunes {
		return one
	}
	return string(r[:maxRunes])
}

// checkFlowClaimPublicationTx 是 v2 Claim 的准入接口：先锁 candidate 的 workspace 行，
// 再取与发布/新 run 相同的 advisory lock，拒绝发布标记与除 candidate 外的活 Flow。
// candidate 自己仍是 queued，不能把它算成“别的活写者”；Claim 调用方随后锁 Flow 行并
// 重读 status='queued'，两者在同一事务，锁序固定为 workspace → advisory → Flow。
func checkFlowClaimPublicationTx(tx *gorm.DB, flowID string) error {
	var workspaceID string
	if err := tx.Raw(`SELECT workspace_id FROM flow_runs WHERE id = ? AND deleted_at IS NULL`, flowID).Scan(&workspaceID).Error; err != nil {
		return err
	}
	if workspaceID == "" {
		return errFlowNotFound
	}
	res := tx.Exec(`SELECT id FROM workspaces WHERE id = ? FOR UPDATE`, workspaceID)
	if res.Error != nil {
		return res.Error
	}
	if res.RowsAffected == 0 {
		return runengine.ErrWorkspaceNotFound
	}
	if err := runengine.LockWorkspacePublicationTx(tx, workspaceID); err != nil {
		return err
	}
	var mark string
	if err := tx.Raw(`SELECT publication_orchestration_id FROM workspaces WHERE id = ?`, workspaceID).Scan(&mark).Error; err != nil {
		return err
	}
	if mark != "" {
		return runengine.ErrWorkspacePublishing
	}
	var live int64
	if err := tx.Raw(`SELECT COUNT(*) FROM flow_runs f
	 WHERE f.workspace_id = ? AND f.deleted_at IS NULL AND f.id <> ?
	   AND (f.status IN ('queued','running','settling','stopping')
	        OR EXISTS (SELECT 1 FROM flow_executions e WHERE e.flow_id = f.id AND e.status = 'running'))`,
		workspaceID, flowID).Scan(&live).Error; err != nil {
		return err
	}
	if live > 0 {
		return runengine.ErrWorkspacePublishing
	}
	return nil
}
