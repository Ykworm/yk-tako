package runengine

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"gorm.io/gorm"

	"yk-tako-eino/internal/httpapi"
	"gorm.io/gorm/clause"
)

func crosscutWorkspace(t *testing.T, s *Store, suffix string) (Workspace, SessionID, RunID) {
	t.Helper()
	ctx := context.Background()
	ws, err := s.CreateWorkspace(ctx, testOwner.TenantID, testOwner.UserID, "crosscut-"+suffix)
	if err != nil {
		t.Fatal(err)
	}
	sid, rid := SessionID("ses_cut_"+suffix), RunID("run_cut_"+suffix)
	s.mustAcquire(t, sid, rid, "msg_cut_"+suffix, "hi")
	return ws, sid, rid
}

func crosscutFinishRun(t *testing.T, s *Store, sid SessionID, rid RunID) {
	t.Helper()
	if _, _, ok, err := s.EndRun(context.Background(), sid, rid, 1, "complete", nil, nil, nil); err != nil || !ok {
		t.Fatalf("EndRun = ok %v, err %v", ok, err)
	}
}

func crosscutFlow(t *testing.T, s *Store, ws Workspace, sid SessionID, rid RunID, status, publishStatus string) FlowRun {
	t.Helper()
	id, err := newRowID("fl_")
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	row := map[string]any{
		"id": id, "tenant_id": testOwner.TenantID, "user_id": testOwner.UserID, "workspace_id": ws.ID,
		"source_session_id": sid, "source_run_id": rid, "create_idempotency_key": "cut_" + id,
		"goal": "交叉验收", "status": status, "script": "result = {}", "args_json": "{}", "allow_agents": "[]",
		"recovery_root": id, "recovery_depth": 0, "stop_intent": "", "publication_epoch": 0,
		"result_publish_status": publishStatus, "created_at": now, "updated_at": now,
	}
	if has, err := flowHasColumnTx(s.db, "flow_runs", "agent_snapshot_json"); err != nil {
		t.Fatal(err)
	} else if has {
		row["agent_snapshot_json"] = "{}"
	}
	if err := s.db.Table("flow_runs").Create(row).Error; err != nil {
		t.Fatal(err)
	}
	var f FlowRun
	if err := s.db.Where("id = ?", id).Take(&f).Error; err != nil {
		t.Fatal(err)
	}
	return f
}

func crosscutWaitingNotification(t *testing.T, s *Store, f FlowRun) {
	t.Helper()
	id, err := newRowID("fn_")
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	if err := s.db.Create(&FlowNotification{
		ID: id, TenantID: f.TenantID, UserID: f.UserID, WorkspaceID: f.WorkspaceID, FlowID: f.ID,
		Kind: "flow_waiting", Status: "pending", Title: "等待处理", CreatedAt: now, UpdatedAt: now,
	}).Error; err != nil {
		t.Fatal(err)
	}
}

