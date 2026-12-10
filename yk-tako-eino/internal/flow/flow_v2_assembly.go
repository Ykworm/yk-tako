package flow

// Flow v2 的生产装配适配层。这里只连接普通业务 PG、在 Driver 内解封租户模型
// 配置，并协调“代理先建、真实 call ticket 在 fork 后才知道”的启动顺序。

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/Ykworm/yk-tako-mem/modelconfig"
	"github.com/jackc/pgx/v5"
	"gorm.io/driver/postgres"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"
	"yk-tako-eino/internal/runengine"
)

// FlowResolvedModel 只在 Driver 内传递。APIKey 不进入快照、日志、错误或子进程环境。
type FlowResolvedModel struct {
	Ref      string
	ModelID  string
	Protocol string
	BaseURL  string
	APIKey   string
}

// FlowModelRouteSource 是 config.ModelRegistry 的无客户端解析接缝。它不创建 Eino
// ChatModel，也不缓存密钥；实现只能由内部 Driver 调用。
type FlowModelRouteSource interface {
	ResolveFlowRoute(env map[string]string, ref string) (FlowResolvedModel, error)
}

type FlowDriverAssemblyConfig struct {
	PGDSN                 string
	RoleAdminDSN          string
	WorkspaceRoot         string
	PlatformEnv           map[string]string
	ModelRoutes           FlowModelRouteSource
	Sandbox               FlowSandbox
	Network               FlowNetworkProvider
	BinaryPath            string
	CgroupRoot            string
	NetNSPrefix           string
	Heartbeat             time.Duration
	StopGrace             time.Duration
	CallStorageBytes      int64
	ExecutionStorageBytes int64
}

type FlowDriverAssembly struct {
	Store     FlowDriverStore
	Hosts     FlowHostRunner
	Processes FlowProcessStarter
	Models    FlowModelResolver
	Proxies   FlowCallProxyFactory
	Close     func() error
}

var flowDriverProviderConfigEnv = regexp.MustCompile(`^TAKO_PROVIDER_[A-Z0-9]+_(BASE_URL|PROTOCOL)$`)

// FlowDriverBirthEnvironment 精确挑选内部 Driver 需要的非模型密钥配置。普通
// *_API_KEY 不复制；租户密钥只从 PG runtime config 解封。Flow 调优值也都是固定
// 变量名，不使用 TAKO_FLOW_* 前缀放行。
func FlowDriverBirthEnvironment(source map[string]string) map[string]string {
	out := map[string]string{}
	for _, key := range []string{
		"TAKO_PG_DSN", "TAKO_MODEL",
		"TAKO_JWT_SECRET", "TAKO_JWT_SECRET_PREVIOUS", "TAKO_DATA_KEY", "TAKO_DATA_KEY_PREVIOUS",
		"TAKO_FLOW_HEARTBEAT", "TAKO_FLOW_STOP_GRACE",
		"TAKO_FLOW_CALL_STORAGE_BYTES", "TAKO_FLOW_EXECUTION_STORAGE_BYTES", "TAKO_FLOW_NETNS_PREFIX",
		"TAKO_FLOW_ACCEPTANCE", "TAKO_FLOW_CRASH_CONTROL", "TAKO_FLOW_CRASH_WINDOW", "TAKO_FLOW_CRASH_TARGET",
		"OLLAMA_BASE_URL", "OLLAMA_HOST",
	} {
		if value := source[key]; value != "" {
			out[key] = value
		}
	}
	for key, value := range source {
		if flowDriverProviderConfigEnv.MatchString(key) && value != "" {
			out[key] = value
		}
	}
	return out
}

