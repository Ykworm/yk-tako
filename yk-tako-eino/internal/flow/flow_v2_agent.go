package flow

// Flow v2 独立子代理入口。它不创建 session/run，不装载普通 Worker 的工具、
// 记忆或 MCP；只使用出生包中的窄角色、call ticket 和本 call 的模型 UDS。
// Agent loop 仍由 Eino ADK 提供，本文件只负责身份、工具面、用量回执和终态。

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"time"

	"github.com/cloudwego/eino-ext/components/model/claude"
	"github.com/cloudwego/eino-ext/components/model/openai"
	"github.com/cloudwego/eino/adk"
	"github.com/cloudwego/eino/components/model"
	"github.com/cloudwego/eino/components/tool"
	"github.com/cloudwego/eino/components/tool/utils"
	"github.com/cloudwego/eino/compose"
	"github.com/cloudwego/eino/schema"
	"github.com/jackc/pgx/v5/pgxpool"
	"yk-tako-eino/internal/runengine"
)

const (
	flowAgentResultName   = "result.json"
	flowAgentFinalRawName = "final.raw.txt"
	flowAgentFinalRawMax  = 64 << 10 // 旁路对质上限；不进成功 result.json
	flowAgentResultMax    = 262_144

	// 回执兜底排空上限：真回执约 400 字节；超限说明上游异常，放弃兜底即可。
	flowAgentReceiptDrainBytes = 65_536
)

var errFlowAgentResultNotJSON = errors.New("flow agent: final result is not JSON")

// writeFlowAgentFinalRaw 把非法终稿原文（可截断）写到 call 目录旁路文件，便于对质。
func writeFlowAgentFinalRaw(callRoot string, raw []byte) error {
	if err := os.MkdirAll(callRoot, 0o700); err != nil {
		return err
	}
	if len(raw) > flowAgentFinalRawMax {
		raw = raw[:flowAgentFinalRawMax]
	}
	return runengine.AtomicWriteFile(filepath.Join(callRoot, flowAgentFinalRawName), raw, 0o600)
}

type flowAgentEnv struct {
	CallID, ExecutionID, RoleDSN, WorkspaceRoot, CallRoot, ProxySocket, AgentName, Ticket string
}

// RunFlowAgent 是 cmd/yktako 的 flow-agent 内部模式入口。普通 .env、模型目录和
// 全局配置均不在这里加载：所有运行输入只能来自 Driver 的出生包。
func RunFlowAgent(ctx context.Context) error {
	env, err := readFlowAgentEnv(os.Environ())
	if err != nil {
		return err
	}
	pool, err := pgxpool.New(ctx, env.RoleDSN)
	if err != nil {
		return errors.New("flow agent: open narrow database role failed")
	}
	defer pool.Close()
	store := &flowAgentPGStore{pool: pool, env: env}
	return runFlowAgent(ctx, env, store, newFlowAgentChatModel)
}

func readFlowAgentEnv(values []string) (flowAgentEnv, error) {
	m := make(map[string]string, len(values))
	for _, item := range values {
		key, value, ok := strings.Cut(item, "=")
		if ok {
			m[key] = value
		}
	}
	env := flowAgentEnv{
		CallID: m["TAKO_FLOW_CALL_ID"], ExecutionID: m["TAKO_FLOW_EXECUTION_ID"],
		RoleDSN: m["TAKO_FLOW_BOOTSTRAP_DSN"], WorkspaceRoot: m["TAKO_FLOW_WORKSPACE_ROOT"],
		CallRoot: m["TAKO_FLOW_CALL_ROOT"], ProxySocket: m["TAKO_FLOW_PROXY_SOCKET"],
		AgentName: m["TAKO_FLOW_AGENT_NAME"], Ticket: m[flowCallTicketEnv],
	}
	for name, value := range map[string]string{
		"TAKO_FLOW_CALL_ID": env.CallID, "TAKO_FLOW_EXECUTION_ID": env.ExecutionID,
		"TAKO_FLOW_BOOTSTRAP_DSN": env.RoleDSN, "TAKO_FLOW_WORKSPACE_ROOT": env.WorkspaceRoot,
		"TAKO_FLOW_CALL_ROOT": env.CallRoot, "TAKO_FLOW_PROXY_SOCKET": env.ProxySocket,
		"TAKO_FLOW_AGENT_NAME": env.AgentName, flowCallTicketEnv: env.Ticket,
	} {
		if strings.TrimSpace(value) == "" || strings.ContainsRune(value, 0) {
			return flowAgentEnv{}, fmt.Errorf("flow agent: missing birth environment %s", name)
		}
	}
	if !flowV2SafeID.MatchString(env.CallID) || !flowV2SafeID.MatchString(env.ExecutionID) || !runengine.ValidAgentName(env.AgentName) {
		return flowAgentEnv{}, errors.New("flow agent: invalid birth identity")
	}
	if !filepath.IsAbs(env.WorkspaceRoot) || filepath.Clean(env.WorkspaceRoot) != env.WorkspaceRoot ||
		!filepath.IsAbs(env.CallRoot) || filepath.Clean(env.CallRoot) != env.CallRoot ||
		!filepath.IsAbs(env.ProxySocket) || filepath.Clean(env.ProxySocket) != env.ProxySocket {
		return flowAgentEnv{}, errors.New("flow agent: birth paths must be canonical absolute paths")
	}
	inside := func(root, path string) bool {
		return path == root || strings.HasPrefix(path, root+string(filepath.Separator))
	}
	if !inside(env.WorkspaceRoot, env.CallRoot) {
		return flowAgentEnv{}, errors.New("flow agent: call root is outside workspace root")
	}
	parts := strings.Split(env.Ticket, ".")
	if len(parts) != 3 || parts[0] != "v1" || parts[1] == "" || parts[2] == "" {
		return flowAgentEnv{}, errors.New("flow agent: invalid call ticket format")
	}
	return env, nil
}

