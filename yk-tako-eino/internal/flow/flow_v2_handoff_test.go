package flow

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"

	"yk-tako-eino/internal/httpapi"
	"yk-tako-eino/internal/runengine"
)

func crosscutWorkspace(t *testing.T, s *Store, suffix string) (runengine.Workspace, runengine.SessionID, runengine.RunID) {
	t.Helper()
	ctx := context.Background()
	ws, err := s.core.CreateWorkspace(ctx, testOwner.TenantID, testOwner.UserID, "crosscut-"+suffix)
	if err != nil {
		t.Fatal(err)
	}
	sid, rid := runengine.SessionID("ses_cut_"+suffix), runengine.RunID("run_cut_"+suffix)
	s.mustAcquire(t, sid, rid, "msg_cut_"+suffix, "hi")
	return ws, sid, rid
}

func crosscutFinishRun(t *testing.T, s *Store, sid runengine.SessionID, rid runengine.RunID) {
	t.Helper()
	if _, _, ok, err := s.core.EndRun(context.Background(), sid, rid, 1, "complete", nil, nil, nil); err != nil || !ok {
		t.Fatalf("EndRun = ok %v, err %v", ok, err)
	}
}

func crosscutFlow(t *testing.T, s *Store, ws runengine.Workspace, sid runengine.SessionID, rid runengine.RunID, status, publishStatus string) FlowRun {
	t.Helper()
	return crosscutFlowAs(t, s, ws, sid, rid, status, publishStatus, testOwner.TenantID, testOwner.UserID)
}