// OpenFlowDriverStore 只打开业务 PG，不连 Redis、不跑普通引擎 AutoMigrate。
func OpenFlowDriverStore(ctx context.Context, pgDSN, workspaceRoot string) (*Store, error) {
	if strings.TrimSpace(pgDSN) == "" {
		return nil, errors.New("Flow Driver business PostgreSQL DSN is required")
	}
	if workspaceRoot == "" || !filepath.IsAbs(workspaceRoot) {
		return nil, errors.New("Flow Driver workspace root must be absolute")
	}
	db, err := gorm.Open(postgres.Open(pgDSN), &gorm.Config{TranslateError: true, Logger: logger.Default.LogMode(logger.Silent)})
	if err != nil {
		return nil, errors.New("open Flow Driver business PostgreSQL store failed")
	}
	sqlDB, err := db.DB()
	if err != nil {
		return nil, errors.New("get Flow Driver business PostgreSQL connection failed")
	}
	if err := sqlDB.PingContext(ctx); err != nil {
		_ = sqlDB.Close()
		return nil, errors.New("ping Flow Driver business PostgreSQL store failed")
	}
	return newDriverStore(db, workspaceRoot), nil
}

// CloseFlowDriverStore 关闭 PG-only Store；普通 Store.Close 还要求 Redis 句柄。
func CloseFlowDriverStore(store *Store) error {
	if store == nil || store.db == nil {
		return nil
	}
	sqlDB, err := store.db.DB()
	if err != nil {
		return err
	}
	return sqlDB.Close()
}

// flowPostgresConnectionURL 同时接受 URL 与 keyword DSN，并转换成被既有
// flowChildRoleDSN 消费的 URL 模板。凭据只在该模板内替换，不日志化。
func flowPostgresConnectionURL(dsn string) (string, error) {
	cfg, err := pgx.ParseConfig(dsn)
	if err != nil || cfg.Database == "" || cfg.Host == "" || cfg.Port == 0 {
		return "", errors.New("invalid Flow PostgreSQL DSN")
	}
	query := url.Values{}
	for key, value := range cfg.RuntimeParams {
		query.Set(key, value)
	}
	host := cfg.Host
	if strings.HasPrefix(host, "/") {
		query.Set("host", host)
		host = "localhost"
	}
	u := &url.URL{
		Scheme:   "postgres",
		Host:     net.JoinHostPort(host, strconv.Itoa(int(cfg.Port))),
		Path:     "/" + cfg.Database,
		RawQuery: query.Encode(),
	}
	if cfg.User != "" {
		u.User = url.UserPassword(cfg.User, cfg.Password)
	}
	return u.String(), nil
}

// PreflightFlowRoleAdminDSN 用独立管理连接实际建、删一个随机预检角色。Ping 或
// 仅解析 DSN 都不能证明 CREATE/ALTER/DROP ROLE 与窄函数授权能力。
func PreflightFlowRoleAdminDSN(ctx context.Context, dsn string) error {
	if strings.TrimSpace(dsn) == "" {
		return errors.New("Flow role-admin DSN is required")
	}
	if _, err := flowPostgresConnectionURL(dsn); err != nil {
		return err
	}
	db, err := gorm.Open(postgres.Open(dsn), &gorm.Config{TranslateError: true, Logger: logger.Default.LogMode(logger.Silent)})
	if err != nil {
		return errors.New("open Flow role-admin preflight connection failed")
	}
	sqlDB, err := db.DB()
	if err != nil {
		return errors.New("get Flow role-admin preflight connection failed")
	}
	defer sqlDB.Close()
	if err := sqlDB.PingContext(ctx); err != nil {
		return errors.New("ping Flow role-admin preflight connection failed")
	}
	var random [16]byte
	if _, err := rand.Read(random[:]); err != nil {
		return errors.New("generate Flow role-admin preflight identity failed")
	}
	callID := "fc_preflight_" + base64.RawURLEncoding.EncodeToString(random[:])
	password := base64.RawURLEncoding.EncodeToString(random[:]) + base64.RawURLEncoding.EncodeToString(random[:])
	if err := CreateFlowV2CallRole(ctx, db, callID, password); err != nil {
		return fmt.Errorf("Flow role-admin preflight cannot create a call role: %w", err)
	}
	if err := DropFlowV2CallRole(ctx, db, callID); err != nil {
		return fmt.Errorf("Flow role-admin preflight cannot drop a call role: %w", err)
	}
	return nil
}