func flowAgentTicketIdentity(ticket string) (FlowTicketIdentity, error) {
	var identity FlowTicketIdentity
	parts := strings.Split(ticket, ".")
	if len(parts) != 3 || parts[0] != "v1" {
		return identity, errors.New("invalid ticket")
	}
	raw, err := base64.RawURLEncoding.Strict().DecodeString(parts[1])
	if err != nil || flowV2DecodeStrictObject(raw, &identity) != nil {
		return FlowTicketIdentity{}, errors.New("invalid ticket payload")
	}
	return identity, nil
}

type flowAgentBootstrap struct {
	TenantID, FlowID, ExecutionID, CallID string
	CallSeq                               int
	Key, Phase, AgentName                 string
	WorkspaceRoot, ContentRoot, CallRoot  string
	AgentSnapshot                         json.RawMessage `json:"agentSnapshot"`
	OutputSchema                          json.RawMessage `json:"outputSchema"`
	Prompt                                string
	ModelRounds                           int
	ReservedBytes                         int64
	ScriptSHA256                          string
	FlowStatus, ExecutionStatus           string
}

type flowAgentFrozenAgent struct {
	V           int       `json:"v"`
	ID          string    `json:"id"`
	Source      string    `json:"source"`
	Name        string    `json:"name"`
	Description string    `json:"description"`
	Spec        runengine.AgentSpec `json:"spec"`
	ModelRef    string    `json:"modelRef"`
	Protocol    string    `json:"protocol"`
	ToolPolicy  string    `json:"toolPolicy"`
	SkillPolicy string    `json:"skillPolicy"`
}

func (b flowAgentBootstrap) validate(env flowAgentEnv) (flowAgentFrozenAgent, error) {
	if b.CallID != env.CallID || b.ExecutionID != env.ExecutionID || b.AgentName != env.AgentName ||
		b.WorkspaceRoot != env.WorkspaceRoot || b.CallRoot != env.CallRoot || b.TenantID == "" || b.FlowID == "" ||
		!flowV2SafeID.MatchString(b.FlowID) {
		return flowAgentFrozenAgent{}, errors.New("flow agent: bootstrap identity does not match birth environment")
	}
	canonicalCallRoot := filepath.Join(env.WorkspaceRoot, "runtime", "flows", b.FlowID, b.ExecutionID, "calls", b.CallID)
	if b.CallRoot != canonicalCallRoot {
		return flowAgentFrozenAgent{}, errors.New("flow agent: bootstrap call root is not canonical")
	}
	if b.FlowStatus != FlowStatusRunning || b.ExecutionStatus != FlowExecutionRunning {
		return flowAgentFrozenAgent{}, errors.New("flow agent: call is not running")
	}
	// model_rounds 是回执推进的计数器（出生=0），不是轮数预算；预算上限由代理在
	// 转发侧强制，这里只核对计数器没跑出词表范围。
	if b.ContentRoot != filepath.Join(env.WorkspaceRoot, "content") || b.ModelRounds < 0 || b.ModelRounds > flowV2MaxModelRounds ||
		b.ReservedBytes < flowAgentResultMax || len(b.Prompt) == 0 || len(b.Prompt) > FlowMaxPromptBytes {
		return flowAgentFrozenAgent{}, errors.New("flow agent: invalid frozen call specification")
	}
	identity, err := flowAgentTicketIdentity(env.Ticket)
	if err != nil || identity.CallID != b.CallID || identity.ExecutionID != b.ExecutionID || identity.TenantID != b.TenantID || identity.PGID <= 0 || identity.Nonce == "" {
		return flowAgentFrozenAgent{}, errors.New("flow agent: call ticket identity does not match birth environment")
	}
	var frozen flowAgentFrozenAgent
	if len(b.AgentSnapshot) == 0 || flowV2DecodeStrictObject(b.AgentSnapshot, &frozen) != nil {
		return flowAgentFrozenAgent{}, errors.New("flow agent: invalid frozen agent snapshot")
	}
	if frozen.V != 1 || frozen.Name != env.AgentName || frozen.Spec.Name != env.AgentName || frozen.ModelRef == "" {
		return flowAgentFrozenAgent{}, errors.New("flow agent: frozen agent identity does not match birth environment")
	}
	// 当前 freezeFlowDriverAgent 尚未冻结 protocol。不能按厂商名猜：猜错会把
	// OpenAI 请求发到 Anthropic 路径。缺字段时明确失败，等待冻结真源补齐。
	if frozen.Protocol != "openai" && frozen.Protocol != "anthropic" {
		return flowAgentFrozenAgent{}, errors.New("flow agent: frozen agent snapshot is missing model protocol")
	}
	return frozen, nil
}

type flowAgentCompletion struct {
	Status, ResultPath, ResultSHA256, ErrorCode, ErrorMessage string
	ResultBytes                                               int64
}

// flowAgentStore 是子代理唯一的数据面。生产实现只能调用 flow_v2_role.sql 授权的
// SECURITY DEFINER 函数；fake 用同一接口验证终态参数，不依赖真实 PG。
type flowAgentStore interface {
	Bootstrap(context.Context) (json.RawMessage, error)
	CheckCancel(context.Context) (bool, string, error)
	Complete(context.Context, flowAgentCompletion) error
	RecordReceipt(context.Context, FlowModelUsageReceipt, string, map[string]any) error
	RecordEvent(context.Context, string, string, map[string]any) error
	Heartbeat(context.Context, string, int, string) error
	ConsumeStorage(context.Context, int64) error
	MaterializeStorage(context.Context, int64) error
	LockFile(context.Context, string) (func(), error)
}

type flowAgentPGStore struct {
	pool *pgxpool.Pool
	env  flowAgentEnv
}

func (s *flowAgentPGStore) conn(ctx context.Context) (*pgxpool.Conn, error) {
	conn, err := s.pool.Acquire(ctx)
	if err != nil {
		return nil, errors.New("flow agent: database connection unavailable")
	}
	if _, err = conn.Exec(ctx, `SET search_path = pg_catalog`); err == nil {
		_, err = conn.Exec(ctx, `SELECT set_config('tako.flow.call_id',$1,false), set_config('tako.flow.workspace_root',$2,false)`, s.env.CallID, s.env.WorkspaceRoot)
	}
	if err != nil {
		conn.Release()
		return nil, errors.New("flow agent: database session setup failed")
	}
	return conn, nil
}

