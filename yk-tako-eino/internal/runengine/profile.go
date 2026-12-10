package runengine

import (
	"context"
	"errors"
	"log"
	"net/http"
	"sort"
	"strings"
	"sync"

	"github.com/cloudwego/eino/components/model"
	"github.com/cloudwego/eino/components/tool"
	"github.com/gin-gonic/gin"
)

// RunProfile 是一场 run 在抢闸前定下来的装配结果。newRunAgent 只消费它，不再回退到进程里的模型和密钥。
type RunProfile struct {
	mu          sync.Mutex
	TenantID    string
	UserID      string
	AgentID     string
	ModelRef    string
	Model       model.BaseChatModel
	Translator  Translator
	Instruction string
	Tools       []tool.BaseTool
	// SkillPolicy 是这只 manager 的技能作用域（E1）：目录按它过滤，worker.Run 塞进 ctx
	// 供三个技能工具在解析时判。零值 = inherit（不写就是全量）。
	SkillPolicy SkillPolicy
	ConfigVer   string
	KeyFP       string
	// Provider 是目录里的厂商 id。图片 token 目前只有 deepseek 有计算器。
	Provider string
	// Vision 是这场 root 模型在目录里的收图标记。mediaRestoreHandler 每次调用读它。
	Vision bool
	// NetworkMode 是这场 run 用户选的联网策略（95-flow-net-hitl §4.1）：full / autonomous /
	// ask_each。只被 start_flow 消费（写进 flow_runs.net_policy）；普通 run 不感知。
	NetworkMode string
	Resolver    ModelResolver
	conns       []*mcpServerConn
}