// AssembleFlowDriver 装配同一二进制的 Driver：PG-only Store、HostRunner、
// ProcessAdapter、严格模型解析与 call 级 HTTP proxy。
func AssembleFlowDriver(ctx context.Context, cfg FlowDriverAssemblyConfig) (FlowDriverAssembly, error) {
	if cfg.ModelRoutes == nil {
		return FlowDriverAssembly{}, errors.New("Flow model route source is required")
	}
	if cfg.WorkspaceRoot == "" || !filepath.IsAbs(cfg.WorkspaceRoot) {
		return FlowDriverAssembly{}, errors.New("Flow Driver workspace root must be absolute")
	}
	if cfg.Heartbeat <= 0 || cfg.StopGrace <= 0 {
		return FlowDriverAssembly{}, errors.New("Flow Driver heartbeat and stop grace are required")
	}
	childDSN, err := flowPostgresConnectionURL(cfg.RoleAdminDSN)
	if err != nil {
		return FlowDriverAssembly{}, fmt.Errorf("Flow role-admin connection template: %w", err)
	}
	store, err := OpenFlowDriverStore(ctx, cfg.PGDSN, cfg.WorkspaceRoot)
	if err != nil {
		return FlowDriverAssembly{}, err
	}
	closeStore := func() error { return CloseFlowDriverStore(store) }
	fail := func(err error) (FlowDriverAssembly, error) {
		_ = closeStore()
		return FlowDriverAssembly{}, err
	}
	if cfg.Sandbox == nil {
		cfg.Sandbox = NewFlowSandbox()
	}
	if cfg.Network == nil {
		cfg.Network, err = NewFlowNetworkProviderForStore(store, FlowNetworkOptions{NetNSPrefix: cfg.NetNSPrefix})
		if err != nil {
			return fail(fmt.Errorf("assemble Flow Driver network provider: %w", err))
		}
	}
	// NetGate 挂在模型解析器上：Driver 是 PG-only；SSE 由引擎旁路轮询 pending 行推出。
	netGate := NewFlowNetGate(store.db)
	models := &flowTenantModelResolver{store: store, source: cfg.ModelRoutes, platform: cfg.PlatformEnv, client: newFlowModelHTTPClient(), netGate: netGate}
	pgStore, err := NewFlowDriverPGStore(store, FlowDriverPGStoreConfig{
		WorkspaceRoot: cfg.WorkspaceRoot, ChildPGDSN: childDSN,
		HeartbeatLeaseTTL: cfg.Heartbeat * 6, CallStorageBytes: cfg.CallStorageBytes,
		ExecutionStorageBytes: cfg.ExecutionStorageBytes,
		FreezeAgent: func(ctx context.Context, tx *gorm.DB, tenantID, userID, agentName string) (string, string, error) {
			return freezeFlowAgentWithProtocol(ctx, tx, tenantID, userID, agentName, models)
		},
	})
	if err != nil {
		return fail(err)
	}
	processes, err := NewFlowProcessAdapter(store, cfg.Sandbox, FlowProcessOptions{
		BinaryPath: cfg.BinaryPath, CgroupRoot: cfg.CgroupRoot, ClearGrace: cfg.StopGrace, Network: cfg.Network,
	})
	if err != nil {
		return fail(err)
	}
	coordinator := &flowCallProxyCoordinator{base: processes, calls: map[string]*flowCallProxyBinding{}}
	return FlowDriverAssembly{
		Store: pgStore, Hosts: processes.HostRunner(), Processes: coordinator, Models: models,
		Proxies: coordinator.factory, Close: closeStore,
	}, nil
}

type flowTenantModelResolver struct {
	store    *Store
	source   FlowModelRouteSource
	platform map[string]string
	client   *http.Client
	netGate  *FlowNetGate
}

func newFlowModelHTTPClient() *http.Client {
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.Proxy = nil
	return &http.Client{Transport: transport, CheckRedirect: func(*http.Request, []*http.Request) error {
		return http.ErrUseLastResponse
	}}
}