func (s *flowAgentPGStore) Bootstrap(ctx context.Context) (json.RawMessage, error) {
	conn, err := s.conn(ctx)
	if err != nil {
		return nil, err
	}
	defer conn.Release()
	var raw []byte
	err = conn.QueryRow(ctx, `SELECT flow_private.flow_bootstrap()`).Scan(&raw)
	if err != nil {
		return nil, errors.New("flow agent: bootstrap authorization failed")
	}
	return json.RawMessage(raw), nil
}

func (s *flowAgentPGStore) CheckCancel(ctx context.Context) (bool, string, error) {
	conn, err := s.conn(ctx)
	if err != nil {
		return false, "", err
	}
	defer conn.Release()
	var raw []byte
	if err = conn.QueryRow(ctx, `SELECT flow_private.flow_check_cancel($1)`, s.env.CallID).Scan(&raw); err != nil {
		return false, "", errors.New("flow agent: cancellation check failed")
	}
	var state struct {
		Cancel bool   `json:"cancel"`
		Reason string `json:"reason"`
	}
	if err = json.Unmarshal(raw, &state); err != nil {
		return false, "", errors.New("flow agent: invalid cancellation response")
	}
	return state.Cancel, state.Reason, nil
}

func (s *flowAgentPGStore) Complete(ctx context.Context, in flowAgentCompletion) error {
	conn, err := s.conn(ctx)
	if err != nil {
		return err
	}
	defer conn.Release()
	_, err = conn.Exec(ctx, `SELECT flow_private.flow_complete_call($1,$2,$3,$4,$5,$6,$7)`,
		s.env.CallID, in.Status, in.ResultPath, in.ResultSHA256, in.ResultBytes, in.ErrorCode, in.ErrorMessage)
	if err != nil {
		return errors.New("flow agent: terminal transaction failed")
	}
	return nil
}

func (s *flowAgentPGStore) RecordReceipt(ctx context.Context, receipt FlowModelUsageReceipt, signature string, progress map[string]any) error {
	conn, err := s.conn(ctx)
	if err != nil {
		return err
	}
	defer conn.Release()
	raw, err := json.Marshal(receipt)
	if err != nil {
		return err
	}
	progressRaw, err := json.Marshal(progress)
	if err != nil {
		return err
	}
	_, err = conn.Exec(ctx, `SELECT flow_private.flow_record_model_receipt($1,$2,$3,$4)`, s.env.CallID, raw, progressRaw, signature)
	if err != nil {
		return errors.New("flow agent: model receipt submission failed")
	}
	return nil
}

func (s *flowAgentPGStore) RecordEvent(ctx context.Context, kind, summary string, payload map[string]any) error {
	conn, err := s.conn(ctx)
	if err != nil {
		return err
	}
	defer conn.Release()
	raw, err := json.Marshal(payload)
	if err != nil {
		return err
	}
	_, err = conn.Exec(ctx, `SELECT flow_private.flow_record_call_event($1,$2,$3,$4)`, s.env.CallID, kind, summary, raw)
	if err != nil {
		return errors.New("flow agent: call event submission failed")
	}
	return nil
}

func (s *flowAgentPGStore) Heartbeat(ctx context.Context, progress string, count int, command string) error {
	conn, err := s.conn(ctx)
	if err != nil {
		return err
	}
	defer conn.Release()
	_, err = conn.Exec(ctx, `SELECT flow_private.flow_heartbeat($1,$2,$3,$4)`, s.env.CallID, progress, int32(count), command)
	if err != nil {
		return errors.New("flow agent: heartbeat submission failed")
	}
	return nil
}

func (s *flowAgentPGStore) ConsumeStorage(ctx context.Context, adding int64) error {
	if adding <= 0 {
		return nil
	}
	conn, err := s.conn(ctx)
	if err != nil {
		return err
	}
	defer conn.Release()
	var ok bool
	if err = conn.QueryRow(ctx, `SELECT flow_private.flow_consume_call_storage($1,$2)`, s.env.CallID, adding).Scan(&ok); err != nil || !ok {
		return errors.New("flow agent: call storage reservation exhausted")
	}
	return nil
}

func (s *flowAgentPGStore) MaterializeStorage(ctx context.Context, size int64) error {
	conn, err := s.conn(ctx)
	if err != nil {
		return err
	}
	defer conn.Release()
	var ok bool
	if err = conn.QueryRow(ctx, `SELECT flow_private.flow_materialize_call_storage($1,$2)`, s.env.CallID, size).Scan(&ok); err != nil || !ok {
		return errors.New("flow agent: call storage materialization failed")
	}
	return nil
}

func (s *flowAgentPGStore) LockFile(ctx context.Context, path string) (func(), error) {
	conn, err := s.conn(ctx)
	if err != nil {
		return nil, err
	}
	var ok bool
	deadline := time.Now().Add(runengine.LockTimeout)
	for {
		if err = conn.QueryRow(ctx, `SELECT flow_private.flow_file_lock($1,$2)`, s.env.CallID, path).Scan(&ok); err != nil {
			// 查询失败时服务端可能已经取锁但应答丢失；丢弃物理连接，不能回池。
			_ = conn.Conn().Close(context.Background())
			conn.Release()
			return nil, errors.New("flow agent: file lock failed")
		}
		if ok {
			break
		}
		if !time.Now().Before(deadline) {
			conn.Release()
			return nil, runengine.ErrLockTimeout
		}
		timer := time.NewTimer(runengine.LockWaitInterval)
		select {
		case <-ctx.Done():
			timer.Stop()
			conn.Release()
			return nil, ctx.Err()
		case <-timer.C:
		}
	}
	var once sync.Once
	return func() {
		once.Do(func() {
			var released bool
			err := conn.QueryRow(context.Background(), `SELECT flow_private.flow_file_unlock($1,$2)`, s.env.CallID, path).Scan(&released)
			if err != nil || !released {
				// 不能把仍持锁的连接还给池子；关闭物理连接让 PG 释放会话锁。
				_ = conn.Conn().Close(context.Background())
			}
			conn.Release()
		})
	}, nil
}

type flowAgentCancelMiddleware struct {
	*adk.BaseChatModelAgentMiddleware
	store flowAgentStore
	round int
}