func TestFlowV2HandoffTaskAtomicAndSingleLink(t *testing.T) {
	ctx := context.Background()
	s := newTestStore(t, testLease, testTTL)
	ws, sid, rid := crosscutWorkspace(t, s, "task")
	f := crosscutFlow(t, s, ws, sid, rid, flowStatusWaitingUser, "")
	crosscutWaitingNotification(t, s, f)

	// Task 插入失败时，先前 handed_off 与事件都必须回滚。
	if err := s.db.Exec(`CREATE FUNCTION cut_reject_task() RETURNS trigger LANGUAGE plpgsql AS $$
	 BEGIN IF NEW.subject = 'reject' THEN RAISE EXCEPTION 'reject task'; END IF; RETURN NEW; END $$`).Error; err != nil {
		t.Fatal(err)
	}
	if err := s.db.Exec(`CREATE TRIGGER cut_reject_task BEFORE INSERT ON run_tasks FOR EACH ROW EXECUTE FUNCTION cut_reject_task()`).Error; err != nil {
		t.Fatal(err)
	}
	if _, err := s.CreateTask(ctx, testOwner.TenantID, rid, sid, "reject", "", "", "", f.ID); err == nil {
		t.Fatal("Task 插入失败没有返回错误")
	}
	var waiting FlowRun
	if err := s.db.Where("id = ?", f.ID).Take(&waiting).Error; err != nil || waiting.Status != flowStatusWaitingUser {
		t.Fatalf("回滚后旧 Flow = %+v, err %v", waiting, err)
	}
	if n := s.count(t, &FlowNotification{}, "flow_id = ? AND status = 'pending'", f.ID); n != 1 {
		t.Fatalf("回滚后 pending 通知 = %d", n)
	}
	if n := s.count(t, &FlowEvent{}, "flow_id = ? AND kind = 'handed_off'", f.ID); n != 0 {
		t.Fatalf("回滚后 handed_off 事件 = %d", n)
	}
	if err := s.db.Exec(`DROP TRIGGER cut_reject_task ON run_tasks`).Error; err != nil {
		t.Fatal(err)
	}

	no, err := s.CreateTask(ctx, testOwner.TenantID, rid, sid, "接手", "", "", "", f.ID)
	if err != nil || no != 1 {
		t.Fatalf("CreateTask = %d, %v", no, err)
	}
	var handed FlowRun
	if err := s.db.Where("id = ?", f.ID).Take(&handed).Error; err != nil || handed.Status != flowStatusHandedOff || handed.FinishedAt == nil {
		t.Fatalf("接手后旧 Flow = %+v, err %v", handed, err)
	}
	var task RunTask
	if err := s.db.Where("source_flow_id = ?", f.ID).Take(&task).Error; err != nil || task.SourceFlowID == nil || *task.SourceFlowID != f.ID {
		t.Fatalf("关联 Task = %+v, err %v", task, err)
	}
	var notice FlowNotification
	if err := s.db.Where("flow_id = ? AND kind = 'flow_waiting'", f.ID).Take(&notice).Error; err != nil ||
		notice.Status != "resolved" || notice.TaskID == nil || *notice.TaskID != task.ID || notice.ResolvedAt == nil {
		t.Fatalf("接手后通知 = %+v, err %v", notice, err)
	}
	if n := s.count(t, &FlowEvent{}, "flow_id = ? AND kind = 'handed_off'", f.ID); n != 1 {
		t.Fatalf("handed_off 事件 = %d", n)
	}
	if _, err := s.CreateTask(ctx, testOwner.TenantID, rid, sid, "重复接手", "", "", "", f.ID); !errors.Is(err, errFlowTaskAlreadyLinked) {
		t.Fatalf("第二个 Task err = %v", err)
	}
	if n := s.count(t, &RunTask{}, "source_flow_id = ?", f.ID); n != 1 {
		t.Fatalf("同一 Flow 关联 Task = %d", n)
	}

	other := crosscutFlow(t, s, ws, sid, rid, flowStatusWaitingUser, "")
	if _, err := s.CreateTask(ctx, testOwner.TenantID, rid, SessionID("ses_other"), "串会话", "", "", "", other.ID); !errors.Is(err, errFlowTaskSourceInvalid) {
		t.Fatalf("跨会话接手 err = %v", err)
	}
	var untouched FlowRun
	if err := s.db.Where("id = ?", other.ID).Take(&untouched).Error; err != nil || untouched.Status != flowStatusWaitingUser {
		t.Fatalf("跨会话拒绝后 Flow = %+v, err %v", untouched, err)
	}
}