// resolve 按 Flow 自己的拼法解析模型路由。
//
// 环境还是今天的拼法（平台**全部**密钥 + 组织 Secrets），再叠用户级的覆盖对；
// 引用按同一个优先级定：显式要的 ref → 用户自己填的 agent 格 → 组织 ModelRef → 实例主模型。
// 用户级的地址非空时，协议变量对必须显式给（BuildSlotEnv 总是给三个，协议留空按 openai）——
// Flow 的严格解析不认回退。
func (r *flowTenantModelResolver) resolve(ctx context.Context, tenantID, userID, ref string) (FlowResolvedModel, error) {
	if r == nil || r.store == nil || r.source == nil || tenantID == "" {
		return FlowResolvedModel{}, errors.New("Flow model resolver is not configured")
	}
	cfg, _, err := r.store.core.RuntimeConfigRecord(ctx, tenantID)
	if err != nil {
		return FlowResolvedModel{}, errors.New("read Flow tenant runtime config failed")
	}
	secrets, err := runengine.UnsealSecretMap(cfg.Secrets)
	if err != nil {
		return FlowResolvedModel{}, errors.New("unseal Flow tenant model config failed")
	}
	env := map[string]string{}
	for key, value := range r.platform {
		env[key] = value
	}
	for key, value := range secrets {
		env[key] = value
	}
	resolvedRef := runengine.EffectiveModelRef(ref, cfg.ModelRef, r.platform["TAKO_MODEL"])
	if strings.TrimSpace(ref) == "" || runengine.IsInheritRef(ref) {
		// 没人显式指定模型：用户自己填的 agent 格接管（引用与密钥一起换）。
		if slotRef, pairs, ok := r.userOverlay(ctx, tenantID, userID); ok {
			resolvedRef = slotRef
			for _, pair := range pairs {
				key, value, _ := strings.Cut(pair, "=")
				env[key] = value
			}
		}
	}
	resolved, err := r.source.ResolveFlowRoute(env, resolvedRef)
	if err != nil {
		return FlowResolvedModel{}, errors.New("resolve Flow tenant model route failed")
	}
	if resolved.Protocol != "openai" && resolved.Protocol != "anthropic" {
		return FlowResolvedModel{}, errors.New("Flow model route has an unsupported protocol")
	}
	if resolved.ModelID == "" || resolved.APIKey == "" {
		return FlowResolvedModel{}, errors.New("Flow model route is missing model or credentials")
	}
	base, err := url.Parse(resolved.BaseURL)
	if err != nil || base.Scheme != "http" && base.Scheme != "https" || base.Host == "" || base.User != nil || base.RawQuery != "" || base.Fragment != "" {
		return FlowResolvedModel{}, errors.New("Flow model route has an invalid upstream base URL")
	}
	resolved.BaseURL = base.String()
	return resolved, nil
}

// userOverlay 问用户自己填的 agent 格。没填（或没装模型配置真源）→ ok=false。
func (r *flowTenantModelResolver) userOverlay(ctx context.Context, tenantID, userID string) (string, []string, bool) {
	if r == nil || r.store == nil || tenantID == "" || userID == "" {
		return "", nil, false
	}
	slots := r.store.core.ModelConfig()
	if slots == nil {
		return "", nil, false
	}
	eff, err := slots.Effective(ctx, tenantID, userID, modelconfig.SlotAgent)
	if err != nil || eff.Level != modelconfig.LevelUser {
		return "", nil, false
	}
	pairs, ref, err := slots.SlotEnvFor(ctx, tenantID, userID, eff)
	if err != nil {
		return "", nil, false
	}
	return ref, pairs, true
}

// flowUserOf 查这场 flow 是谁发起的。Flow 的冻结快照里没有用户列，从 flow_runs 拿。
func (r *flowTenantModelResolver) flowUserOf(ctx context.Context, flowID, tenantID string) string {
	if r == nil || r.store == nil || flowID == "" {
		return ""
	}
	var row struct {
		UserID string `gorm:"column:user_id"`
	}
	if err := r.store.db.WithContext(ctx).
		Where("id = ? AND tenant_id = ?", flowID, tenantID).Take(&row).Error; err != nil {
		return ""
	}
	return row.UserID
}