func (m *flowAgentCancelMiddleware) BeforeModelRewriteState(ctx context.Context, state *adk.ChatModelAgentState, mc *adk.ModelContext) (context.Context, *adk.ChatModelAgentState, error) {
	m.round++
	cancel, reason, err := m.store.CheckCancel(ctx)
	if err != nil {
		return ctx, state, err
	}
	if cancel {
		if reason == "" {
			reason = "cancelled by driver"
		}
		return ctx, state, fmt.Errorf("flow agent: model round %d refused: %s", m.round, reason)
	}
	progress := map[string]any{"stage": "model", "round": m.round}
	_ = m.store.RecordEvent(ctx, "call_progress", fmt.Sprintf("model round %d", m.round), progress)
	_ = m.store.Heartbeat(ctx, fmt.Sprintf("model round %d", m.round), 0, "")
	return ctx, state, nil
}

type flowAgentFileLocker struct {
	store flowAgentStore
	root  string
}

func (l flowAgentFileLocker) Lock(ctx context.Context, keys []string) (func(), error) {
	keys = runengine.DedupSortedKeys(keys)
	releases := make([]func(), 0, len(keys))
	for _, key := range keys {
		path := fileLockSubjectPath(key)
		rel, err := filepath.Rel(l.root, path)
		if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
			return nil, errors.New("flow agent: file lock path outside workspace")
		}
		release, err := l.store.LockFile(ctx, filepath.ToSlash(rel))
		if err != nil {
			for i := len(releases) - 1; i >= 0; i-- {
				releases[i]()
			}
			return nil, err
		}
		releases = append(releases, release)
	}
	var once sync.Once
	return func() {
		once.Do(func() {
			for i := len(releases) - 1; i >= 0; i-- {
				releases[i]()
			}
		})
	}, nil
}

// fileLockSubject 的键就是 Clean(Abs(path))；显式还原路径，避免把 tenant 前缀或
// 普通 PG advisory-lock 的键格式带进 Flow 的路径授权函数。
func fileLockSubjectPath(subject string) string { return filepath.Clean(subject) }

func flowAgentToolPool(ctx context.Context, boot flowAgentBootstrap, frozen flowAgentFrozenAgent, env flowAgentEnv, store flowAgentStore) ([]tool.BaseTool, error) {
	base, err := flowAgentBaseTools(ctx, boot, frozen, env, store)
	if err != nil {
		return nil, err
	}
	pool, err := flowAgentResolvePool(ctx, frozen.Spec, base)
	if err != nil {
		return nil, errors.New("flow agent: frozen tool policy cannot be applied to the allowed base")
	}
	// 声明面和执行面使用同一集合；再按允许名单硬校验，防未来基座扩展静默越界。
	// 名单与 flowAgentBaseTools 的装配面一致（只读家族+读写两件+get_time+前台 bash+联网两件）。
	allowed := map[string]bool{"read_file": true, "read_text_file": true, "write_file": true, "edit_file": true,
		"list_directory": true, "directory_tree": true, "search_files": true, "get_file_info": true,
		"read_media_file": true, "read_pdf_text": true, "get_time": true, "bash": true,
		"web_search": true, "web_fetch": true}
	for _, t := range pool {
		info, infoErr := t.Info(ctx)
		if infoErr != nil || !allowed[info.Name] {
			return nil, errors.New("flow agent: tool pool escaped the Flow allowlist")
		}
	}
	return pool, nil
}

// Flow 基座只是普通池的子集。exclude_tools 排除基座没有的宿主专属工具
// （如 researcher 排除 bash_output/stop_bash）在这里必须是合法 no-op。
// coder 的显式 tools 也列了这两个宿主专属工具；它们在 Flow 中同样不装配，
// 但不能因此让整个 coder 不可用。其余未知名仍是冻结规格错误。
func flowAgentResolvePool(ctx context.Context, spec runengine.AgentSpec, base []tool.BaseTool) ([]tool.BaseTool, error) {
	if spec.Tools != nil {
		byName, _ := runengine.PoolIndex(ctx, base)
		selected := make([]string, 0, len(*spec.Tools))
		for _, name := range *spec.Tools {
			if _, ok := byName[name]; ok {
				selected = append(selected, name)
				continue
			}
			if name != "bash_output" && name != "stop_bash" {
				return nil, errors.New("flow agent: frozen tools contain a name outside the Flow base")
			}
		}
		return runengine.ResolveToolPool(ctx, runengine.AgentSpec{Name: spec.Name, Tools: &selected}, base)
	}
	if spec.ExcludeTools == nil {
		return append([]tool.BaseTool(nil), base...), nil
	}
	byName, _ := runengine.PoolIndex(ctx, base)
	skip := make(map[string]bool, len(*spec.ExcludeTools))
	for _, name := range *spec.ExcludeTools {
		if _, ok := byName[name]; ok {
			skip[name] = true
		}
	}
	pool := make([]tool.BaseTool, 0, len(base))
	for _, t := range base {
		info, err := t.Info(ctx)
		if err != nil || skip[info.Name] {
			continue
		}
		pool = append(pool, t)
	}
	return pool, nil
}

type flowAgentBashInput struct {
	Command string `json:"command" jsonschema:"description=在本次 call 工作目录执行一条前台 bash 命令；不提供后台执行，输出全文落在本 call 的 .tako/bash/"`
}