func TestFlowV2HandoffRecoveryAtomicIdempotentAndLimits(t *testing.T) {
	ctx := context.Background()
	s := newTestStore(t, testLease, testTTL)
	ws, sid, rid := crosscutWorkspace(t, s, "recovery")
	old := crosscutFlow(t, s, ws, sid, rid, flowStatusWaitingUser, "")
	crosscutWaitingNotification(t, s, old)
	in := FlowRecoveryInput{
		SourceRunID: rid, CreateIdempotencyKey: "recover_once", Goal: "恢复", Script: "result = 2",
		ArgsJSON: `{"x":1}`, AllowAgents: `["researcher"]`, CurrentPhase: "recover",
	}
	newID, err := s.CreateRecoveryFlow(ctx, testOwner.TenantID, testOwner.UserID, sid, old.ID, in)
	if err != nil {
		t.Fatal(err)
	}
	var created FlowRun
	if err := s.db.Where("id = ?", newID).Take(&created).Error; err != nil {
		t.Fatal(err)
	}
	if created.Status != flowStatusQueued || created.RecoveryOf == nil || *created.RecoveryOf != old.ID ||
		created.RecoveryRoot != old.ID || created.RecoveryDepth != 1 || created.Script != in.Script || created.StopIntent != "" {
		t.Fatalf("恢复 Flow = %+v", created)
	}
	var handed FlowRun
	if err := s.db.Where("id = ?", old.ID).Take(&handed).Error; err != nil || handed.Status != flowStatusHandedOff ||
		handed.HandoffFlowID == nil || *handed.HandoffFlowID != newID {
		t.Fatalf("恢复后旧 Flow = %+v, err %v", handed, err)
	}
	var notice FlowNotification
	if err := s.db.Where("flow_id = ? AND kind = 'flow_waiting'", old.ID).Take(&notice).Error; err != nil ||
		notice.Status != "resolved" || notice.RelatedFlowID == nil || *notice.RelatedFlowID != newID {
		t.Fatalf("恢复后通知 = %+v, err %v", notice, err)
	}
	again, err := s.CreateRecoveryFlow(ctx, testOwner.TenantID, testOwner.UserID, sid, old.ID, in)
	if err != nil || again != newID {
		t.Fatalf("同键重放 = %q, %v", again, err)
	}
	changed := in
	changed.Script = "result = 3"
	if _, err := s.CreateRecoveryFlow(ctx, testOwner.TenantID, testOwner.UserID, sid, old.ID, changed); !errors.Is(err, errFlowCreateUsed) {
		t.Fatalf("同键不同内容 err = %v", err)
	}
	if n := s.count(t, &FlowRun{}, "recovery_of = ?", old.ID); n != 1 {
		t.Fatalf("恢复 Flow 数 = %d", n)
	}

	parent := crosscutFlow(t, s, ws, sid, rid, flowStatusWaitingUser, "")
	deep := crosscutFlow(t, s, ws, sid, rid, flowStatusWaitingUser, "")
	if err := s.db.Model(&FlowRun{}).Where("id = ?", deep.ID).Updates(map[string]any{
		"recovery_of": parent.ID, "recovery_root": parent.ID, "recovery_depth": flowMaxRecoveryDepth,
	}).Error; err != nil {
		t.Fatal(err)
	}
	deepIn := in
	deepIn.CreateIdempotencyKey = "deep"
	if _, err := s.CreateRecoveryFlow(ctx, testOwner.TenantID, testOwner.UserID, sid, deep.ID, deepIn); !errors.Is(err, errRecoveryDepthLimit) {
		t.Fatalf("深度超限 err = %v", err)
	}
	var deepAfter FlowRun
	_ = s.db.Where("id = ?", deep.ID).Take(&deepAfter).Error
	if deepAfter.Status != flowStatusWaitingUser {
		t.Fatalf("深度拒绝后旧 Flow = %+v", deepAfter)
	}

	quota := crosscutFlow(t, s, ws, sid, rid, flowStatusWaitingUser, "")
	if err := s.db.Model(&FlowRun{}).Where("id = ?", quota.ID).Updates(map[string]any{
		"chain_process_count": flowMaxChainProcesses - 1, "chain_process_reserved": 1,
	}).Error; err != nil {
		t.Fatal(err)
	}
	quotaIn := in
	quotaIn.CreateIdempotencyKey = "quota"
	if _, err := s.CreateRecoveryFlow(ctx, testOwner.TenantID, testOwner.UserID, sid, quota.ID, quotaIn); !errors.Is(err, errRecoveryProcessLimit) {
		t.Fatalf("进程名额超限 err = %v", err)
	}
}