func (r *flowTenantModelResolver) Resolve(ctx context.Context, call FlowDriverCall) (FlowModelRouteConfig, error) {
	if call.ID == "" || call.ExecutionID == "" || call.TenantID == "" || call.ModelRef == "" {
		return FlowModelRouteConfig{}, errors.New("incomplete frozen Flow model call")
	}
	var row FlowAgentCall
	if err := r.store.db.WithContext(ctx).Where("id=? AND execution_id=? AND tenant_id=?", call.ID, call.ExecutionID, call.TenantID).First(&row).Error; err != nil {
		return FlowModelRouteConfig{}, errors.New("load frozen Flow agent snapshot failed")
	}
	frozenRef, frozenProtocol, err := flowFrozenModelIdentity([]byte(row.AgentSnapshotJSON))
	if err != nil {
		return FlowModelRouteConfig{}, err
	}
	if frozenRef != call.ModelRef {
		return FlowModelRouteConfig{}, errors.New("Flow call modelRef does not match its frozen snapshot")
	}
	// 冻结的 ref 一般非空（冻结那一刻就定死了）；为空时才需要按发起人找用户级覆盖。
	userID := ""
	if strings.TrimSpace(call.ModelRef) == "" || runengine.IsInheritRef(call.ModelRef) {
		userID = r.flowUserOf(ctx, row.FlowID, call.TenantID)
	}
	resolved, err := r.resolve(ctx, call.TenantID, userID, call.ModelRef)
	if err != nil {
		return FlowModelRouteConfig{}, err
	}
	if resolved.Ref != call.ModelRef || resolved.Protocol != frozenProtocol {
		return FlowModelRouteConfig{}, errors.New("Flow model route changed protocol or model after freeze")
	}
	base, _ := url.Parse(resolved.BaseURL)
	client := r.client
	if client == nil {
		client = newFlowModelHTTPClient()
	}
	// SessionID / NetPolicy 从 flow_runs 读（Driver PG-only，一条 SELECT）。
	var runMeta struct {
		SourceSessionID string `gorm:"column:source_session_id"`
		NetPolicy       string `gorm:"column:net_policy"`
	}
	if err := r.store.db.WithContext(ctx).Table("flow_runs").
		Select("source_session_id, net_policy").
		Where("id=? AND tenant_id=?", call.FlowID, call.TenantID).
		Take(&runMeta).Error; err != nil {
		return FlowModelRouteConfig{}, errors.New("load Flow run network policy failed")
	}
	vendor := resolved.Ref
	if i := strings.Index(resolved.Ref, "/"); i >= 0 {
		vendor = resolved.Ref[:i]
	}
	// 通用出站（web_search／web_fetch）的 key 与 LLM 厂商解耦（doc/111 M5）：
	// 同一条解析链——租户网络工具配置 > 进程 DEEPSEEK_WEB_API_KEY > 旧层
	// （vendor == deepseek 时从租户 secrets 解出的槽位钥，DeepSeek 搜索/抓取与模型共用
	// DEEPSEEK_API_KEY 的既有语义）。Driver 出生 env 不带 *_API_KEY，所以必须写进路由供出站代理用。
	// 解析失败（库抖一下）不拖垮模型路由：记日志、落旧层——与没有这层配置时的行为一致。
	netKey := runengine.WebToolKey{}
	if wk, err := r.store.core.ResolveWebToolKey(ctx, call.TenantID); err != nil {
		log.Printf("flow net: 网络工具密钥解析失败（落旧行为层）：%v", err)
	} else {
		netKey = wk
	}
	if netKey.Key == "" && vendor == "deepseek" {
		netKey = runengine.WebToolKey{Key: resolved.APIKey, Source: "slot"}
	}
	return FlowModelRouteConfig{
		TenantID: call.TenantID, CallID: call.ID, ExecutionID: call.ExecutionID,
		SessionID: runMeta.SourceSessionID, FlowID: call.FlowID, AgentName: call.AgentName,
		Protocol: resolved.Protocol, Model: resolved.ModelID, Vendor: vendor,
		NetPolicy: runMeta.NetPolicy, OutputSchema: call.OutputSchema, NetGate: r.netGate,
		NetAPIKey: netKey.Key, NetBaseURL: netKey.BaseURL, UpstreamBase: base,
		Upstream: func(req *http.Request) (*http.Response, error) {
			req.Header.Del("Authorization")
			req.Header.Del("x-api-key")
			if resolved.Protocol == "anthropic" {
				req.Header.Set("x-api-key", resolved.APIKey)
				req.Header.Set("anthropic-version", "2023-06-01")
			} else {
				req.Header.Set("Authorization", "Bearer "+resolved.APIKey)
			}
			return client.Do(req)
		},
	}, nil
}