// crosscutFlowAs 是 crosscutFlow 的指定归属版本（HTTP 集成场景用真实注册身份）。
func crosscutFlowAs(t *testing.T, s *Store, ws runengine.Workspace, sid runengine.SessionID, rid runengine.RunID, status, publishStatus, tenantID, userID string) FlowRun {
	t.Helper()
	id, err := runengine.NewRowID("fl_")
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	row := map[string]any{
		"id": id, "tenant_id": tenantID, "user_id": userID, "workspace_id": ws.ID,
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

// checkWorkspacePublicationTx 是 core 的「新 run 准入：发布标记与活 Flow 检查」
// （internal/runengine/workspace_publish.go:109，未导出）。flow 侧用 core 已导出的
// 三件套按同一顺序复现同一语义：取锁 → 读发布标记 → 数活 Flow 写者；
// 标记非空或有活写者都回「正在发布」。
func checkWorkspacePublicationTx(tx *gorm.DB, workspaceID string) error {
	if err := runengine.LockWorkspacePublicationTx(tx, workspaceID); err != nil {
		return err
	}
	var mark string
	if err := tx.Raw(`SELECT publication_orchestration_id FROM workspaces WHERE id = ?`, workspaceID).
		Scan(&mark).Error; err != nil {
		return err
	}
	if mark != "" {
		return runengine.ErrWorkspacePublishing
	}
	live, err := runengine.CountLiveFlowWritersTx(tx, workspaceID)
	if err != nil {
		return err
	}
	if live > 0 {
		return runengine.ErrWorkspacePublishing
	}
	return nil
}

func crosscutWaitingNotification(t *testing.T, s *Store, f FlowRun) {
	t.Helper()
	id, err := runengine.NewRowID("fn_")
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
	if _, err := s.core.CreateTask(ctx, testOwner.TenantID, rid, sid, "reject", "", "", "", f.ID); err == nil {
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

	no, err := s.core.CreateTask(ctx, testOwner.TenantID, rid, sid, "接手", "", "", "", f.ID)
	if err != nil || no != 1 {
		t.Fatalf("CreateTask = %d, %v", no, err)
	}
	var handed FlowRun
	if err := s.db.Where("id = ?", f.ID).Take(&handed).Error; err != nil || handed.Status != flowStatusHandedOff || handed.FinishedAt == nil {
		t.Fatalf("接手后旧 Flow = %+v, err %v", handed, err)
	}
	var task runengine.RunTask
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
	if _, err := s.core.CreateTask(ctx, testOwner.TenantID, rid, sid, "重复接手", "", "", "", f.ID); !errors.Is(err, errFlowTaskAlreadyLinked) {
		t.Fatalf("第二个 Task err = %v", err)
	}
	if n := s.count(t, &runengine.RunTask{}, "source_flow_id = ?", f.ID); n != 1 {
		t.Fatalf("同一 Flow 关联 Task = %d", n)
	}

	other := crosscutFlow(t, s, ws, sid, rid, flowStatusWaitingUser, "")
	if _, err := s.core.CreateTask(ctx, testOwner.TenantID, rid, runengine.SessionID("ses_other"), "串会话", "", "", "", other.ID); !errors.Is(err, errFlowTaskSourceInvalid) {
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
	if err := s.db.Model(&runengine.Workspace{}).Where("id = ?", ws.ID).Updates(map[string]any{
		"publication_orchestration_id": "flow:" + f.ID, "publication_epoch": 3,
	}).Error; err != nil {
		t.Fatal(err)
	}
	path, err := runengine.WorkspacePublicationLockPath(s.core.WorkspaceRoot(), ws.TenantID, ws.ID)
	if err != nil {
		t.Fatal(err)
	}
	held, err := runengine.LockWorkspacePublicationFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.RepublishFlowWithPublicationLock(ctx, testOwner, f.ID); !errors.Is(err, runengine.ErrWorkspacePublishing) {
		t.Fatalf("锁竞争 republish err = %v", err)
	}
	held()
	status, err := s.RepublishFlowWithPublicationLock(ctx, testOwner, f.ID)
	if err != nil || status != flowPublishPending {
		t.Fatalf("republish = %q, %v", status, err)
	}
	var after FlowRun
	_ = s.db.Where("id = ?", f.ID).Take(&after).Error
	var mark runengine.Workspace
	_ = s.db.Where("id = ?", ws.ID).Take(&mark).Error
	if after.ResultPublishStatus != flowPublishPending || after.PublicationEpoch != 0 || mark.PublicationOrchestrationID != "" {
		t.Fatalf("republish 后 Flow=%+v workspace=%+v", after, mark)
	}
	if _, err := s.RepublishFlowWithPublicationLock(ctx, testOwner, f.ID); !errors.Is(err, errFlowRepublishState) {
		t.Fatalf("pending 重发 err = %v", err)
	}
	// 方法返回时 flock 必须已释放。
	released, err := runengine.LockWorkspacePublicationFile(path)
	if err != nil {
		t.Fatalf("republish 后 flock 未释放: %v", err)
	}
	released()
}

func TestDeleteWorkspaceFlowErrorMapping(t *testing.T) {
	gin.SetMode(gin.TestMode)
	for _, tc := range []struct {
		name    string
		seed    func(*testing.T, *Store, runengine.Workspace, flowTestIdentity)
		want    int
		code    int
		message string
	}{
		{
			name: "unfinished flow",
			seed: func(t *testing.T, s *Store, ws runengine.Workspace, id flowTestIdentity) {
				sid, rid := runengine.SessionID("ses_api_delete_running"), runengine.RunID("run_api_delete_running")
				s.mustAcquireAs(t, id.principal, sid, rid, "msg_api_delete_running", "hi")
				crosscutFinishRun(t, s, sid, rid)
				crosscutFlowAs(t, s, ws, sid, rid, flowStatusRunning, "", id.principal.TenantID, id.principal.UserID)
			},
			want: http.StatusConflict, code: 120205, message: "项目还有未完成的工作",
		},
		{
			name: "publication file lock",
			seed: func(t *testing.T, s *Store, ws runengine.Workspace, id flowTestIdentity) {
				path, err := runengine.WorkspacePublicationLockPath(s.core.WorkspaceRoot(), ws.TenantID, ws.ID)
				if err != nil {
					t.Fatal(err)
				}
				unlock, err := runengine.LockWorkspacePublicationFile(path)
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
			// core 的 deleteWorkspace 是未导出的 HTTP 处理器：flow 侧构造不了 core 的
			// Server（store 字段未导出），也调不到那个方法——要打到它只能走 core 的
			// 真实路由：注册拿身份 → 带 Bearer token 打 DELETE /api/workspaces/:id。
			id := newFlowTestIdentity(t, s.core)
			ws, err := s.core.CreateWorkspace(context.Background(), id.principal.TenantID, id.principal.UserID, "api-delete-"+strings.ReplaceAll(tc.name, " ", "-"))
			if err != nil {
				t.Fatal(err)
			}
			tc.seed(t, s, ws, id)
			recorder := httptest.NewRecorder()
			req := httptest.NewRequest(http.MethodDelete, "/api/workspaces/"+ws.ID, nil)
			req.Header.Set("Authorization", "Bearer "+id.token)
			id.router.ServeHTTP(recorder, req)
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
			if n := s.count(t, &runengine.Workspace{}, "id = ?", ws.ID); n != 1 {
				t.Fatalf("rejected deletion changed workspace count to %d", n)
			}
		})
	}
}

// flowTestIdentity 是「真实注册拿到的身份」：core 的路由 + Bearer token + 主人。
type flowTestIdentity struct {
	router    *gin.Engine
	token     string
	principal runengine.Principal
}

// newFlowTestIdentity 走 core 的注册端点拿一套真身份（路由、token、tenant/user id）。
// 装配口令由 t.Setenv 给出（core 的 NewAuth 从环境读，密钥短于 32 字节就拒）。
func newFlowTestIdentity(t *testing.T, coreStore *runengine.Store) flowTestIdentity {
	t.Helper()
	t.Setenv("TAKO_JWT_SECRET", "flow-test-jwt-secret-0123456789abcdef")
	auth, err := runengine.NewAuth(coreStore, false)
	if err != nil {
		t.Fatal(err)
	}
	srv := runengine.NewServer(coreStore, 200, false, nil, 0, auth, "")
	if runengine.OpenProductRoutes == nil {
		t.Fatal("OpenProductRoutes 未装配（flow/product_link_test 的 init 应装上）")
	}
	oldRoutes := runengine.TenantRoutes
	runengine.TenantRoutes = runengine.OpenProductRoutes(coreStore, srv)
	t.Cleanup(func() { runengine.TenantRoutes = oldRoutes })
	router := srv.RouterFor()
	email := fmt.Sprintf("flowdelete_%d@example.test", time.Now().UnixNano())
	recorder := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/api/auth/signup",
		strings.NewReader(`{"email":"`+email+`","password":"pass-12345678"}`))
	router.ServeHTTP(recorder, req)
	if recorder.Code != http.StatusCreated {
		t.Fatalf("signup = %d %s", recorder.Code, recorder.Body.String())
	}
	var env struct {
		Data struct {
			AccessToken string `json:"accessToken"`
			User        struct {
				ID string `json:"id"`
			} `json:"user"`
			Tenant struct {
				ID string `json:"id"`
			} `json:"tenant"`
		} `json:"data"`
	}
	if err := json.Unmarshal(recorder.Body.Bytes(), &env); err != nil {
		t.Fatal(err)
	}
	if env.Data.AccessToken == "" || env.Data.User.ID == "" || env.Data.Tenant.ID == "" {
		t.Fatalf("signup 响应缺身份字段: %s", recorder.Body.String())
	}
	return flowTestIdentity{
		router: router,
		token:  env.Data.AccessToken,
		principal: runengine.Principal{
			UserID: env.Data.User.ID, TenantID: env.Data.Tenant.ID, Role: "owner",
		},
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
			if err := s.core.DeleteWorkspaceCascade(ctx, testOwner.TenantID, testOwner.UserID, ws.ID); !errors.Is(err, runengine.ErrWorkspaceUnfinishedFlow) {
				t.Fatalf("删除 err = %v", err)
			}
			if n := s.count(t, &runengine.Workspace{}, "id = ?", ws.ID); n != 1 {
				t.Fatalf("拒绝后 workspace = %d", n)
			}
		})
	}
	ws, sid, rid := crosscutWorkspace(t, s, "delete_blocked")
	crosscutFinishRun(t, s, sid, rid)
	crosscutFlow(t, s, ws, sid, rid, flowStatusSucceeded, flowPublishBlocked)
	path, err := runengine.WorkspacePublicationLockPath(s.core.WorkspaceRoot(), ws.TenantID, ws.ID)
	if err != nil {
		t.Fatal(err)
	}
	held, err := runengine.LockWorkspacePublicationFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.core.DeleteWorkspaceCascade(ctx, testOwner.TenantID, testOwner.UserID, ws.ID); !errors.Is(err, runengine.ErrWorkspacePublishing) {
		t.Fatalf("blocked 锁竞争删除 err = %v", err)
	}
	held()
	if err := s.core.DeleteWorkspaceCascade(ctx, testOwner.TenantID, testOwner.UserID, ws.ID); err != nil {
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
	path, err := runengine.WorkspacePublicationLockPath(s.core.WorkspaceRoot(), ws.TenantID, ws.ID)
	if err != nil {
		t.Fatal(err)
	}
	if other, err := runengine.LockWorkspacePublicationFile(path); !errors.Is(err, runengine.ErrWorkspacePublishing) {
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
	if released, err := runengine.LockWorkspacePublicationFile(path); err != nil {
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
	if err := s.db.Model(&runengine.Workspace{}).Where("id = ?", ws.ID).Update("publication_epoch", admission.epoch+1).Error; err != nil {
		t.Fatal(err)
	}
	changed, _, err = s.finishFlowPublication(ctx, admission.flow, admission.epoch, "old.md", nil)
	if err != nil || changed {
		t.Fatalf("旧 epoch finish = %v, %v", changed, err)
	}
	unlock()
	var marker runengine.Workspace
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

	// core 的 TaskScheduler 拆包后不再直接调 flow 的结果发布对账——对账经
	// AttachFlowReconcile 注进来（cmd/yktako main 的装配口同款）。
	ts := runengine.NewTaskScheduler(s.core, nil, time.Hour)
	ts.AttachFlowReconcile(s.ReconcilePendingResultPublish)
	ts.RunOnce(ctx)

	var after FlowRun
	if err := s.db.First(&after, "id = ?", f.ID).Error; err != nil {
		t.Fatal(err)
	}
	if after.ResultPublishStatus != flowPublishPublished || after.ResultPath == "" {
		t.Fatalf("scheduler did not publish pending Flow result: %#v", after)
	}
	published := filepath.Join(s.core.WorkspaceRoot(), "tenants", ws.TenantID, "workspaces", ws.ID, "content", after.ResultPath)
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
	if err := s.db.Transaction(func(tx *gorm.DB) error { return checkFlowClaimPublicationTx(tx, live.ID) }); !errors.Is(err, runengine.ErrWorkspacePublishing) {
		t.Fatalf("另一个 queued Flow 应阻止 Claim: %v", err)
	}
	if otherLive.ID == "" {
		t.Fatal("测试 Flow 未创建")
	}
	if err := s.db.Transaction(func(tx *gorm.DB) error {
		var wsRow runengine.Workspace
		if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).Where("id = ?", ws.ID).Take(&wsRow).Error; err != nil {
			return err
		}
		return checkWorkspacePublicationTx(tx, ws.ID)
	}); !errors.Is(err, runengine.ErrWorkspacePublishing) {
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
	first, err := runengine.LockWorkspacePublicationFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if second, err := runengine.LockWorkspacePublicationFile(path); !errors.Is(err, runengine.ErrWorkspacePublishing) {
		if second != nil {
			second()
		}
		t.Fatalf("第二次 flock err = %v", err)
	}
	first()
	first() // release 幂等
	second, err := runengine.LockWorkspacePublicationFile(path)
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
		_, err := s.core.Reset(ctx)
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