func TestFlowV2HandoffRepublishUsesSharedFlockAndBlockedOnly(t *testing.T) {
	ctx := context.Background()
	s := newTestStore(t, testLease, testTTL)
	ws, sid, rid := crosscutWorkspace(t, s, "republish")
	crosscutFinishRun(t, s, sid, rid)
	f := crosscutFlow(t, s, ws, sid, rid, flowStatusSucceeded, flowPublishBlocked)
	if err := s.db.Model(&FlowRun{}).Where("id = ?", f.ID).Update("publication_epoch", 3).Error; err != nil {
		t.Fatal(err)
	}
	if err := s.db.Model(&Workspace{}).Where("id = ?", ws.ID).Updates(map[string]any{
		"publication_orchestration_id": "flow:" + f.ID, "publication_epoch": 3,
	}).Error; err != nil {
		t.Fatal(err)
	}
	path, err := workspacePublicationLockPath(s.workspaceRoot, ws.TenantID, ws.ID)
	if err != nil {
		t.Fatal(err)
	}
	held, err := lockWorkspacePublicationFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.RepublishFlowWithPublicationLock(ctx, testOwner, f.ID); !errors.Is(err, errWorkspacePublishing) {
		t.Fatalf("锁竞争 republish err = %v", err)
	}
	held()
	status, err := s.RepublishFlowWithPublicationLock(ctx, testOwner, f.ID)
	if err != nil || status != flowPublishPending {
		t.Fatalf("republish = %q, %v", status, err)
	}
	var after FlowRun
	_ = s.db.Where("id = ?", f.ID).Take(&after).Error
	var mark Workspace
	_ = s.db.Where("id = ?", ws.ID).Take(&mark).Error
	if after.ResultPublishStatus != flowPublishPending || after.PublicationEpoch != 0 || mark.PublicationOrchestrationID != "" {
		t.Fatalf("republish 后 Flow=%+v workspace=%+v", after, mark)
	}
	if _, err := s.RepublishFlowWithPublicationLock(ctx, testOwner, f.ID); !errors.Is(err, errFlowRepublishState) {
		t.Fatalf("pending 重发 err = %v", err)
	}
	// 方法返回时 flock 必须已释放。
	released, err := lockWorkspacePublicationFile(path)
	if err != nil {
		t.Fatalf("republish 后 flock 未释放: %v", err)
	}
	released()
}

func TestDeleteWorkspaceFlowErrorMapping(t *testing.T) {
	gin.SetMode(gin.TestMode)
	for _, tc := range []struct {
		name    string
		seed    func(*testing.T, *Store, Workspace)
		want    int
		code    int
		message string
	}{
		{
			name: "unfinished flow",
			seed: func(t *testing.T, s *Store, ws Workspace) {
				sid, rid := SessionID("ses_api_delete_running"), RunID("run_api_delete_running")
				s.mustAcquire(t, sid, rid, "msg_api_delete_running", "hi")
				crosscutFinishRun(t, s, sid, rid)
				crosscutFlow(t, s, ws, sid, rid, flowStatusRunning, "")
			},
			want: http.StatusConflict, code: 120205, message: "项目还有未完成的工作",
		},
		{
			name: "publication file lock",
			seed: func(t *testing.T, s *Store, ws Workspace) {
				path, err := workspacePublicationLockPath(s.workspaceRoot, ws.TenantID, ws.ID)
				if err != nil {
					t.Fatal(err)
				}
				unlock, err := lockWorkspacePublicationFile(path)
				if err != nil {
					t.Fatal(err)
				}
				t.Cleanup(unlock)
			},
			want: http.StatusConflict, code: 117113, message: "项目正在发布结果，请稍后再试",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := newTestStore(t, testLease, testTTL)
			ws, err := s.CreateWorkspace(context.Background(), testOwner.TenantID, testOwner.UserID, "api-delete-"+strings.ReplaceAll(tc.name, " ", "-"))
			if err != nil {
				t.Fatal(err)
			}
			tc.seed(t, s, ws)
			recorder := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(recorder)
			c.Request = httptest.NewRequest(http.MethodDelete, "/api/workspaces/"+ws.ID, nil)
			c.Params = gin.Params{{Key: "id", Value: ws.ID}}
			c.Set("tako.principal", testOwner)
			(&Server{store: s}).deleteWorkspace(c)
			if recorder.Code != tc.want {
				t.Fatalf("HTTP = %d, want %d; body=%s", recorder.Code, tc.want, recorder.Body.String())
			}
			var got httpapi.Envelope
			if err := json.Unmarshal(recorder.Body.Bytes(), &got); err != nil {
				t.Fatal(err)
			}
			if got.Code != tc.code || got.Message != tc.message || got.Data != nil {
				t.Fatalf("envelope = %+v, want code=%d message=%q data=null", got, tc.code, tc.message)
			}
			if n := s.count(t, &Workspace{}, "id = ?", ws.ID); n != 1 {
				t.Fatalf("rejected deletion changed workspace count to %d", n)
			}
		})
	}
}