type flowFrozenAgentSnapshot struct {
	ModelRef string `json:"modelRef"`
	Protocol string `json:"protocol"`
}

func flowFrozenModelIdentity(raw []byte) (string, string, error) {
	if _, err := flowV2DecodeJSONValue(raw, 0); err != nil {
		return "", "", errors.New("invalid frozen Flow agent snapshot JSON")
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(raw, &fields); err != nil {
		return "", "", errors.New("invalid frozen Flow agent snapshot")
	}
	modelRaw, modelOK := fields["modelRef"]
	protocolRaw, protocolOK := fields["protocol"]
	if !modelOK || !protocolOK {
		return "", "", errors.New("frozen Flow agent snapshot is missing modelRef or protocol")
	}
	var snapshot flowFrozenAgentSnapshot
	if bytesEqualNull(modelRaw) || bytesEqualNull(protocolRaw) || json.Unmarshal(modelRaw, &snapshot.ModelRef) != nil || json.Unmarshal(protocolRaw, &snapshot.Protocol) != nil {
		return "", "", errors.New("invalid frozen Flow agent model identity")
	}
	if snapshot.ModelRef == "" || snapshot.Protocol != "openai" && snapshot.Protocol != "anthropic" {
		return "", "", errors.New("invalid frozen Flow agent model identity")
	}
	return snapshot.ModelRef, snapshot.Protocol, nil
}

func bytesEqualNull(raw []byte) bool { return strings.TrimSpace(string(raw)) == "null" }

func freezeFlowAgentWithProtocol(ctx context.Context, tx *gorm.DB, tenantID, userID, agentName string, models *flowTenantModelResolver) (string, string, error) {
	snapshot, modelRef, err := freezeFlowDriverAgent(ctx, tx, tenantID, userID, agentName)
	if err != nil {
		return "", "", err
	}
	resolved, err := models.resolve(ctx, tenantID, userID, modelRef)
	if err != nil {
		return "", "", err
	}
	if _, err := flowV2DecodeJSONValue([]byte(snapshot), 0); err != nil {
		return "", "", errors.New("invalid Flow agent snapshot returned by freeze")
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal([]byte(snapshot), &fields); err != nil {
		return "", "", errors.New("invalid Flow agent snapshot returned by freeze")
	}
	// 冻结有效 modelRef 与协议；租户密钥和 base URL 仍只在 Driver 解析，不入快照。
	fields["modelRef"], _ = json.Marshal(resolved.Ref)
	fields["protocol"], _ = json.Marshal(resolved.Protocol)
	encoded, err := json.Marshal(fields)
	if err != nil {
		return "", "", errors.New("encode frozen Flow agent model identity failed")
	}
	return string(encoded), resolved.Ref, nil
}

// Driver 先创建代理，fork 后的 private handshake 才产生真实 PGID/ticket。适配层
// 用一个同 issuer 的占位票启动代理，再从 Driver 的受信 Ticket 回调取得实际票并
// 在子进程 exec 前绑定。占位票不能通过代理认证。
type flowCallProxyCoordinator struct {
	base  FlowProcessStarter
	mu    sync.Mutex
	calls map[string]*flowCallProxyBinding
}

type flowCallProxyBinding struct {
	issuer *FlowTicketIssuer
	proxy  *FlowHTTPModelProxy
	mu     sync.Mutex
	bound  bool
}

func (c *flowCallProxyCoordinator) PrepareExecution(ctx context.Context, execution FlowDriverExecution) error {
	return c.base.PrepareExecution(ctx, execution)
}

func (c *flowCallProxyCoordinator) Start(ctx context.Context, spec FlowProcessSpec) (FlowProcess, error) {
	c.mu.Lock()
	binding := c.calls[spec.CallID]
	c.mu.Unlock()
	if binding == nil || spec.ExecutionID == "" || spec.Ticket == nil {
		return nil, errors.New("Flow call proxy was not prepared for this process")
	}
	originalTicket := spec.Ticket
	spec.Ticket = func(pgid int) (string, error) {
		binding.mu.Lock()
		defer binding.mu.Unlock()
		if binding.bound {
			return "", errors.New("Flow call ticket was already bound")
		}
		ticket, err := originalTicket(pgid)
		if err != nil {
			return "", err
		}
		identity, err := flowTicketPayloadIdentity(ticket)
		if err != nil || identity.CallID != spec.CallID || identity.ExecutionID != spec.ExecutionID || identity.TenantID == "" || identity.PGID != pgid {
			return "", errors.New("Flow call ticket identity does not match the process")
		}
		if err := binding.proxy.bindTicket(ticket); err != nil {
			return "", err
		}
		binding.bound = true
		return ticket, nil
	}
	return c.base.Start(ctx, spec)
}

func (c *flowCallProxyCoordinator) factory(route FlowModelRouteConfig) (FlowCallProxy, error) {
	if route.CallID == "" || route.ExecutionID == "" || route.TenantID == "" {
		return nil, errors.New("incomplete Flow proxy route")
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if _, exists := c.calls[route.CallID]; exists {
		return nil, errors.New("duplicate Flow call proxy")
	}
	issuer, err := NewFlowTicketIssuer()
	if err != nil {
		return nil, err
	}
	placeholder, err := issuer.Issue(FlowTicketIdentity{
		TenantID: route.TenantID, CallID: route.CallID, ExecutionID: route.ExecutionID, PGID: 1, Nonce: "proxy-pending",
	})
	if err != nil {
		return nil, err
	}
	proxy, err := NewFlowHTTPModelProxy(route.CallRoot+string(os.PathSeparator)+"model.sock", route, placeholder)
	if err != nil {
		return nil, err
	}
	binding := &flowCallProxyBinding{issuer: issuer, proxy: proxy}
	c.calls[route.CallID] = binding
	return &flowBoundCallProxy{FlowCallProxy: proxy, remove: func() { c.remove(route.CallID) }}, nil
}

func (c *flowCallProxyCoordinator) remove(callID string) {
	c.mu.Lock()
	delete(c.calls, callID)
	c.mu.Unlock()
}

type flowBoundCallProxy struct {
	FlowCallProxy
	removeOnce sync.Once
	remove     func()
}

func (p *flowBoundCallProxy) Revoke() error {
	err := p.FlowCallProxy.Revoke()
	p.removeOnce.Do(p.remove)
	return err
}

func (p *flowBoundCallProxy) Close() error {
	err := p.FlowCallProxy.Close()
	p.removeOnce.Do(p.remove)
	return err
}

func (p *FlowHTTPModelProxy) bindTicket(ticket string) error {
	p.route.mu.Lock()
	defer p.route.mu.Unlock()
	if p.route.closed || p.route.revoked || p.route.ticket == ticket {
		return errors.New("Flow model proxy is not accepting a ticket")
	}
	p.route.ticket = ticket
	return nil
}

func flowTicketPayloadIdentity(ticket string) (FlowTicketIdentity, error) {
	var identity FlowTicketIdentity
	parts := strings.Split(ticket, ".")
	if len(parts) != 3 || parts[0] != "v1" {
		return identity, errors.New("invalid Flow ticket")
	}
	payload, err := base64.RawURLEncoding.Strict().DecodeString(parts[1])
	if err != nil {
		return identity, errors.New("invalid Flow ticket payload")
	}
	if err := flowV2DecodeStrictObject(payload, &identity); err != nil {
		return identity, err
	}
	if identity.TenantID == "" || identity.CallID == "" || identity.ExecutionID == "" || identity.PGID <= 0 || identity.Nonce == "" {
		return identity, errors.New("incomplete Flow ticket identity")
	}
	return identity, nil
}