func flowAgentBaseTools(ctx context.Context, boot flowAgentBootstrap, frozen flowAgentFrozenAgent, env flowAgentEnv, store flowAgentStore) ([]tool.BaseTool, error) {
	// 文件工具根 = content/：`.` 可读可列，不踩项目根上 seatbelt 拒写／拒列（doc/98 第 4 节）。
	contentRoot := boot.ContentRoot
	runtimeRoot := filepath.Join(boot.WorkspaceRoot, "runtime")
	ref := runengine.WorkspaceRef{
		TenantID: boot.TenantID, Root: contentRoot, RuntimeRoot: runtimeRoot,
		CallSpillRoot: boot.CallRoot, MaxBytes: boot.ReservedBytes,
	}
	ref.Reserve = func(adding int) (func(), error) {
		if adding <= 0 {
			return func() {}, nil
		}
		if int64(adding) > boot.ReservedBytes {
			return nil, runengine.ErrStorageQuota
		}
		if err := store.ConsumeStorage(ctx, int64(adding)); err != nil {
			return nil, err
		}
		return func() {}, nil // SQL consume 是永久计入，不提供虚假的回滚释放。
	}
	ctx = runengine.WithWorkspace(ctx, ref)
	ctx = runengine.WithFileLocker(ctx, flowAgentFileLocker{store: store, root: contentRoot})
	ctx = runengine.WithFileBaseline(ctx, runengine.NewFileBaseline())
	ctx = context.WithValue(ctx, runengine.CallerNameKey{}, boot.AgentName)
	// noteBox 只提供 call 级 bash 文件序号，不创建 session/run，也不写运行账本。
	ctx = runengine.WithNoteBox(ctx, runengine.NewNoteBox("", runengine.RunID(boot.CallID), 0))
	// 联网两件经 call 代理出站（95-flow-net-hitl）：ticket 与 socket 来自出生 env。
	gateway := newFlowNetOutbound(env.ProxySocket, env.Ticket)
	vendor := frozen.ModelRef
	if i := strings.Index(frozen.ModelRef, "/"); i >= 0 {
		vendor = frozen.ModelRef[:i]
	}
	factories := []struct {
		name string
		make func() (tool.BaseTool, error)
	}{
		{"read_file", func() (tool.BaseTool, error) { return runengine.NewReadFileTool(contentRoot) }},
		{"read_text_file", func() (tool.BaseTool, error) { return runengine.NewReadTextFileTool(contentRoot) }},
		{"write_file", func() (tool.BaseTool, error) { return runengine.NewWriteFileTool(contentRoot) }},
		{"edit_file", func() (tool.BaseTool, error) { return runengine.NewEditFileTool(contentRoot) }},
		// 施工包 §工具面：只读家族必给；媒体/PDF 在子代理无 Store，只解 workspace 内普通路径。
		{"list_directory", func() (tool.BaseTool, error) { return runengine.NewListDirectoryTool(contentRoot) }},
		{"directory_tree", func() (tool.BaseTool, error) { return runengine.NewDirectoryTreeTool(contentRoot) }},
		{"search_files", func() (tool.BaseTool, error) { return runengine.NewSearchFilesTool(contentRoot) }},
		{"get_file_info", func() (tool.BaseTool, error) { return runengine.NewGetFileInfoTool(contentRoot) }},
		{"read_media_file", func() (tool.BaseTool, error) { return runengine.NewReadMediaFileTool(nil, contentRoot) }},
		{"read_pdf_text", func() (tool.BaseTool, error) { return runengine.NewReadPDFTextTool(nil, contentRoot) }},
		{"get_time", runengine.NewGetTimeTool},
		{"bash", func() (tool.BaseTool, error) { return newFlowAgentBashTool(ctx, boot, store) }},
		{"web_search", func() (tool.BaseTool, error) { return newFlowWebSearchTool(contentRoot, nil, gateway, vendor) }},
		{"web_fetch", func() (tool.BaseTool, error) { return newFlowWebFetchTool(contentRoot, nil, gateway, vendor) }},
	}
	pool := make([]tool.BaseTool, 0, len(factories))
	for _, f := range factories {
		t, err := f.make()
		if err != nil {
			return nil, fmt.Errorf("flow agent: construct %s failed", f.name)
		}
		pool = append(pool, runengine.WrapToolErrors(t))
	}
	return pool, nil
}

func newFlowAgentBashTool(ctx context.Context, boot flowAgentBootstrap, store flowAgentStore) (tool.BaseTool, error) {
	return utils.InferTool("bash", "在本次 call 工作目录执行一条前台 bash 命令并返回退出码与 stdout/stderr；不会转后台，也没有固定墙钟上限。输出全文落本 call 的 .tako/bash/。",
		func(callCtx context.Context, in flowAgentBashInput) (string, error) {
			if strings.TrimSpace(in.Command) == "" {
				return "", errors.New("command 不能为空")
			}
			_ = store.Heartbeat(callCtx, "bash running", 1, in.Command)
			out, runErr := runFlowAgentBash(callCtx, boot, store, in.Command)
			_ = store.Heartbeat(context.WithoutCancel(callCtx), "bash finished", 0, "")
			return out, runErr
		})
}