func TestFlowV2HandoffDeleteProtectionAndBlockedLock(t *testing.T) {
	ctx := context.Background()
	s := newTestStore(t, testLease, testTTL)
	for _, status := range []string{flowStatusWaitingUser, flowStatusHandedOff, flowStatusQueued} {
		t.Run(status, func(t *testing.T) {
			ws, sid, rid := crosscutWorkspace(t, s, "delete_"+status)
			crosscutFinishRun(t, s, sid, rid)
			crosscutFlow(t, s, ws, sid, rid, status, "")
			if err := s.DeleteWorkspaceCascade(ctx, testOwner.TenantID, testOwner.UserID, ws.ID); !errors.Is(err, ErrWorkspaceUnfinishedFlow) {
				t.Fatalf("删除 err = %v", err)
			}
			if n := s.count(t, &Workspace{}, "id = ?", ws.ID); n != 1 {
				t.Fatalf("拒绝后 workspace = %d", n)
			}
		})
	}
	ws, sid, rid := crosscutWorkspace(t, s, "delete_blocked")
	crosscutFinishRun(t, s, sid, rid)
	crosscutFlow(t, s, ws, sid, rid, flowStatusSucceeded, flowPublishBlocked)
	path, err := workspacePublicationLockPath(s.workspaceRoot, ws.TenantID, ws.ID)
	if err != nil {
		t.Fatal(err)
	}
	held, err := lockWorkspacePublicationFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.DeleteWorkspaceCascade(ctx, testOwner.TenantID, testOwner.UserID, ws.ID); !errors.Is(err, errWorkspacePublishing) {
		t.Fatalf("blocked 锁竞争删除 err = %v", err)
	}
	held()
	if err := s.DeleteWorkspaceCascade(ctx, testOwner.TenantID, testOwner.UserID, ws.ID); err != nil {
		t.Fatalf("取得发布锁后删除 blocked: %v", err)
	}
}

func TestFlowV2HandoffPublicationFlockAndEpochFinalization(t *testing.T) {
	ctx := context.Background()
	s := newTestStore(t, testLease, testTTL)
	ws, sid, rid := crosscutWorkspace(t, s, "publish")
	crosscutFinishRun(t, s, sid, rid)
	final := `{"report_md":"报告"}`
	f := crosscutFlow(t, s, ws, sid, rid, flowStatusSucceeded, flowPublishPending)
	if err := s.db.Model(&FlowRun{}).Where("id = ?", f.ID).Updates(map[string]any{
		"final_result": final, "finished_at": time.Now().UTC(),
	}).Error; err != nil {
		t.Fatal(err)
	}
	admission, unlock, err := s.admitFlowPublication(ctx, f.ID)
	if err != nil || admission == nil || unlock == nil || admission.epoch != 1 {
		t.Fatalf("admit = %+v, unlock %v, err %v", admission, unlock != nil, err)
	}
	path, err := workspacePublicationLockPath(s.workspaceRoot, ws.TenantID, ws.ID)
	if err != nil {
		t.Fatal(err)
	}
	if other, err := lockWorkspacePublicationFile(path); !errors.Is(err, errWorkspacePublishing) {
		if other != nil {
			other()
		}
		t.Fatalf("准入提交后 flock 未保持: %v", err)
	}
	changed, name, err := s.finishFlowPublication(ctx, admission.flow, admission.epoch, "result.md", nil)
	if err != nil || !changed || name != "result.md" {
		t.Fatalf("finish = %v, %q, %v", changed, name, err)
	}
	unlock()
	if released, err := lockWorkspacePublicationFile(path); err != nil {
		t.Fatalf("收尾后 flock 未释放: %v", err)
	} else {
		released()
	}
	var after FlowRun
	_ = s.db.Where("id = ?", f.ID).Take(&after).Error
	if after.ResultPublishStatus != flowPublishPublished || after.ResultPath != "result.md" {
		t.Fatalf("发布后 Flow = %+v", after)
	}

	// 旧 epoch 的收尾不能覆盖新 publishing，也不能清新标记。
	stale := crosscutFlow(t, s, ws, sid, rid, flowStatusSucceeded, flowPublishPending)
	_ = s.db.Model(&FlowRun{}).Where("id = ?", stale.ID).Update("final_result", final)
	admission, unlock, err = s.admitFlowPublication(ctx, stale.ID)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.db.Model(&FlowRun{}).Where("id = ?", stale.ID).Update("publication_epoch", admission.epoch+1).Error; err != nil {
		t.Fatal(err)
	}
	if err := s.db.Model(&Workspace{}).Where("id = ?", ws.ID).Update("publication_epoch", admission.epoch+1).Error; err != nil {
		t.Fatal(err)
	}
	changed, _, err = s.finishFlowPublication(ctx, admission.flow, admission.epoch, "old.md", nil)
	if err != nil || changed {
		t.Fatalf("旧 epoch finish = %v, %v", changed, err)
	}
	unlock()
	var marker Workspace
	_ = s.db.Where("id = ?", ws.ID).Take(&marker).Error
	if marker.PublicationOrchestrationID != "flow:"+stale.ID || marker.PublicationEpoch != admission.epoch+1 {
		t.Fatalf("旧 epoch 清掉了新标记: %+v", marker)
	}
}