func (p *RunProfile) Close() {
	if p == nil {
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	for _, c := range p.conns {
		if c != nil && c.session != nil {
			_ = c.session.Close()
		}
	}
	p.conns = nil
}

type runProfileKey struct{}

func withRunProfile(ctx context.Context, p *RunProfile) context.Context {
	return context.WithValue(ctx, runProfileKey{}, p)
}

func ProfileFrom(ctx context.Context) *RunProfile {
	p, _ := ctx.Value(runProfileKey{}).(*RunProfile)
	return p
}

type assembleError struct {
	Status  int
	Code    int
	Message string
	Err     error
}

func (e *assembleError) Error() string {
	if e == nil {
		return ""
	}
	if e.Err != nil {
		return e.Err.Error()
	}
	return e.Message
}

func FailAssemble(status, code int, message string, err error) *assembleError {
	return &assembleError{Status: status, Code: code, Message: message, Err: err}
}

// tenantResolver 让子代理的显式 model ref 走同一份租户环境，不走进程注册表。
type TenantResolver struct {
	Models   *TenantModels
	TenantID string
	UserID   string
	Raw      string
	Secrets  map[string]string
}

func (r TenantResolver) Get(ctx context.Context, ref string) (ModelInstance, error) {
	// 这里的 ref 是子代理（或任务计划）**显式要的**模型——照旧优先，不叠用户级覆盖。
	built, _, err := r.Models.ResolveAgent(ctx, r.TenantID, r.UserID, ref, "", r.Raw, r.Secrets)
	if err != nil {
		return ModelInstance{}, err
	}
	return ModelInstance{Chat: built.Chat, Ref: built.Ref, Protocol: built.Protocol}, nil
}

// assembleRun 在 AcquireRun 之前把模型、工具和 MCP 定下来。
// 失败时调用方还没建 run。连上的 MCP 由返回的 profile 持有，抢闸失败时调用方关掉。
func (s *Server) assembleRun(ctx context.Context, p principal, agentID string, sourceSessionID SessionID) (*RunProfile, *assembleError) {
	if s.worker == nil || s.worker.models == nil {
		return nil, FailAssemble(http.StatusConflict, codeModelUnavailable, "这个工作区的模型还不可用", errors.New("tenant models not configured"))
	}
	var agent EffectiveAgent
	if agentID != "" {
		row, err := s.store.ResolveRunAgent(ctx, p.TenantID, p.UserID, agentID)
		if err != nil {
			if errors.Is(err, ErrAgentNotFound) {
				return nil, FailAssemble(http.StatusNotFound, codeAgentMissing, "找不到这个助手", err)
			}
			return nil, FailAssemble(http.StatusInternalServerError, codeInternal, "服务暂时不可用，请再试一次", err)
		}
		if row.Kind == "subagent" {
			return nil, FailAssemble(http.StatusNotFound, codeAgentMissing, "找不到这个助手", ErrAgentNotFound)
		}
		agent = row
	}
	cfg, raw, err := s.store.RuntimeConfigRecord(ctx, p.TenantID)
	if err != nil {
		return nil, FailAssemble(http.StatusInternalServerError, codeInternal, "服务暂时不可用，请再试一次", err)
	}
	secrets, err := UnsealSecretMap(cfg.Secrets)
	if err != nil {
		log.Printf("assemble unseal tenant=%s: %v", p.TenantID, err)
		return nil, FailAssemble(http.StatusInternalServerError, codeInternal, "服务暂时不可用，请再试一次", err)
	}
	built, cacheKey, err := s.worker.models.ResolveAgent(ctx, p.TenantID, p.UserID, agent.ModelRef, cfg.ModelRef, raw, secrets)
	if err != nil {
		log.Printf("assemble model tenant=%s ref=%s: %v", p.TenantID, EffectiveModelRef(agent.ModelRef, cfg.ModelRef, s.worker.models.RootRef()), err)
		return nil, FailAssemble(http.StatusConflict, codeModelUnavailable, "这个工作区的模型还不可用", err)
	}
	log.Printf("assemble model tenant=%s ref=%s provider=%s keyfp=%s cache=%s", p.TenantID, built.Ref, built.Provider, built.KeyFP, cacheKey)

	pool := append([]tool.BaseTool{}, s.worker.tools...)
	conns, mcpTools, aerr := s.connectRunMCP(ctx, p, cfg, secrets)
	if aerr != nil {
		closeMCP(conns)
		return nil, aerr
	}
	pool = append(pool, mcpTools...)

	filtered, aerr := filterByPolicy(ctx, pool, parseToolPolicy(agent.ToolPolicy), "根助手")
	if aerr != nil {
		closeMCP(conns)
		return nil, aerr
	}
	if aerr := s.checkSubagentBounds(ctx, p, filtered, pool, secrets, raw); aerr != nil {
		closeMCP(conns)
		return nil, aerr
	}
	// Flow 工具与短目录按「本会话有没有 Flow」挂（doc/92 第 2 节第 2/7 条）：
	// 有任意未删 Flow 就挂 read_flow（成功态追问也能读现场）；start_flow 仍只服务
	// waiting_user 接手（成功态再开 recoveryOf 语义不成立）。
	// 拆包第 1 拆：挂载逻辑经注入钩子走（未装配 flow = 本会话无 Flow）。
	var mounts FlowMounts
	if s.flowAssembleMounts != nil {
		var aerr *assembleError
		mounts, aerr = s.flowAssembleMounts(ctx, p, sourceSessionID)
		if aerr != nil {
			closeMCP(conns)
			return nil, aerr
		}
	}
	if mounts.StartFlow {
		st, err := s.flowNewStartFlowTool()
		if err != nil {
			closeMCP(conns)
			return nil, FailAssemble(http.StatusInternalServerError, codeInternal, "服务暂时不可用，请再试一次", err)
		}
		filtered = append(filtered, st)
	}
	if mounts.ReadFlow {
		rt, err := s.flowNewReadFlowTool()
		if err != nil {
			closeMCP(conns)
			return nil, FailAssemble(http.StatusInternalServerError, codeInternal, "服务暂时不可用，请再试一次", err)
		}
		filtered = append(filtered, rt)
	}

	instruction := s.worker.system
	if agent.ID != "" {
		instruction = agent.Spec
	}
	// 技能目录拼在 manager 的 Instruction 之后（doc/52 §2.2）：只 manager 有——
	// 子代理的 Instruction 来自规格文件，装配在 agents.go，不经这里。
	// 读库失败只记日志、不拦 run：目录是「看得见有哪些技能」，少它不该让整场跑不起来
	// （与记忆召回同一条线：横切支撑不是主流程硬依赖）。
	skillPolicy := parseSkillPolicy(agent.SkillPolicy)
	if catalog := s.skillCatalogBlock(ctx, p.TenantID, skillPolicy); catalog != "" {
		instruction = instruction + "\n\n" + catalog
	}
	instruction += mounts.Instruction
	prof := &RunProfile{
		TenantID:    p.TenantID,
		UserID:      p.UserID,
		AgentID:     agent.ID,
		ModelRef:    built.Ref,
		Model:       built.Chat,
		Translator:  TranslatorFor(built.Protocol),
		Instruction: instruction,
		Tools:       filtered,
		SkillPolicy: skillPolicy,
		ConfigVer:   ConfigVersion(raw),
		KeyFP:       built.KeyFP,
		Provider:    built.Provider,
		Vision:      built.Vision,
		Resolver: TenantResolver{
			Models: s.worker.models, TenantID: p.TenantID, UserID: p.UserID, Raw: raw, Secrets: secrets,
		},
		conns: conns,
	}
	return prof, nil
}

func closeMCP(conns []*mcpServerConn) {
	for _, c := range conns {
		if c != nil && c.session != nil {
			_ = c.session.Close()
		}
	}
}

// flowMounts 是装配期对本会话 Flow 的挂载决定：挂哪些工具、追加哪段 Instruction。
// 真装配与 /api/dev/flow-mount 探针共用这一份，探针看到的挂载面就是下一场 run 会拿到的。
type FlowMounts struct {
	ReadFlow    bool
	StartFlow   bool
	Instruction string
}

// devFlowMount 是 Flow 装配探针（活体验收用；只在 -dev 或 TAKO_FLOW_ACCEPTANCE 实例注册）。
// 它走真实的 assembleRun——不是另写一份判断——所以返回的 readFlow/startFlow 就是本会话
// 下一场 run 的工具面。禁止只靠模型聊天判「工具挂上了」。
func (s *Server) devFlowMount(c *gin.Context) {
	p, ok := s.requirePrincipal(c)
	if !ok {
		return
	}
	sessionID := strings.TrimSpace(c.Query("sessionId"))
	if sessionID == "" {
		WriteEnvelope(c, http.StatusBadRequest, codeBadInput, "sessionId 必填", nil)
		return
	}
	prof, aerr := s.assembleRun(c.Request.Context(), p, "", SessionID(sessionID))
	if aerr != nil {
		WriteEnvelope(c, aerr.Status, aerr.Code, aerr.Message, nil)
		return
	}
	defer prof.Close()
	names := make([]string, 0, len(prof.Tools))
	hasRead, hasStart := false, false
	for _, t := range prof.Tools {
		info, err := t.Info(c.Request.Context())
		if err != nil || info == nil {
			continue
		}
		names = append(names, info.Name)
		switch info.Name {
		case ReadFlowToolName:
			hasRead = true
		case StartFlowToolName:
			hasStart = true
		}
	}
	WriteEnvelope(c, http.StatusOK, codeOK, "", struct {
		ReadFlow    bool     `json:"readFlow"`
		StartFlow   bool     `json:"startFlow"`
		Tools       []string `json:"tools"`
		HasCatalog  bool     `json:"hasCatalog"`
		HasGuidance bool     `json:"hasGuidance"`
	}{
		ReadFlow:    hasRead,
		StartFlow:   hasStart,
		Tools:       names,
		HasCatalog:  strings.Contains(prof.Instruction, "本会话有 Flow。目录"),
		HasGuidance: strings.Contains(prof.Instruction, "不要只凭 content 里的中间笔记"),
	})
}

// connectRunMCP 把系统 mcp.json 和租户 mcpServers 合成一份。同名时租户盖住系统，盖住的那条算自定义。
// 自定义连不上就整场失败；系统连不上就少它的工具，run 还能继续。
func (s *Server) connectRunMCP(ctx context.Context, p principal, cfg runtimeConfig, secrets map[string]string) ([]*mcpServerConn, []tool.BaseTool, *assembleError) {
	sys, err := loadMcpConfig(s.mcpConfPath)
	if err != nil {
		log.Printf("mcp: 系统配置拒载，本场没有系统 MCP: %v", err)
		sys = McpConfig{}
	}
	tenantServers, err := materializeServers(cfg.McpServers, secrets)
	if err != nil {
		return nil, nil, FailAssemble(http.StatusBadRequest, codeMcpIllegal, err.Error(), err)
	}
	connect := s.mcpConnect
	if connect == nil {
		connect = connectMcpServer
	}
	var conns []*mcpServerConn
	var tools []tool.BaseTool
	tenantRoot := TenantStorageRoot(s.mediaRoot, p.TenantID)
	for _, srv := range mergeServers(sys.McpServers, tenantServers) {
		conn, cerr := connect(ctx, srv.name, srv.conf, mcpFenceRoot(srv, tenantRoot))
		if cerr != nil {
			if srv.custom {
				log.Printf("mcp: custom %s 启动失败: %v", srv.name, cerr)
				return conns, nil, FailAssemble(http.StatusServiceUnavailable, codeMcpDown, "自定义 MCP 连不上", cerr)
			}
			log.Printf("mcp: system %s 启动失败，本场降级: %v", srv.name, cerr)
			continue
		}
		conns = append(conns, conn)
		for _, t := range conn.tools {
			tools = append(tools, WrapToolErrors(t))
		}
		log.Printf("mcp: connected %s custom=%v tools=%d", srv.name, srv.custom, len(conn.toolNames))
	}
	return conns, tools, nil
}

type mergedServer struct {
	name   string
	conf   McpServerConfig
	custom bool
}

func mergeServers(system, tenant map[string]McpServerConfig) []mergedServer {
	names := map[string]struct{}{}
	for n := range system {
		names[n] = struct{}{}
	}
	for n := range tenant {
		names[n] = struct{}{}
	}
	order := make([]string, 0, len(names))
	for n := range names {
		order = append(order, n)
	}
	sort.Strings(order)
	out := make([]mergedServer, 0, len(order))
	for _, n := range order {
		if sc, ok := tenant[n]; ok {
			out = append(out, mergedServer{name: n, conf: sc, custom: true})
			continue
		}
		out = append(out, mergedServer{name: n, conf: system[n], custom: false})
	}
	return out
}

func materializeServers(servers map[string]McpServerConfig, secrets map[string]string) (map[string]McpServerConfig, error) {
	out := make(map[string]McpServerConfig, len(servers))
	for name, sc := range servers {
		env, err := materializeMcpEnv(sc.Env, secrets)
		if err != nil {
			return nil, err
		}
		sc.Env = env
		if sc.Args == nil {
			sc.Args = []string{}
		}
		out[name] = sc
	}
	return out, nil
}

func materializeMcpEnv(env, secrets map[string]string) (map[string]string, error) {
	if len(env) == 0 {
		return map[string]string{}, nil
	}
	out := make(map[string]string, len(env))
	for k, v := range env {
		switch {
		case strings.HasPrefix(v, "secret://"):
			key := strings.TrimPrefix(v, "secret://")
			plain := secrets[key]
			if strings.TrimSpace(key) == "" || plain == "" {
				return nil, errors.New("有一项 MCP 密钥还没配")
			}
			out[k] = plain
		case isSealedValue(v):
			return nil, errors.New("MCP 环境不能直接放密文")
		default:
			out[k] = v
		}
	}
	return out, nil
}

func filterByPolicy(ctx context.Context, tools []tool.BaseTool, policy ToolPolicy, who string) ([]tool.BaseTool, *assembleError) {
	mode := policy.Mode
	if mode == "" {
		mode = "inherit"
	}
	names := policy.Names
	switch mode {
	case "inherit":
		if len(names) > 0 {
			return nil, FailAssemble(http.StatusBadRequest, codeUnknownTool, "工具策略里有不认识的工具", errors.New(who+" inherit with names"))
		}
		return append([]tool.BaseTool{}, tools...), nil
	case "none":
		if len(names) > 0 {
			return nil, FailAssemble(http.StatusBadRequest, codeUnknownTool, "工具策略里有不认识的工具", errors.New(who+" none with names"))
		}
		return []tool.BaseTool{}, nil
	case "allow", "exclude":
	default:
		return nil, FailAssemble(http.StatusBadRequest, codeBadInput, "工具策略不合法", errors.New(who+" bad mode"))
	}
	byName, known := PoolIndex(ctx, tools)
	for _, name := range names {
		if _, ok := byName[name]; !ok {
			log.Printf("assemble tool %s: %s 不在有效池（%s）", who, name, strings.Join(known, ","))
			return nil, FailAssemble(http.StatusBadRequest, codeUnknownTool, "工具策略里有不认识的工具", errors.New(name))
		}
	}
	if mode == "allow" {
		want := map[string]bool{}
		for _, name := range names {
			want[name] = true
		}
		out := make([]tool.BaseTool, 0, len(names))
		seen := map[string]bool{}
		for _, t := range tools {
			info, err := t.Info(ctx)
			if err != nil || info == nil || !want[info.Name] || seen[info.Name] {
				continue
			}
			seen[info.Name] = true
			out = append(out, t)
		}
		return out, nil
	}
	skip := map[string]bool{}
	for _, name := range names {
		skip[name] = true
	}
	out := make([]tool.BaseTool, 0, len(tools))
	for _, t := range tools {
		info, err := t.Info(ctx)
		if err != nil || info == nil || skip[info.Name] {
			continue
		}
		out = append(out, t)
	}
	return out, nil
}

// checkSubagentBounds 用根助手过滤后的池当上界。
// 名字不在过滤前的有效池里：400，不建 run。这是写错了的工具名。
// 租户自己写的 allow 点了根池里没有的工具：400。默认子代理不挡这场 run，装载时按根池拒掉那一条。
func (s *Server) checkSubagentBounds(ctx context.Context, p principal, rootTools, fullTools []tool.BaseTool, secrets map[string]string, raw string) *assembleError {
	rows, err := s.store.ListEffectiveAgents(ctx, p.TenantID, p.UserID, "subagent")
	if err != nil {
		return FailAssemble(http.StatusInternalServerError, codeInternal, "服务暂时不可用，请再试一次", err)
	}
	_, fullNames := PoolIndex(ctx, fullTools)
	full := map[string]bool{}
	for _, name := range fullNames {
		full[name] = true
	}
	_, rootNames := PoolIndex(ctx, rootTools)
	root := map[string]bool{}
	for _, name := range rootNames {
		root[name] = true
	}
	for _, row := range rows {
		if ref := strings.TrimSpace(row.ModelRef); ref != "" && !IsInheritRef(ref) {
			if _, _, err := s.worker.models.ResolveAgent(ctx, p.TenantID, p.UserID, ref, "", raw, secrets); err != nil {
				log.Printf("assemble subagent %s model %s: %v", row.Name, ref, err)
				return FailAssemble(http.StatusConflict, codeModelUnavailable, "这个工作区的模型还不可用", err)
			}
		}
		policy := parseToolPolicy(row.ToolPolicy)
		switch policy.Mode {
		case "allow":
			for _, name := range policy.Names {
				// tool_search 是保留名：装配期池里没有它（由子代理自己的 toolSearchHandler
				// 在 BeforeAgent 末尾装入），不能按普通工具名拒绝。
				if name == toolSearchToolName {
					continue
				}
				if !full[name] {
					log.Printf("assemble subagent %s allow unknown %s", row.Name, name)
					return FailAssemble(http.StatusBadRequest, codeUnknownTool, "工具策略里有不认识的工具", errors.New(name))
				}
				if !root[name] && row.Source != "default" {
					log.Printf("assemble subagent %s allow exceeds root %s", row.Name, name)
					return FailAssemble(http.StatusBadRequest, codeUnknownTool, "子代理不能使用根助手没有的工具", errors.New(name))
				}
			}
		case "exclude":
			for _, name := range policy.Names {
				if name == toolSearchToolName {
					continue // 同上：保留名不在装配期池里；本档也不自动给 tool_search
				}
				if !full[name] {
					log.Printf("assemble subagent %s exclude unknown %s", row.Name, name)
					return FailAssemble(http.StatusBadRequest, codeUnknownTool, "工具策略里有不认识的工具", errors.New(name))
				}
			}
		}
	}
	return nil
}