// Flow 的网络/文件围栏由 Driver 的进程启动面负责，Agent 不再套普通 run 的沙箱。
// 这里只做前台执行、最小 env 和进程组清理；票与 RoleDSN 都不进子进程 env。
func runFlowAgentBash(ctx context.Context, boot flowAgentBootstrap, store flowAgentStore, command string) (string, error) {
	// 子代理进程已经由 Driver 套过 Flow 沙箱；这里直接 exec，避免再套普通 run 的
	// seatbelt/bwrap（那份 profile 会挡住 Flow 必需的 PG 与模型代理）。
	cmd := exec.CommandContext(ctx, "bash", "-c", command)
	cmd.Dir = boot.CallRoot
	if runtime.GOOS == "linux" {
		// Linux 还有调用叶子 cgroup 兜底；自成进程组便于 ctx 取消时连孙进程一起收。
		cmd.SysProcAttr = runengine.ProcGroupAttr()
	}
	// macOS 按 doc/92 §3.3 继承子代理的调用组，不再建嵌套组；Driver 按 PGID 清整组。
	cmd.Env = append(cmd.Env, "PATH="+runengine.SubprocessPath(boot.WorkspaceRoot, runengine.ToolsRootFor(ctx, boot.WorkspaceRoot)))
	for _, key := range runengine.BashEnvWhitelist {
		if value, ok := os.LookupEnv(key); ok {
			cmd.Env = append(cmd.Env, key+"="+value)
		}
	}
	runID, seq := boot.CallID, 1
	if box := runengine.NoteBoxFrom(ctx); box != nil {
		runID, seq = string(box.Run), box.TickBash()
	}
	spill := &runengine.BashSpill{DirAbs: filepath.Join(boot.CallRoot, ".tako", "bash", runengine.SanitizePathSegment(runID)), Seq: seq}
	rel, relErr := filepath.Rel(boot.WorkspaceRoot, spill.DirAbs)
	if relErr != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return "", errors.New("flow agent: bash spill path escaped workspace")
	}
	spill.DirRel = filepath.ToSlash(rel)
	stdout := &runengine.TailCollector{Cap: runengine.BashOutputCap, SpillCap: int(boot.ReservedBytes), Spill: spill, Ext: "out", Force: true}
	stderr := &runengine.TailCollector{Cap: runengine.BashOutputCap, SpillCap: int(boot.ReservedBytes), Spill: spill, Ext: "err", Force: true}
	cmd.Stdout = &flowAgentStorageWriter{ctx: ctx, store: store, next: stdout}
	cmd.Stderr = &flowAgentStorageWriter{ctx: ctx, store: store, next: stderr}
	cmd.WaitDelay = 3 * time.Second
	if err := cmd.Start(); err != nil {
		return "", fmt.Errorf("bash 启动失败: %w", err)
	}
	done := make(chan struct{})
	go func() {
		select {
		case <-ctx.Done():
			if cmd.SysProcAttr != nil {
				runengine.KillProcessGroup(int64(cmd.Process.Pid))
			}
		case <-done:
		}
	}()
	err := cmd.Wait()
	close(done)
	stdout.CloseSpill()
	stderr.CloseSpill()
	// 普通 tailCollector 的落盘失败是 fail-open；Flow 要求全文可追溯，必须先验证
	// 两个非空流都落全，再把这批字节登记为实际产物。
	for _, stream := range []*runengine.TailCollector{stdout, stderr} {
		if stream.Total == 0 {
			continue
		}
		if stream.SpillOff || stream.RelPath == "" {
			return "", errors.New("flow agent: full bash output could not be persisted")
		}
		info, statErr := os.Stat(filepath.Join(spill.DirAbs, filepath.Base(stream.RelPath)))
		if statErr != nil || info.Size() != stream.Total {
			return "", errors.New("flow agent: persisted bash output is incomplete")
		}
	}
	materializeCtx, cancelMaterialize := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
	defer cancelMaterialize()
	if err := store.MaterializeStorage(materializeCtx, stdout.Total+stderr.Total); err != nil {
		return runengine.OutputSections(stdout, stderr), err
	}
	if ctx.Err() != nil {
		return "", fmt.Errorf("bash 被终止，死前输出：%s\n原因: %w", runengine.OutputSections(stdout, stderr), ctx.Err())
	}
	code := 0
	if err != nil {
		if exit, ok := err.(*exec.ExitError); ok {
			code = exit.ExitCode()
		} else {
			return "", fmt.Errorf("bash 执行失败: %w", err)
		}
	}
	return fmt.Sprintf("退出码：%d\n%s", code, runengine.OutputSections(stdout, stderr)), nil
}

type flowAgentModelFactory func(context.Context, flowAgentBootstrap, flowAgentFrozenAgent, flowAgentEnv, flowAgentStore) (model.ToolCallingChatModel, error)

func newFlowAgentChatModel(ctx context.Context, boot flowAgentBootstrap, frozen flowAgentFrozenAgent, env flowAgentEnv, store flowAgentStore) (model.ToolCallingChatModel, error) {
	_, name, ok := strings.Cut(frozen.ModelRef, "/")
	if !ok || name == "" || strings.ContainsAny(name, "\r\n") {
		return nil, errors.New("flow agent: invalid frozen model reference")
	}
	transport := &flowAgentHTTPTransport{socket: env.ProxySocket, ticket: env.Ticket, protocol: frozen.Protocol,
		tenantID: boot.TenantID, callID: env.CallID, model: name, store: store}
	// tenantId 在 bootstrap 后由调用方补齐；Receipt 的验签由 PG 完成，子代理不持密钥。
	client := &http.Client{Transport: transport, Timeout: 0}
	dialer := &net.Dialer{Timeout: 10 * time.Second}
	transport.base = &http.Transport{Proxy: nil, DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		return dialer.DialContext(ctx, "unix", env.ProxySocket)
	}}
	// 与 internal/config 的客户端同规：go-openai 在 BaseURL 后直拼 /chat/completions，
	// BaseURL 必须带 /v1；anthropic SDK 自己拼 /v1/messages，BaseURL 不带。路径对齐
	// 真实厂商，代理只认 /v1/chat/completions 与 /v1/messages。
	temp := float32(0)
	var chat model.ToolCallingChatModel
	var err error
	switch frozen.Protocol {
	case "openai":
		chat, err = openai.NewChatModel(ctx, &openai.ChatModelConfig{APIKey: env.Ticket, BaseURL: "http://localhost/v1", Model: name, Temperature: &temp, HTTPClient: client})
	case "anthropic":
		anthropicBase := "http://localhost"
		chat, err = claude.NewChatModel(ctx, &claude.Config{APIKey: env.Ticket, BaseURL: &anthropicBase, Model: name, Temperature: &temp, HTTPClient: client})
	}
	if err != nil {
		return nil, errors.New("flow agent: model client construction failed")
	}
	return chat, nil
}

// flowAgentHTTPTransport 保留现有 OpenAI/Anthropic 协议实现，只替换传输面：
// HTTP/1.1 + UDS + Bearer ticket；OpenAI stream 显式要 usage；EOF 后提交 trailer。

// flowAgentStorageWriter 在字节交给 tailCollector 之前先 consume；拒绝时一个字节也
// 不落盘，避免命令写完才得知超配额、留下没有账的产物。两路各自 consume，结束后
// 按实际全文字节 materialize； consume 是永久计入，失败也不做虚假回滚。
type flowAgentStorageWriter struct {
	ctx   context.Context
	store flowAgentStore
	next  io.Writer
}

func (w *flowAgentStorageWriter) Write(p []byte) (int, error) {
	if len(p) == 0 {
		return 0, nil
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(w.ctx), 10*time.Second)
	defer cancel()
	if err := w.store.ConsumeStorage(ctx, int64(len(p))); err != nil {
		return 0, err
	}
	return w.next.Write(p)
}