func TestTaskSchedulerPublishesPendingFlowResultBeforeDelivery(t *testing.T) {
	ctx := context.Background()
	s := newTestStore(t, testLease, testTTL)
	ws, sid, rid := crosscutWorkspace(t, s, "scheduled-flow-publish")
	crosscutFinishRun(t, s, sid, rid)
	f := crosscutFlow(t, s, ws, sid, rid, flowStatusSucceeded, flowPublishPending)
	final := `{"report_md":"scheduled publication"}`
	if err := s.db.Model(&FlowRun{}).Where("id = ?", f.ID).Updates(map[string]any{
		"final_result": final, "finished_at": time.Now().UTC(),
	}).Error; err != nil {
		t.Fatal(err)
	}

	(&TaskScheduler{store: s, interval: time.Hour}).RunOnce(ctx)

	var after FlowRun
	if err := s.db.First(&after, "id = ?", f.ID).Error; err != nil {
		t.Fatal(err)
	}
	if after.ResultPublishStatus != flowPublishPublished || after.ResultPath == "" {
		t.Fatalf("scheduler did not publish pending Flow result: %#v", after)
	}
	published := filepath.Join(s.workspaceRoot, "tenants", ws.TenantID, "workspaces", ws.ID, "content", after.ResultPath)
	body, err := os.ReadFile(published)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(body), f.ID) || !strings.Contains(string(body), "scheduled publication") {
		t.Fatalf("published file omitted Flow identity or report: %s", body)
	}
}

func TestFlowV2HandoffLiveWriterBlocksAdmissionAndPublishing(t *testing.T) {
	ctx := context.Background()
	s := newTestStore(t, testLease, testTTL)
	ws, sid, rid := crosscutWorkspace(t, s, "live")
	live := crosscutFlow(t, s, ws, sid, rid, flowStatusQueued, "")
	if err := s.db.Transaction(func(tx *gorm.DB) error { return checkFlowClaimPublicationTx(tx, live.ID) }); err != nil {
		t.Fatalf("candidate 自己不应被当成活写者: %v", err)
	}
	otherLive := crosscutFlow(t, s, ws, sid, rid, flowStatusQueued, "")
	if err := s.db.Transaction(func(tx *gorm.DB) error { return checkFlowClaimPublicationTx(tx, live.ID) }); !errors.Is(err, errWorkspacePublishing) {
		t.Fatalf("另一个 queued Flow 应阻止 Claim: %v", err)
	}
	if otherLive.ID == "" {
		t.Fatal("测试 Flow 未创建")
	}
	if err := s.db.Transaction(func(tx *gorm.DB) error {
		var wsRow Workspace
		if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).Where("id = ?", ws.ID).Take(&wsRow).Error; err != nil {
			return err
		}
		return checkWorkspacePublicationTx(tx, ws.ID)
	}); !errors.Is(err, errWorkspacePublishing) {
		t.Fatalf("活 Flow 新 run 准入 err = %v", err)
	}
	crosscutFinishRun(t, s, sid, rid)
	f := crosscutFlow(t, s, ws, sid, rid, flowStatusSucceeded, flowPublishPending)
	admission, unlock, err := s.admitFlowPublication(ctx, f.ID)
	if err != nil || admission != nil {
		if unlock != nil {
			unlock()
		}
		t.Fatalf("活 Flow 下发布 admission=%+v err=%v", admission, err)
	}
	if unlock != nil {
		unlock()
	}
	var after FlowRun
	_ = s.db.Where("id = ?", f.ID).Take(&after).Error
	if after.ResultPublishStatus != flowPublishPending {
		t.Fatalf("活 Flow 下发布状态 = %+v", after)
	}
	if live.ID == f.ID {
		t.Fatal("测试 Flow id 重复")
	}
}