type flowAgentHTTPTransport struct {
	base     http.RoundTripper
	socket   string
	ticket   string
	protocol string
	tenantID string
	callID   string
	model    string
	store    flowAgentStore
}

func (t *flowAgentHTTPTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	clone := req.Clone(req.Context())
	clone.Header = req.Header.Clone()
	clone.Header.Set("Authorization", "Bearer "+t.ticket)
	clone.Header.Set("Accept", "application/json, text/event-stream")
	if t.protocol == "openai" && req.Body != nil {
		raw, err := io.ReadAll(io.LimitReader(req.Body, flowV2ProxyMaxRequestBytes+1))
		req.Body.Close()
		if err != nil || len(raw) > flowV2ProxyMaxRequestBytes {
			return nil, errors.New("flow agent: invalid model request body")
		}
		var body map[string]any
		if json.Unmarshal(raw, &body) != nil {
			return nil, errors.New("flow agent: invalid model request JSON")
		}
		if stream, _ := body["stream"].(bool); stream {
			options, _ := body["stream_options"].(map[string]any)
			if options == nil {
				options = map[string]any{}
			}
			options["include_usage"] = true
			body["stream_options"] = options
			raw, err = json.Marshal(body)
			if err != nil {
				return nil, err
			}
		}
		clone.Body = io.NopCloser(bytes.NewReader(raw))
		clone.ContentLength = int64(len(raw))
		clone.Header.Set("Content-Type", "application/json")
	}
	resp, err := t.base.RoundTrip(clone)
	if err != nil {
		return nil, errors.New("flow agent: model proxy request failed")
	}
	resp.Body = &flowAgentReceiptBody{ReadCloser: resp.Body, transport: t, trailer: resp.Trailer}
	return resp, nil
}

type flowAgentReceiptBody struct {
	io.ReadCloser
	transport *flowAgentHTTPTransport
	trailer   http.Header
	once      sync.Once
}

func (b *flowAgentReceiptBody) Read(p []byte) (int, error) {
	n, err := b.ReadCloser.Read(p)
	if err == io.EOF {
		b.once.Do(func() { b.transport.submitReceipt(b.trailer) })
	}
	return n, err
}

func (b *flowAgentReceiptBody) Close() error {
	// go-openai 用 json.Decoder 解完顶层对象就停读，chunked 收尾与 trailer 段留在
	// 流里；Go 只在 body 读到 EOF 时才把真实 trailer 合并进 resp.Trailer。Close
	// 先有界排空剩余字节触发合并，SDK 路径的回执兜底才可见。上限按回执体量放大，
	// 防异常上游把排空变成无界读。
	b.drain(flowAgentReceiptDrainBytes)
	err := b.ReadCloser.Close()
	b.once.Do(func() { b.transport.submitReceipt(b.trailer) })
	return err
}

func (b *flowAgentReceiptBody) drain(limit int) {
	buf := make([]byte, 4096)
	for total := 0; total < limit; {
		n, err := b.ReadCloser.Read(buf)
		total += n
		if err != nil {
			return
		}
	}
}