func TestFlowV2HandoffFlockFileContract(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(root, "runtime", "workspace-publish.lock")
	first, err := lockWorkspacePublicationFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if second, err := lockWorkspacePublicationFile(path); !errors.Is(err, errWorkspacePublishing) {
		if second != nil {
			second()
		}
		t.Fatalf("第二次 flock err = %v", err)
	}
	first()
	first() // release 幂等
	second, err := lockWorkspacePublicationFile(path)
	if err != nil {
		t.Fatal(err)
	}
	second()
	if _, err := os.Stat(path); err != nil {
		t.Fatalf("锁文件不在 runtime: %v", err)
	}
}

func TestResetLocksCallTableBeforeFlowRoleCatalog(t *testing.T) {
	s := newTestStore(t, testLease, testTTL)
	ws, sid, rid := crosscutWorkspace(t, s, "reset-role-catalog")
	f := seedFlowStoreRun(t, s, ws, sid, rid, FlowStatusRunning)
	_, call := seedFlowStoreExecution(t, s, f)
	if err := s.db.Model(&FlowAgentCall{}).Where("id = ?", call.ID).Update("pg_role_name", flowCallRoleName(call.ID)).Error; err != nil {
		t.Fatal(err)
	}
	if err := CreateFlowV2CallRole(context.Background(), s.db, call.ID, "reset-catalog-test-password"); err != nil {
		t.Fatal(err)
	}

	blocker := s.db.Begin()
	defer blocker.Rollback()
	if err := blocker.Exec(`SELECT pg_advisory_xact_lock(hashtextextended(?,0))`, "flow-v2-role-catalog").Error; err != nil {
		t.Fatal(err)
	}
	var blockerPID int64
	if err := blocker.Raw(`SELECT pg_backend_pid()`).Scan(&blockerPID).Error; err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	done := make(chan error, 1)
	go func() {
		_, err := s.Reset(ctx)
		done <- err
	}()
	var resetPID int64
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		select {
		case err := <-done:
			t.Fatalf("Reset returned while the role catalog lock was held: %v", err)
		default:
		}
		if err := s.db.Raw(`SELECT pid FROM pg_locks WHERE locktype = 'advisory' AND NOT granted
		 AND ? = ANY(pg_blocking_pids(pid)) ORDER BY pid LIMIT 1`, blockerPID).Scan(&resetPID).Error; err != nil {
			t.Fatal(err)
		}
		if resetPID != 0 {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if resetPID == 0 {
		t.Fatal("Reset did not wait for the role catalog lock")
	}
	var tableLocks int64
	if err := s.db.Raw(`SELECT count(*) FROM pg_locks WHERE pid = ? AND relation = 'flow_agent_calls'::regclass
	 AND mode = 'AccessExclusiveLock' AND granted`, resetPID).Scan(&tableLocks).Error; err != nil {
		t.Fatal(err)
	}
	if tableLocks != 1 {
		t.Fatalf("Reset role-catalog wait acquired %d call-table exclusive locks, want 1", tableLocks)
	}
	if err := blocker.Rollback().Error; err != nil {
		t.Fatal(err)
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	var roleExists bool
	if err := s.db.Raw(`SELECT EXISTS(SELECT 1 FROM pg_roles WHERE rolname = ?)`, flowCallRoleName(call.ID)).Scan(&roleExists).Error; err != nil {
		t.Fatal(err)
	}
	if roleExists {
		t.Fatal("Reset left a tracked Flow call role behind")
	}
}