func (t *flowAgentHTTPTransport) submitReceipt(header http.Header) {
	encoded := header.Get("X-Tako-Flow-Receipt")
	signature := header.Get("X-Tako-Flow-Receipt-Signature")
	if encoded == "" && signature == "" {
		log.Printf("flow agent: model response has no usage receipt trailer")
		return
	}
	raw, err := base64.RawURLEncoding.Strict().DecodeString(encoded)
	if err != nil || signature == "" || t.tenantID == "" {
		log.Printf("flow agent: model usage receipt trailer is invalid")
		return
	}
	var receipt FlowModelUsageReceipt
	if flowV2DecodeStrictObject(raw, &receipt) != nil || receipt.TenantID != t.tenantID || receipt.CallID != t.callID || receipt.Model != t.model {
		log.Printf("flow agent: model usage receipt identity mismatch")
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	progress := map[string]any{"stage": "model_receipt", "round": receipt.RoundNo, "source": "http_trailer_retry"}
	if err := t.store.RecordReceipt(ctx, receipt, signature, progress); err != nil {
		// Driver 已直接入账；这里失败不重复记账，只留不含票/DSN 的本地诊断。
		log.Printf("flow agent: model usage receipt retry failed: %v", err)
	}
}

func runFlowAgent(ctx context.Context, env flowAgentEnv, store flowAgentStore, factory flowAgentModelFactory) (retErr error) {
	boot := flowAgentBootstrap{}
	bootstrapRaw, err := store.Bootstrap(ctx)
	if err != nil {
		return err
	}
	if err = flowV2DecodeStrictObject(bootstrapRaw, &boot); err != nil {
		return errors.New("flow agent: invalid bootstrap response")
	}
	frozen, err := boot.validate(env)
	if err != nil {
		return err
	}
	probeCtx, cancelProbe := context.WithCancel(ctx)
	defer cancelProbe()
	if ticket, ticketErr := flowAgentTicketIdentity(env.Ticket); ticketErr == nil {
		go runFlowSandboxProbeWatcher(probeCtx, env, boot, ticket)
	}
	// 只有 bootstrap 身份核实后才允许写业务终态。失败路径用独立短超时，避免
	// 调用方取消后把 reservation 永久留在 running。
	defer func() {
		if retErr == nil {
			return
		}
		code, message := "agent_failed", runengine.PublicFailureMessage(retErr, env.Ticket, env.RoleDSN)
		if message == "" {
			message = "flow agent execution failed"
		}
		if retErr.Error() == "flow agent: model round refused: cancelled by driver" {
			code, message = "agent_cancelled", "flow agent cancelled before a model round"
		}
		if errors.Is(retErr, errFlowAgentResultNotJSON) {
			code, message = "result_not_json", retErr.Error()
		}
		finishCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		if err := store.Complete(finishCtx, flowAgentCompletion{Status: "failed", ErrorCode: code, ErrorMessage: message}); err != nil {
			log.Printf("flow agent: failed terminal transaction could not be recorded")
		}
	}()
	pool, err := flowAgentToolPool(ctx, boot, frozen, env, store)
	if err != nil {
		return err
	}
	chat, err := factory(ctx, boot, frozen, env, store)
	if err != nil {
		return err
	}
	agent, err := adk.NewChatModelAgent(ctx, &adk.ChatModelAgentConfig{
		Name: frozen.Name, Description: frozen.Spec.Description, Instruction: frozen.Spec.Prompt + "\n\n" + flowAgentOutputInstruction(boot.OutputSchema),
		Model: chat, MaxIterations: FlowMaxModelRounds,
		ToolsConfig: adk.ToolsConfig{ToolsNodeConfig: compose.ToolsNodeConfig{Tools: pool, UnknownToolsHandler: runengine.UnknownToolReplier}, EmitInternalEvents: true},
		Handlers:    []adk.ChatModelAgentMiddleware{&flowAgentCancelMiddleware{BaseChatModelAgentMiddleware: &adk.BaseChatModelAgentMiddleware{}, store: store}},
	})
	if err != nil {
		return errors.New("flow agent: ADK agent construction failed")
	}
	iter := agent.Run(ctx, &adk.AgentInput{Messages: []*schema.Message{{Role: schema.User, Content: boot.Prompt}}})
	var final *schema.Message
	for {
		event, ok := iter.Next()
		if !ok {
			break
		}
		if event.Err != nil {
			// 真因能拿到就入库／回传（脱敏后）；完整原文仍打 agent.log 便于对照。
			log.Printf("flow agent: agent execution error: %v", event.Err)
			msg := runengine.PublicFailureMessage(event.Err, env.Ticket, env.RoleDSN)
			if msg == "" {
				msg = "flow agent execution failed"
			}
			return errors.New(msg)
		}
		if event.Output == nil || event.Output.MessageOutput == nil {
			continue
		}
		out := event.Output.MessageOutput
		if out.Message != nil && out.Message.Role == schema.Assistant {
			final = out.Message
		} else if out.MessageStream != nil {
			msg, streamErr := schema.ConcatMessageStream(out.MessageStream)
			if streamErr != nil {
				return errors.New("flow agent: agent output stream failed")
			}
			if msg.Role == schema.Assistant {
				final = msg
			}
		}
	}
	if final == nil || len(final.Content) == 0 {
		return errors.New("flow agent: agent returned no final result")
	}
	raw := []byte(final.Content)
	if len(raw) > flowAgentResultMax {
		return errors.New("flow agent: final result is not bounded JSON")
	}
	// 剥围栏兜底（95-flow-net-hitl §4.6）：模型常回 ```json … ```；response_format
	// 因与 tools 冲突降档后仍可能带围栏。剥不出且不是合法 JSON → result_not_json + raw 旁路（doc/98 第 3 节）。
	if !json.Valid(raw) {
		if stripped, ok := stripJSONFence(raw); ok {
			raw = stripped
		} else {
			_ = writeFlowAgentFinalRaw(boot.CallRoot, raw)
			return fmt.Errorf("%w: final reply is not valid JSON", errFlowAgentResultNotJSON)
		}
	}
	if len(boot.OutputSchema) > 0 && string(boot.OutputSchema) != "null" {
		compiled, compileErr := compileFlowOutputSchema(boot.OutputSchema)
		if compileErr != nil {
			return errors.New("flow agent: frozen output schema is invalid")
		}
		var value any
		decoder := json.NewDecoder(bytes.NewReader(raw))
		decoder.UseNumber()
		if decoder.Decode(&value) != nil || compiled.Validate(value) != nil {
			return errors.New("flow agent: final result does not satisfy frozen output schema")
		}
	}
	if err = os.MkdirAll(boot.CallRoot, 0o700); err != nil {
		return errors.New("flow agent: create call result directory failed")
	}
	path := filepath.Join(boot.CallRoot, flowAgentResultName)
	relative, relErr := filepath.Rel(env.WorkspaceRoot, path)
	expectedRelative := filepath.Join("runtime", "flows", boot.FlowID, boot.ExecutionID, "calls", boot.CallID, flowAgentResultName)
	if relErr != nil || relative != expectedRelative {
		return errors.New("flow agent: result path escaped exact call root")
	}
	// 先 consume 再落盘：配额拒绝时不能留下无账 result.json。
	if err = store.ConsumeStorage(ctx, int64(len(raw))); err != nil {
		return err
	}
	if err = runengine.AtomicWriteFile(path, raw, 0o600); err != nil {
		return errors.New("flow agent: atomic result write failed")
	}
	sum := sha256.Sum256(raw)
	if err = store.MaterializeStorage(ctx, int64(len(raw))); err != nil {
		return err
	}
	finishCtx, cancelFinish := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
	defer cancelFinish()
	if err = store.Complete(finishCtx, flowAgentCompletion{Status: "succeeded", ResultPath: filepath.ToSlash(relative),
		ResultSHA256: hex.EncodeToString(sum[:]), ResultBytes: int64(len(raw))}); err != nil {
		return err
	}
	return nil
}

func flowAgentOutputInstruction(schemaJSON json.RawMessage) string {
	if len(schemaJSON) == 0 || string(schemaJSON) == "null" {
		return "你的最终回复只能是一个 JSON 对象。程序会把它原子写入 result.json，不要把摘要当作已完成。"
	}
	return "你的最终回复只能是一个 JSON 值，并必须满足以下冻结 output schema；程序会验证后原子写入 result.json：\n" + string(schemaJSON)
}


// stripJSONFence 剥 ``` / ```json 围栏（95-flow-net-hitl §4.6）。内层必须是合法 JSON
// 才算剥成功；剥不出返回 ok=false，调用方按原字节继续判。
func stripJSONFence(raw []byte) ([]byte, bool) {
	s := strings.TrimSpace(string(raw))
	if !strings.HasPrefix(s, "```") {
		return nil, false
	}
	s = strings.TrimSpace(strings.TrimPrefix(s, "```"))
	if len(s) >= 4 && strings.EqualFold(s[:4], "json") {
		s = strings.TrimSpace(s[4:])
	}
	idx := strings.LastIndex(s, "```")
	if idx < 0 {
		return nil, false
	}
	inner := strings.TrimSpace(s[:idx])
	if inner == "" || !json.Valid([]byte(inner)) {
		return nil, false
	}
	return []byte(inner), true
}
