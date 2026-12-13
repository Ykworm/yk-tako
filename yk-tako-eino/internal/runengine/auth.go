package runengine

import (
	"crypto/rand"
	"errors"
	"log"
	"net/http"
	"os"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/golang-jwt/jwt/v5"
	"github.com/oklog/ulid/v2"
	"golang.org/x/crypto/bcrypt"
	"gorm.io/gorm"

	"yk-tako-eino/internal/httpapi"
)

// Auth 是身份面（doc/28 A0）。成功和失败都走 AGENTS.md 的 {code,message,data} 信封。
// 登录态双轨（施工包 auth-cookie-session §3）：web 前端走 HttpOnly Cookie + web_sessions
// 行（滑动过期）；curl / 未来原生 App 走 Bearer JWT + refresh 轮换，两者按「请求是否带
// Authorization 头」区分，Bearer 路径字节与行为原样保留。
type Auth struct {
	store      AuthStore
	dev        bool
	issuer     *tokenIssuer
	refreshTTL time.Duration
	sessionTTL time.Duration
}

type tokenIssuer struct {
	secret []byte
	ttl    time.Duration
}

type principal struct {
	UserID      string
	Email       string
	TenantID    string
	Role        string
	SystemAdmin bool
}

type userBody struct {
	ID    string `json:"id"`
	Email string `json:"email"`
}

type tenantBody struct {
	ID   string `json:"id"`
	Kind string `json:"kind"`
	Name string `json:"name"`
}

type memberBody struct {
	TenantID string `json:"tenantId"`
	Role     string `json:"role"`
}

type membershipItem struct {
	TenantID   string `json:"tenantId"`
	TenantName string `json:"tenantName"`
	Role       string `json:"role"`
}

type signupData struct {
	User         userBody   `json:"user"`
	Tenant       tenantBody `json:"tenant"`
	Membership   memberBody `json:"membership"`
	AccessToken  string     `json:"accessToken"`
	TokenType    string     `json:"tokenType"`
	ExpiresIn    int        `json:"expiresIn"`
	RefreshToken string     `json:"refreshToken"`
}

type pairData struct {
	AccessToken  string `json:"accessToken"`
	TokenType    string `json:"tokenType"`
	ExpiresIn    int    `json:"expiresIn"`
	RefreshToken string `json:"refreshToken"`
}

type sessionData struct {
	AccessToken  string           `json:"accessToken"`
	TokenType    string           `json:"tokenType"`
	ExpiresIn    int              `json:"expiresIn"`
	RefreshToken string           `json:"refreshToken"`
	User         userBody         `json:"user"`
	ActiveTenant tenantBody       `json:"activeTenant"`
	Memberships  []membershipItem `json:"memberships"`
}

type meData struct {
	UserID      string           `json:"userId"`
	Email       string           `json:"email"`
	TenantID    string           `json:"tenantId"`
	Role        string           `json:"role"`
	SystemAdmin bool             `json:"systemAdmin"`
	Memberships []membershipItem `json:"memberships"`
}

type devTenantData struct {
	Tenant     tenantBody `json:"tenant"`
	Membership memberBody `json:"membership"`
}

const (
	codeOK = 0
	// 码段口径（doc/40 §4）：前两位是模块——11 身份与参数，12 会话与运行，13 配额，
	// 14 项目与工作区，15 人审与问答，16 技能与工具，18 记忆模式。1110xx 参数，1111xx 登录与 token，1112xx 权限，1114xx 冲突，
	// 1119xx 这一模块的内部失败；1120xx 资源缺失，1121xx 会话与运行的冲突；
	// 1130xx 配额与准入；1140xx 项目，1141xx 项目里的文件；1150xx 人审与问答。
	codeBadJSON      = 111001
	codeBadInput     = 111002
	codeNameRequired = 111003
	// 111004：入口图片不合法（mime 白名单外／base64 解不开／超 5MB／超 4 张）。
	// 原因文字进 data.reason，不进 message（doc/40 §3 规则 3）。
	codeBadMedia = 111004
	// 111005：mcp.json 读不出来。旧的 400 直接把 Go 原始错误串当 body 吐出来，
	// 那是机器细节；现在固定 message，细节进 data.reason。
	codeBadMcpConf       = 111005
	codeBadCredentials   = 111101
	codeMissingToken     = 111102
	codeInvalidToken     = 111103
	codeTokenExpired     = 111104
	codeBadRefresh       = 111105
	// 111106：不安全方法（POST/PATCH/PUT/DELETE）带了 Origin 头但与 Host 不同源——
	// SameSite=Lax 拦不住「同站不同端口」的跨站 POST（localhost:9999 对 127.0.0.1 引擎
	// 是同站），Origin 校验补这个洞（施工包 auth-cookie-session §3 CSRF 行）。
	// 现代浏览器对 POST 恒发 Origin；无 Origin 的非浏览器客户端（curl）放行。
	codeOriginUntrusted = 111106
	codeNotMember        = 111201
	codeForbidden        = 111203
	codeNotOwner         = 111204
	codeEmailTaken       = 111401
	codeNoTenant         = 111402
	codeLastOwner        = 111403
	codeLastAdmin        = 111404
	codeInviteInvalid    = 111405
	codeInviteMember     = 111406
	codeInviteOwner      = 111407
	codeModelUnavailable = 111408
	codeUnknownTool      = 111409
	codeMcpIllegal       = 111410
	codeMcpDown          = 111411
	codeAgentTaken       = 111412
	codeSessionMissing   = 112001
	// 112002：run 不可见。doc/28 §5.4 早已定码，这里补上代码里的常量。
	codeRunMissing   = 112002
	codeAgentMissing = 112003
	// 112101：这场会话已有活 run，发消息撞闸。
	// ⚠️ 与 codeSessionBusy（114007）不是一回事：114007 是「删除会话时这场会话有活 run」
	// （doc/37 D3），语义不同，码不能撞。
	codeSessionRunning = 112101
	// 112102：这场 run 已定稿，没有可续的。前端据此不显示续跑按钮。
	codeNotResumable = 112102
	// 112103：租约仍有效，原执行者可能只是慢了一拍——不是失败，转去重建帧面。
	codeRunAlive = 112103
	// 112104：续跑次数用尽，提示重发。
	codeResumeExhausted = 112104
	codeQuota           = 113001
	// 113003：单条消息超准入线。limit 与 tokens 进 data，message 只放人话。
	codeMessageTooLarge  = 113003
	codeWorkspaceMissing = 114001
	// 114002 退役。删除项目不再因为「还有会话」拒绝。码位留着，没有任何路径返回它。
	codeWorkspaceNotEmpty     = 114002
	codeWorkspaceNameRequired = 114003
	// codeWorkspaceBusy（114004「项目正在另一场会话里运行」）已退役：2026-10-22 项目闸
	// 随跨成员共享项目一起取消（doc/42）。同名项目并发不再被拒——改由文件级防护兜。
	codeWorkspaceDefault  = 114005
	codeWorkspaceBusyLive = 114006
	codeSessionBusy       = 114007
	// 114101：media 的文件真的不存在（旧的一个 not_found 字符串拆出来的四种语义之一）。
	codeMediaMissing = 114101
	// 114102：media 的 path 不是 workspaces/<wid>/… 格式，或越出工作区。
	codeMediaPathBad = 114102
	// 115002：问题行不存在（doc/47 §5.3）。
	codeQuestionMissing = 115002
	// 115101：问题行已答过/已失效——CAS 影响 0 行（一答终答）。
	codeQuestionAnswered = 115101
	// 115102：Task 问题的 expires_at 已过，不能再回答（doc/72 §7.2）。
	codeQuestionExpired = 115102
	// 116001：技能不存在（doc/52 §6.2）。
	codeSkillMissing = 116001
	// 116101：技能名/markdown 结构不合法。
	codeSkillNameBad = 116101
	// 116102：缺 description。
	codeSkillNoDescription = 116102
	// 116103：description 超过 1024 字符。
	codeSkillDescriptionTooLong = 116103
	// 116104：frontmatter 解析失败。
	codeSkillFrontmatterBad = 116104
	// 116105：安装包不合法（zip 穿越/软链/超限/坏 frontmatter）。
	codeSkillPackageBad = 116105
	// 116106：同名冲突（本租户视界内已有同名）或目标是系统技能（只读）。
	codeSkillConflict = 116106
	// 116107：技能已被本租户禁用（read_skill／use_skill 调用时）。
	codeSkillDisabled = 116107
	// 116108：来源里有多个技能，必须选（skills 或 all）。
	codeSkillAmbiguous = 116108
	// 116109：来源／命令不支持（未知子命令、shell 元字符、SSH、私网地址、服务端本地路径）。
	codeSkillSourceBad = 116109
	// 116110：拉取来源失败（网络、上游 4xx/5xx、超时）。
	codeSkillFetchFailed = 116110
	// 116111：包里没找到技能（没有含 SKILL.md 的目录）。
	codeSkillPackageEmpty = 116111
	// 116113：安装包超限（下载字节、解压总量、文件数、层级）。
	codeSkillPackageTooLarge = 116113
	// 116114：read_skill_file 读不到这个路径（入口文件请用 read_skill；含越界、平铺形态没有资源目录）。
	codeSkillPathBad = 116114
	// 116115：资源文件超过单次读取上限（16,384 token 或 64KB，不截断）。
	codeSkillFileTooLarge = 116115
	// 116116：正文超过上下文预算（16,384 token 或 64KB，不截断）。
	codeSkillBodyTooLarge = 116116
	// 116117：工具上传参数不合法（名字不合规则、预留名 bash/sh/env、空文件）。
	codeToolBadInput = 116117
	// 116118：工具文件超限（单文件 >128MB）。
	codeToolTooLarge = 116118
	// 116119：找不到这个工具。
	codeToolMissing = 116119
	// 111006：POST /api/runs 的 networkMode 不在 full/autonomous/ask_each 三档里
	// （95-flow-net-hitl §4.1，2026-11-27）。抢闸前拒收，零痕迹。
	codeBadNetworkMode = 111006
	// 12 段的 Flow 联网审批面（95-flow-net-hitl §4.4，2026-11-27）：
	// 120301 审批不存在或看不见（含跨租户同形 404）；120302 decision 字段不合法；
	// 120303 审批已决定（CAS 影响 0 行——迟到的决定回它，前端提示已处理过）。
	codeNetApprovalMissing = 120301
	codeNetDecisionBad     = 120302
	codeNetApprovalDecided = 120303
	// 118001：当前记忆模式不提供这个观测口（doc/65 §6.5：markdown 模式调 items/jobs/recall）。
	codeMemoryMode = 118001
	// 17 = 持久 Task 与编排（doc/40 §4.2c）。1170xx 资源缺失，1171xx 计划与状态冲突。
	codeTaskMissing       = 117001 // 404 找不到这件任务（不存在或不可见）
	codeOrchMissing       = 117002 // 404 找不到这个编排组
	codeNotifMissing      = 117003 // 404 找不到这条通知（不存在、不可见、跨租户或来源会话已删除）
	codeHandoffMissing    = 117004 // 404 找不到这次重规划交接（组没有 handoff，或不存在/不可见）
	codePlanInvalid       = 117101 // 400 任务计划不合法（具体原因进 data.reason）
	codePlanConflict      = 117102 // 409 创建键已经用于另一份计划（同键不同 plan_hash）
	codeTaskNotResumable  = 117103 // 409 这件任务现在不能恢复（非 interrupted／有活执行者／次数耗尽）
	codeTaskFinished      = 117104 // 409 这件任务已结束，不能停止
	codeOrchFinished      = 117105 // 409 这个编排组已结束，不能停止
	codeRevisionStale     = 117106 // 409 计划已有新修订，请重新读取后再试（修订与继续共用）
	codeNotRevisable      = 117107 // 409 这个编排组现在不能修订
	codeRevisionConflict  = 117108 // 409 这个修订键已经用于另一次修订
	codeNotifNotRetryable = 117109 // 409 这条通知现在不能重新处理（非 failed、状态矛盾、旧 attempt 或已消费）
	codeArtifactInvalid   = 117110 // 409 结果产物已不可读取（恢复前发现路径失效、越界或文件不存在）
	// 117111–117113：并行任务工作区隔离（doc/74 §4.7）。
	codeWorkspaceConfigInvalid = 117111 // 400 工作区配置不合法（mode 词表、shared 携带验证命令、验证命令超限/NUL；原因进 data.reason）
	codeTaskNotRepublishable   = 117112 // 409 这件任务现在不能重新发布（非最终、非 blocked、非发布错误等）
	codeWorkspacePublishing    = 117113 // 409 项目正在发布结果，请稍后再试（只在 workspaces 有当前发布标记时挡同项目新 run）
	// 117114–117116：目标重规划与项目目录（doc/75／doc/76）。
	codeSuccessorNotAllowed     = 117114 // 409 这个编排组现在不能创建继任组（已有继任者／状态不允许）
	codeSuccessorInvalid        = 117115 // 400 继任方案不合法（可行性判定、原因、复用或画布；原因进 data.reason）
	codeLayoutUnmigrated        = 117116 // 409 这个项目还是旧目录布局，需要先跑显式迁移
	codeWorkspaceUnfinishedFlow = 120205 // 409 项目还有未完成的工作（未终态 Flow 或结果正在发布）
	// 117117–117118：后台命令（doc/82 §6.3）。117119（Task 尚有未收口后台命令）只在 doc/40 词表登记，
	// 没有 HTTP 提交面——实际拒绝走工具错误句子（submitErrText 的 errSubmitJobsRunning）。
	codeJobMissing      = 117117 // 404 找不到这条命令（不存在、不可见或跨租户）
	codeJobNotStoppable = 117118 // 409 这条命令正在停止中，不能重复请求
	// 121 = 模型配置面（doc/109 第一包 M4/M5；登记在 doc/40 §4.2h）。
	// 1210xx 是这一段的输入与可见性问题；121009 是 embedding 格存不了。
	codeSlotBad          = 121001 // 400 :slot 不是 agent / memory.extract / embedding 之一
	codeSlotBadRef       = 121002 // 400 模型引用格式不对（或厂商不在目录里又没填地址）
	codeSlotBadBaseURL   = 121003 // 400 地址不合法，或内网/环回地址而实例没放开
	codeSlotBadAPIKey    = 121004 // 400 密钥格式不对（超长、含空白或控制字符）
	codeSlotKeyChanged   = 121005 // 409 保留旧密钥，但厂商或地址变了
	codeSlotForbidden    = 121006 // 403 改的不是自己的格，又不是本组织管理员
	codeSlotNotMember    = 121007 // 404 这位用户不是本组织成员
	codeSlotNotAssembled = 121008 // 503 模型配置模块没有装配
	codeSlotEmbedRejected = 121009 // 400 embedding 格存不了（实测不通过／维度超上限／空间数到上限）
	// 121010–121012：模型供应商页（doc/111；登记在 doc/40 §4.2h）。
	codeProviderUnknown   = 121010 // 400 供应商不在目录里，或与 ref 的厂商前缀不一致
	codeReasoningBadLevel = 121011 // 400 档位不在该模型的档位表里
	codeWebToolsBad       = 121012 // 400 网络工具配置不合法（厂商词表／地址／密钥）
	// 121013–121016：LLM 网关（doc/112；登记在 doc/40 §4.2h）。
	codeGatewayNotConfigured   = 121013 // 400 网关未配置或未启用
	codeGatewayUnavailable     = 121014 // 502 网关连接失败或凭证无效
	codeGatewayConflict        = 121015 // 400 代配冲突（VK 状态不允许／预算参数非法）
	codeGatewayModelUnregistered = 121016 // 400 网关侧模型未登记（provider 不存在）
	codeInternal = 111901
)

// 导出别名：批次 1 迁出 dialogue 后，dialogue 包引用这些别名，不在 dialogue 内重复数字字面量。
const (
	CodeOK               = codeOK
	CodeBadJSON          = codeBadJSON
	CodeBadInput         = codeBadInput
	CodeSessionMissing   = codeSessionMissing
	CodeWorkspaceMissing = codeWorkspaceMissing
)

var (
	emailPattern    = regexp.MustCompile(`^[a-z0-9._%+\-]+@[a-z0-9.\-]+\.[a-z]{2,}$`)
	usernamePattern = regexp.MustCompile(`^[a-z0-9][a-z0-9_.\-]{0,31}$`)
)

func WriteEnvelope(c *gin.Context, status, code int, message string, data any) {
	httpapi.WriteEnvelope(c, status, code, message, data)
}

func (a *Auth) fail(c *gin.Context, status, code int, message string, err error) {
	if err != nil {
		log.Printf("%s %s: %v", c.Request.Method, c.Request.URL.Path, err)
	}
	WriteEnvelope(c, status, code, message, nil)
}

// NewAuth 读签发配置。密钥短于 32 字节、TTL 非法，都在这里失败，调用方启动即退。
func NewAuth(store AuthStore, dev bool) (*Auth, error) {
	secret := strings.TrimSpace(os.Getenv("TAKO_JWT_SECRET"))
	if len(secret) < 32 {
		return nil, errors.New("TAKO_JWT_SECRET 长度不足 32 字节（未设置算 0）")
	}
	ttl, err := envDuration("TAKO_ACCESS_TTL", 15*time.Minute)
	if err != nil {
		return nil, err
	}
	refresh, err := envDuration("TAKO_REFRESH_TTL", 30*24*time.Hour)
	if err != nil {
		return nil, err
	}
	session, err := envDuration("TAKO_SESSION_TTL", 7*24*time.Hour)
	if err != nil {
		return nil, err
	}
	return &Auth{
		store:      store,
		dev:        dev,
		issuer:     &tokenIssuer{secret: []byte(secret), ttl: ttl},
		refreshTTL: refresh,
		sessionTTL: session,
	}, nil
}

func envDuration(key string, fallback time.Duration) (time.Duration, error) {
	raw := strings.TrimSpace(os.Getenv(key))
	if raw == "" {
		return fallback, nil
	}
	if days, ok := strings.CutSuffix(raw, "d"); ok {
		n, err := strconv.Atoi(days)
		if err != nil || n <= 0 {
			return 0, errors.New(key + "=" + raw + " 必须是正时长（如 720h、30d）")
		}
		return time.Duration(n) * 24 * time.Hour, nil
	}
	d, err := time.ParseDuration(raw)
	if err != nil || d <= 0 {
		return 0, errors.New(key + "=" + raw + " 必须是正时长（如 15m、2s、30d）")
	}
	return d, nil
}

// web 会话 cookie（施工包 auth-cookie-session §3）：HttpOnly 让 JS 读不到；Secure 在
// localhost/127.0.0.1 亦被 Chrome/Firefox 接受；SameSite=Lax + Origin 校验（originGuard）
// 合起来挡 CSRF；不设 Domain = host-only，cookie 罐全浏览器一份，多 tab 天然统一。
const webSessionCookie = "tako_session"

func (a *Auth) setSessionCookie(c *gin.Context, sid string) {
	http.SetCookie(c.Writer, &http.Cookie{
		Name:     webSessionCookie,
		Value:    sid,
		Path:     "/",
		MaxAge:   int(a.sessionTTL.Seconds()),
		HttpOnly: true,
		Secure:   true,
		SameSite: http.SameSiteLaxMode,
	})
}

func (a *Auth) clearSessionCookie(c *gin.Context) {
	http.SetCookie(c.Writer, &http.Cookie{
		Name:     webSessionCookie,
		Value:    "",
		Path:     "/",
		MaxAge:   -1,
		HttpOnly: true,
		Secure:   true,
		SameSite: http.SameSiteLaxMode,
	})
}

func webSessionFrom(c *gin.Context) string {
	ck, err := c.Cookie(webSessionCookie)
	if err != nil {
		return ""
	}
	return strings.TrimSpace(ck)
}

func (a *Auth) Signup(c *gin.Context) {
	var req struct {
		Email    string `json:"email"`
		Password string `json:"password"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		WriteEnvelope(c, http.StatusBadRequest, codeBadJSON, "请求格式不对", nil)
		return
	}
	email, ok := normalizeEmail(req.Email)
	if !ok || len([]rune(req.Password)) < 8 {
		WriteEnvelope(c, http.StatusBadRequest, codeBadInput, "邮箱或密码不符合要求", nil)
		return
	}
	hash, err := bcrypt.GenerateFromPassword([]byte(req.Password), bcrypt.DefaultCost)
	if err != nil {
		a.fail(c, http.StatusInternalServerError, codeInternal, "服务暂时不可用，请再试一次", err)
		return
	}
	user, tenant, member, err := a.store.Signup(c.Request.Context(), email, string(hash))
	if errors.Is(err, ErrEmailTaken) {
		WriteEnvelope(c, http.StatusConflict, codeEmailTaken, "这个邮箱已经注册", nil)
		return
	}
	if err != nil {
		a.fail(c, http.StatusInternalServerError, codeInternal, "服务暂时不可用，请再试一次", err)
		return
	}
	access, exp, refresh, err := a.issuePair(c, user, tenant.ID)
	if err != nil {
		a.fail(c, http.StatusInternalServerError, codeInternal, "服务暂时不可用，请再试一次", err)
		return
	}
	// tm 推送（tm 第二包 M6）：C 端一人组织从这里进 tm（§7.3：组织与用户随注册推）。
	TmPushSignup(user.ID, tenant.ID, tenant.Name, member.Role)
	WriteEnvelope(c, http.StatusCreated, codeOK, "", signupData{
		User:         userBody{ID: user.ID, Email: user.Email},
		Tenant:       tenantBody{ID: tenant.ID, Kind: tenant.Kind, Name: tenant.Name},
		Membership:   memberBody{TenantID: member.TenantID, Role: member.Role},
		AccessToken:  access,
		TokenType:    "Bearer",
		ExpiresIn:    exp,
		RefreshToken: refresh,
	})
}

func (a *Auth) Login(c *gin.Context) {
	var req struct {
		Identifier string `json:"identifier"`
		Password   string `json:"password"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		WriteEnvelope(c, http.StatusBadRequest, codeBadJSON, "请求格式不对", nil)
		return
	}
	identifier, byEmail, ok := normalizeIdentifier(req.Identifier)
	if !ok {
		WriteEnvelope(c, http.StatusUnauthorized, codeBadCredentials, "账号或密码不正确", nil)
		return
	}
	var user User
	var err error
	if byEmail {
		user, err = a.store.GetUserByEmail(c.Request.Context(), identifier)
	} else {
		user, err = a.store.GetUserByUsername(c.Request.Context(), identifier)
	}
	if errors.Is(err, gorm.ErrRecordNotFound) {
		WriteEnvelope(c, http.StatusUnauthorized, codeBadCredentials, "账号或密码不正确", nil)
		return
	}
	if err != nil {
		a.fail(c, http.StatusInternalServerError, codeInternal, "服务暂时不可用，请再试一次", err)
		return
	}
	if bcrypt.CompareHashAndPassword([]byte(user.PasswordHash), []byte(req.Password)) != nil || user.Disabled {
		WriteEnvelope(c, http.StatusUnauthorized, codeBadCredentials, "账号或密码不正确", nil)
		return
	}
	data, access, exp, refresh, err := a.sessionFor(c, user)
	if errors.Is(err, ErrNotMember) {
		WriteEnvelope(c, http.StatusConflict, codeNoTenant, "请先选择工作区", nil)
		return
	}
	if err != nil {
		a.fail(c, http.StatusInternalServerError, codeInternal, "服务暂时不可用，请再试一次", err)
		return
	}
	data.AccessToken = access
	data.ExpiresIn = exp
	data.RefreshToken = refresh
	// Cookie 会话（施工包 §4）：body 字节不动，新增的只有 web_sessions 行 + Set-Cookie。
	// curl 等非浏览器客户端拿到 Set-Cookie 不消费，Bearer 路径照旧。
	sid, err := a.store.CreateWebSession(c.Request.Context(), user.ID, data.ActiveTenant.ID, a.sessionTTL)
	if err != nil {
		a.fail(c, http.StatusInternalServerError, codeInternal, "服务暂时不可用，请再试一次", err)
		return
	}
	a.setSessionCookie(c, sid)
	WriteEnvelope(c, http.StatusOK, codeOK, "", data)
}

func (a *Auth) Refresh(c *gin.Context) {
	var req struct {
		RefreshToken string `json:"refreshToken"`
	}
	if err := c.ShouldBindJSON(&req); err != nil || strings.TrimSpace(req.RefreshToken) == "" {
		if err != nil {
			WriteEnvelope(c, http.StatusBadRequest, codeBadJSON, "请求格式不对", nil)
			return
		}
		WriteEnvelope(c, http.StatusUnauthorized, codeBadRefresh, "登录已失效，请重新登录", nil)
		return
	}
	userID, raw, err := a.store.RotateRefreshToken(c.Request.Context(), hashRefresh(req.RefreshToken), a.refreshTTL)
	if errors.Is(err, ErrRefreshInvalid) {
		WriteEnvelope(c, http.StatusUnauthorized, codeBadRefresh, "登录已失效，请重新登录", nil)
		return
	}
	if err != nil {
		a.fail(c, http.StatusInternalServerError, codeInternal, "服务暂时不可用，请再试一次", err)
		return
	}
	user, err := a.store.GetUserByID(c.Request.Context(), userID)
	if err != nil || user.Disabled {
		WriteEnvelope(c, http.StatusUnauthorized, codeBadRefresh, "登录已失效，请重新登录", nil)
		return
	}
	tenant, _, _, err := a.store.ActiveTenantFor(c.Request.Context(), user)
	if err != nil {
		WriteEnvelope(c, http.StatusUnauthorized, codeBadRefresh, "登录已失效，请重新登录", nil)
		return
	}
	access, exp, err := a.issuer.issueAccessToken(user.ID, tenant.ID, user.TokenVersion)
	if err != nil {
		a.fail(c, http.StatusInternalServerError, codeInternal, "服务暂时不可用，请再试一次", err)
		return
	}
	WriteEnvelope(c, http.StatusOK, codeOK, "", pairData{
		AccessToken: access, TokenType: "Bearer", ExpiresIn: exp, RefreshToken: raw,
	})
}

func (a *Auth) Logout(c *gin.Context) {
	p, ok := PrincipalFrom(c)
	if !ok {
		WriteEnvelope(c, http.StatusUnauthorized, codeMissingToken, "请先登录", nil)
		return
	}
	if err := a.store.RevokeUserRefreshTokens(c.Request.Context(), p.UserID); err != nil {
		a.fail(c, http.StatusInternalServerError, codeInternal, "服务暂时不可用，请再试一次", err)
		return
	}
	// Cookie 会话销行（施工包 §4）：只销 cookie 指向的这一行（多设备各自登录各自退）；
	// Bearer 路径的 logout 无 cookie 可销，跳过。响应仍是 204 无 body。
	if sid := webSessionFrom(c); sid != "" {
		if err := a.store.RevokeWebSession(c.Request.Context(), sid); err != nil {
			a.fail(c, http.StatusInternalServerError, codeInternal, "服务暂时不可用，请再试一次", err)
			return
		}
	}
	a.clearSessionCookie(c)
	c.Status(http.StatusNoContent)
}

func (a *Auth) Me(c *gin.Context) {
	p, ok := PrincipalFrom(c)
	if !ok {
		WriteEnvelope(c, http.StatusUnauthorized, codeMissingToken, "请先登录", nil)
		return
	}
	rows, err := a.store.ListMemberships(c.Request.Context(), p.UserID)
	if err != nil {
		a.fail(c, http.StatusInternalServerError, codeInternal, "服务暂时不可用，请再试一次", err)
		return
	}
	WriteEnvelope(c, http.StatusOK, codeOK, "", meData{
		UserID: p.UserID, Email: p.Email, TenantID: p.TenantID, Role: p.Role,
		SystemAdmin: p.SystemAdmin, Memberships: toItems(rows),
	})
}

func (a *Auth) SwitchTenant(c *gin.Context) {
	p, ok := PrincipalFrom(c)
	if !ok {
		WriteEnvelope(c, http.StatusUnauthorized, codeMissingToken, "请先登录", nil)
		return
	}
	// 双轨分叉（施工包 §4）：带 Authorization 头走 Bearer 路径（请求/响应字节不动），
	// 否则走 Cookie 路径（body 只要求 tenantId，sid 轮换）。
	if _, hasBearer := bearer(c.GetHeader("Authorization")); hasBearer {
		a.switchTenantBearer(c, p)
		return
	}
	a.switchTenantCookie(c, p)
}

// switchTenantBearer 现行 Bearer 行为原样：body 需要 tenantId+refreshToken，
// SwitchDefaultTenant 校验成员资格并撤销这张 refresh。
func (a *Auth) switchTenantBearer(c *gin.Context, p principal) {
	var req struct {
		TenantID     string `json:"tenantId"`
		RefreshToken string `json:"refreshToken"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		WriteEnvelope(c, http.StatusBadRequest, codeBadJSON, "请求格式不对", nil)
		return
	}
	if strings.TrimSpace(req.TenantID) == "" || strings.TrimSpace(req.RefreshToken) == "" {
		WriteEnvelope(c, http.StatusBadRequest, codeBadJSON, "请求格式不对", nil)
		return
	}
	err := a.store.SwitchDefaultTenant(c.Request.Context(), p.UserID, req.TenantID, hashRefresh(req.RefreshToken))
	if errors.Is(err, ErrNotMember) {
		WriteEnvelope(c, http.StatusForbidden, codeNotMember, "你不是这个工作区的成员", nil)
		return
	}
	if errors.Is(err, ErrRefreshInvalid) {
		WriteEnvelope(c, http.StatusUnauthorized, codeBadRefresh, "登录已失效，请重新登录", nil)
		return
	}
	if err != nil {
		a.fail(c, http.StatusInternalServerError, codeInternal, "服务暂时不可用，请再试一次", err)
		return
	}
	user, err := a.store.GetUserByID(c.Request.Context(), p.UserID)
	if err != nil {
		a.fail(c, http.StatusInternalServerError, codeInternal, "服务暂时不可用，请再试一次", err)
		return
	}
	a.replySession(c, user, "")
}

// switchTenantCookie Cookie 路径：body 只要求 {tenantId}；校验成员资格（非成员 403
// codeNotMember 不变）→ 旧会话行 revoked + 新行（sid 轮换，旧 sid 立即失效，一个事务）
// → 新 Set-Cookie → 响应 data 与 login 同形（token 字段对浏览器无意义但保持形状）。
func (a *Auth) switchTenantCookie(c *gin.Context, p principal) {
	var req struct {
		TenantID string `json:"tenantId"`
	}
	if err := c.ShouldBindJSON(&req); err != nil || strings.TrimSpace(req.TenantID) == "" {
		WriteEnvelope(c, http.StatusBadRequest, codeBadJSON, "请求格式不对", nil)
		return
	}
	sid := webSessionFrom(c)
	if sid == "" {
		WriteEnvelope(c, http.StatusUnauthorized, codeMissingToken, "请先登录", nil)
		return
	}
	newSID, err := a.store.SwitchWebSessionTenant(c.Request.Context(), p.UserID, sid, req.TenantID, a.sessionTTL)
	if errors.Is(err, ErrNotMember) {
		WriteEnvelope(c, http.StatusForbidden, codeNotMember, "你不是这个工作区的成员", nil)
		return
	}
	if errors.Is(err, ErrRefreshInvalid) {
		// 会话行已被并发换掉或本就失效：cookie 路径统一回「请先登录」（施工包 §4）。
		WriteEnvelope(c, http.StatusUnauthorized, codeMissingToken, "请先登录", nil)
		return
	}
	if err != nil {
		a.fail(c, http.StatusInternalServerError, codeInternal, "服务暂时不可用，请再试一次", err)
		return
	}
	user, err := a.store.GetUserByID(c.Request.Context(), p.UserID)
	if err != nil {
		a.fail(c, http.StatusInternalServerError, codeInternal, "服务暂时不可用，请再试一次", err)
		return
	}
	a.replySession(c, user, newSID)
}

// replySession 出 sessionData 形状的响应体（login / switch-tenant 共用）；
// sid 非空时附带 Set-Cookie（新会话）。token 三件套照旧填进 body——Bearer 客户端消费，
// 浏览器忽略（施工包 §4：字段对 cookie 路径无意义但形状不变）。
func (a *Auth) replySession(c *gin.Context, user User, sid string) {
	data, access, exp, refresh, err := a.sessionFor(c, user)
	if err != nil {
		a.fail(c, http.StatusInternalServerError, codeInternal, "服务暂时不可用，请再试一次", err)
		return
	}
	data.AccessToken = access
	data.ExpiresIn = exp
	data.RefreshToken = refresh
	if sid != "" {
		a.setSessionCookie(c, sid)
	}
	WriteEnvelope(c, http.StatusOK, codeOK, "", data)
}

func (a *Auth) CreateDevTenant(c *gin.Context) {
	if !a.dev {
		c.Status(http.StatusNotFound)
		return
	}
	p, ok := PrincipalFrom(c)
	if !ok {
		WriteEnvelope(c, http.StatusUnauthorized, codeMissingToken, "请先登录", nil)
		return
	}
	var req struct {
		Name string `json:"name"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		WriteEnvelope(c, http.StatusBadRequest, codeBadJSON, "请求格式不对", nil)
		return
	}
	name := strings.TrimSpace(req.Name)
	if name == "" {
		WriteEnvelope(c, http.StatusBadRequest, codeNameRequired, "请填写工作区名称", nil)
		return
	}
	tenant, member, err := a.store.CreateTeamTenant(c.Request.Context(), p.UserID, name)
	if err != nil {
		a.fail(c, http.StatusInternalServerError, codeInternal, "服务暂时不可用，请再试一次", err)
		return
	}
	WriteEnvelope(c, http.StatusCreated, codeOK, "", devTenantData{
		Tenant:     tenantBody{ID: tenant.ID, Kind: tenant.Kind, Name: tenant.Name},
		Membership: memberBody{TenantID: member.TenantID, Role: member.Role},
	})
}

// RequireAuth 双轨鉴权（施工包 auth-cookie-session §5）：Authorization: Bearer 优先
// （现行 JWT 校验一字不动），无 Bearer 时——
//  1. /api/events 的 ?access_token=<jwt> 兜底（EventSource 带不了 Authorization 头，
//     doc/46 §7 第 5 条；后端继续接受，前端已不再使用，退役另案）；
//  2. 都没有 → Cookie 路径（tako_session → web_sessions 行）。
func (a *Auth) RequireAuth() gin.HandlerFunc {
	return func(c *gin.Context) {
		if raw, ok := bearer(c.GetHeader("Authorization")); ok {
			a.requireBearer(c, raw)
			return
		}
		if raw := strings.TrimSpace(c.Query("access_token")); raw != "" {
			// gin 默认日志只记 URL.Path 不带 query，token 短效、不进持久日志；
			// 其余端点照旧走 Header，不受影响。
			a.requireBearer(c, raw)
			return
		}
		a.requireWebSession(c)
	}
}

// requireBearer 现行 JWT 路径原样（只从 RequireAuth 里拆出来，一行未改语义）。
func (a *Auth) requireBearer(c *gin.Context, raw string) {
	sub, tid, ver, err := a.issuer.parseAccessToken(raw)
	if err != nil {
		if errors.Is(err, jwt.ErrTokenExpired) {
			WriteEnvelope(c, http.StatusUnauthorized, codeTokenExpired, "登录已过期，请重新登录", nil)
		} else {
			WriteEnvelope(c, http.StatusUnauthorized, codeInvalidToken, "登录已失效，请重新登录", nil)
		}
		c.Abort()
		return
	}
	user, err := a.store.GetUserByID(c.Request.Context(), sub)
	if err != nil || user.Disabled || user.TokenVersion != ver || tid == "" {
		WriteEnvelope(c, http.StatusUnauthorized, codeInvalidToken, "登录已失效，请重新登录", nil)
		c.Abort()
		return
	}
	okMember, err := a.store.HasActiveMembership(c.Request.Context(), user.ID, tid)
	if err != nil {
		a.fail(c, http.StatusInternalServerError, codeInternal, "服务暂时不可用，请再试一次", err)
		c.Abort()
		return
	}
	if !okMember {
		WriteEnvelope(c, http.StatusForbidden, codeNotMember, "你不是这个工作区的成员", nil)
		c.Abort()
		return
	}
	role := ""
	rows, err := a.store.ListMemberships(c.Request.Context(), user.ID)
	if err != nil {
		a.fail(c, http.StatusInternalServerError, codeInternal, "服务暂时不可用，请再试一次", err)
		c.Abort()
		return
	}
	for _, row := range rows {
		if row.TenantID == tid {
			role = row.Role
			break
		}
	}
	c.Set("tako.principal", principal{
		UserID: user.ID, Email: user.Email, TenantID: tid, Role: role, SystemAdmin: user.IsSystemAdmin,
	})
	c.Next()
}

// requireWebSession Cookie 路径（施工包 §5 规则 1–6）：
//  1. 读 cookie tako_session；无 → 401 codeMissingToken；
//  2. 查行：revoked_at IS NULL 且 expires_at > now，否则 401；
//  3. GetUserByID：不存在或 Disabled → 401；
//  4. HasActiveMembership：无 → 401（会话行 tenant 已失效，不等业务端点炸）；
//  5. 注入 principal（与 Bearer 路径同形状）→ Next；
//  6. 滑动续期：距 last_seen_at > 60s 时顺延（节流写，失败不阻塞本次请求）。
//
// cookie 无效/过期/被撤一律 401 codeMissingToken「请先登录」：浏览器端不区分原因，
// 不引入新码（施工包 §4）。token_version 的全局失效不在请求路径比对——现行代码没有
// 任何写点，将来写点出现时按规则同时撤该用户全部会话行（RevokeUserWebSessions）。
func (a *Auth) requireWebSession(c *gin.Context) {
	sid := webSessionFrom(c)
	if sid == "" {
		WriteEnvelope(c, http.StatusUnauthorized, codeMissingToken, "请先登录", nil)
		c.Abort()
		return
	}
	row, err := a.store.GetActiveWebSession(c.Request.Context(), sid)
	if err != nil {
		WriteEnvelope(c, http.StatusUnauthorized, codeMissingToken, "请先登录", nil)
		c.Abort()
		return
	}
	user, err := a.store.GetUserByID(c.Request.Context(), row.UserID)
	if err != nil || user.Disabled {
		WriteEnvelope(c, http.StatusUnauthorized, codeMissingToken, "请先登录", nil)
		c.Abort()
		return
	}
	okMember, err := a.store.HasActiveMembership(c.Request.Context(), user.ID, row.TenantID)
	if err != nil {
		a.fail(c, http.StatusInternalServerError, codeInternal, "服务暂时不可用，请再试一次", err)
		c.Abort()
		return
	}
	if !okMember {
		WriteEnvelope(c, http.StatusUnauthorized, codeMissingToken, "请先登录", nil)
		c.Abort()
		return
	}
	role := ""
	rows, err := a.store.ListMemberships(c.Request.Context(), user.ID)
	if err != nil {
		a.fail(c, http.StatusInternalServerError, codeInternal, "服务暂时不可用，请再试一次", err)
		c.Abort()
		return
	}
	for _, r := range rows {
		if r.TenantID == row.TenantID {
			role = r.Role
			break
		}
	}
	if time.Since(row.LastSeenAt) > time.Minute {
		a.store.TouchWebSession(c.Request.Context(), sid, a.sessionTTL)
	}
	c.Set("tako.principal", principal{
		UserID: user.ID, Email: user.Email, TenantID: row.TenantID, Role: role, SystemAdmin: user.IsSystemAdmin,
	})
	c.Next()
}

func (a *Auth) sessionFor(c *gin.Context, user User) (sessionData, string, int, string, error) {
	tenant, _, rows, err := a.store.ActiveTenantFor(c.Request.Context(), user)
	if err != nil {
		return sessionData{}, "", 0, "", err
	}
	access, exp, refresh, err := a.issuePair(c, user, tenant.ID)
	if err != nil {
		return sessionData{}, "", 0, "", err
	}
	return sessionData{
		TokenType:    "Bearer",
		User:         userBody{ID: user.ID, Email: user.Email},
		ActiveTenant: tenantBody{ID: tenant.ID, Kind: tenant.Kind, Name: tenant.Name},
		Memberships:  toItems(rows),
	}, access, exp, refresh, nil
}

func (a *Auth) issuePair(c *gin.Context, user User, tenantID string) (string, int, string, error) {
	access, exp, err := a.issuer.issueAccessToken(user.ID, tenantID, user.TokenVersion)
	if err != nil {
		return "", 0, "", err
	}
	refresh, err := a.store.IssueRefreshToken(c.Request.Context(), user.ID, tenantID, a.refreshTTL)
	if err != nil {
		return "", 0, "", err
	}
	return access, exp, refresh, nil
}

// RequireSystemAdmin 必须挂在 RequireAuth 后面：principal 已按当次请求从库里取出。
// 普通成员打到没有归属模型的全局端点时，这里回 403，不把媒体和记忆放给任意登录用户。
func (a *Auth) RequireSystemAdmin() gin.HandlerFunc {
	return func(c *gin.Context) {
		p, ok := PrincipalFrom(c)
		if !ok || !p.SystemAdmin {
			WriteEnvelope(c, http.StatusForbidden, codeForbidden, "没有权限做这件事", nil)
			c.Abort()
			return
		}
		c.Next()
	}
}

// RequireTenantRole 比较的是 token 里当前工作区的角色，不是平台管理员身份。
func (a *Auth) RequireTenantRole(min string) gin.HandlerFunc {
	need := roleRank(min)
	return func(c *gin.Context) {
		p, ok := PrincipalFrom(c)
		if !ok || roleRank(p.Role) < need {
			WriteEnvelope(c, http.StatusForbidden, codeForbidden, "没有权限做这件事", nil)
			c.Abort()
			return
		}
		c.Next()
	}
}

// PathTenantMatch 要求 URL 上的 tenant 就是 token 里的 active tenant。要管别的工作区，先切过去。
func (a *Auth) PathTenantMatch() gin.HandlerFunc {
	return func(c *gin.Context) {
		p, ok := PrincipalFrom(c)
		if !ok || c.Param("id") == "" || c.Param("id") != p.TenantID {
			WriteEnvelope(c, http.StatusForbidden, codeNotMember, "你不是这个工作区的成员", nil)
			c.Abort()
			return
		}
		if _, err := a.store.GetTenant(c.Request.Context(), p.TenantID); err != nil {
			WriteEnvelope(c, http.StatusForbidden, codeNotMember, "你不是这个工作区的成员", nil)
			c.Abort()
			return
		}
		c.Next()
	}
}

func PrincipalFrom(c *gin.Context) (principal, bool) {
	v, ok := c.Get("tako.principal")
	if !ok {
		return principal{}, false
	}
	p, ok := v.(principal)
	return p, ok
}

func bearer(header string) (string, bool) {
	raw, ok := strings.CutPrefix(header, "Bearer ")
	raw = strings.TrimSpace(raw)
	return raw, ok && raw != ""
}

func normalizeEmail(raw string) (string, bool) {
	email := strings.ToLower(strings.TrimSpace(raw))
	if !emailPattern.MatchString(email) {
		return "", false
	}
	return email, true
}

// NormalizeEmail 是给身份面（internal/tenant）用的薄封装：校验规则只有这一份。
func NormalizeEmail(raw string) (string, bool) { return normalizeEmail(raw) }

// normalizeIdentifier 把登录名分成两类：带 @ 的按邮箱校验，其余按用户名校验。
// 格式不合法与查不到都回同一句凭据错误，不把「这个账号存不存在」泄漏给调用方。
func normalizeIdentifier(raw string) (value string, byEmail bool, ok bool) {
	id := strings.ToLower(strings.TrimSpace(raw))
	if id == "" {
		return "", false, false
	}
	if strings.ContainsRune(id, '@') {
		if !emailPattern.MatchString(id) {
			return "", true, false
		}
		return id, true, true
	}
	if !usernamePattern.MatchString(id) {
		return "", false, false
	}
	return id, false, true
}

func toItems(rows []MemberListing) []membershipItem {
	out := make([]membershipItem, 0, len(rows))
	for _, row := range rows {
		out = append(out, membershipItem{TenantID: row.TenantID, TenantName: row.TenantName, Role: row.Role})
	}
	return out
}

func (t *tokenIssuer) issueAccessToken(userID, tenantID string, ver int) (string, int, error) {
	return t.issueAccessTokenWithTTL(userID, tenantID, ver, t.ttl)
}

// issueAccessTokenWithTTL 签一张指定 TTL 的 access token。
// 换票端点（POST /api/auth/memory-token）用它签 15 分钟短期票给 tm 控制台
//（tm 第二包 M6；doc/109 §7.2：浏览器手里只有 cookie，换票是免登录的唯一通道）。
func (t *tokenIssuer) issueAccessTokenWithTTL(userID, tenantID string, ver int, ttl time.Duration) (string, int, error) {
	now := time.Now().UTC()
	id, err := ulid.New(ulid.Now(), rand.Reader)
	if err != nil {
		return "", 0, err
	}
	claims := jwt.MapClaims{
		"sub": userID,
		"tid": tenantID,
		"jti": id.String(),
		"ver": ver,
		"iat": now.Unix(),
		"exp": now.Add(ttl).Unix(),
		"iss": "tako",
		"aud": "tako-api",
	}
	signed, err := jwt.NewWithClaims(jwt.SigningMethodHS256, claims).SignedString(t.secret)
	if err != nil {
		return "", 0, err
	}
	return signed, int(ttl.Seconds()), nil
}

// memoryTokenData 是换票端点的响应体（契约用例 117）。
type memoryTokenData struct {
	AccessToken string `json:"accessToken"`
	TokenType   string `json:"tokenType"`
	ExpiresIn   int    `json:"expiresIn"`
}

// MemoryToken 是 POST /api/auth/memory-token：用当前会话换一张 15 分钟的短期
// access token，给 tm 控制台免登录用（doc/109 §7.2；tm 第二包 M6）。
func (a *Auth) MemoryToken(c *gin.Context) {
	p, ok := PrincipalFrom(c)
	if !ok {
		WriteEnvelope(c, http.StatusUnauthorized, codeMissingToken, "请先登录", nil)
		return
	}
	user, err := a.store.GetUserByID(c.Request.Context(), p.UserID)
	if err != nil || user.Disabled {
		WriteEnvelope(c, http.StatusUnauthorized, codeMissingToken, "请先登录", nil)
		return
	}
	tok, exp, err := a.issuer.issueAccessTokenWithTTL(user.ID, p.TenantID, user.TokenVersion, 15*time.Minute)
	if err != nil {
		a.fail(c, http.StatusInternalServerError, codeInternal, "服务暂时不可用，请再试一次", err)
		return
	}
	WriteEnvelope(c, http.StatusOK, codeOK, "", memoryTokenData{
		AccessToken: tok,
		TokenType:   "Bearer",
		ExpiresIn:   exp,
	})
}

func (t *tokenIssuer) parseAccessToken(raw string) (sub, tid string, ver int, err error) {
	parser := jwt.NewParser(
		jwt.WithValidMethods([]string{jwt.SigningMethodHS256.Alg()}),
		jwt.WithIssuer("tako"),
		jwt.WithAudience("tako-api"),
		jwt.WithExpirationRequired(),
	)
	tok, err := parser.Parse(raw, func(tok *jwt.Token) (any, error) {
		return t.secret, nil
	})
	if err != nil {
		return "", "", 0, err
	}
	claims, ok := tok.Claims.(jwt.MapClaims)
	if !ok {
		return "", "", 0, jwt.ErrTokenInvalidClaims
	}
	sub, _ = claims["sub"].(string)
	tid, _ = claims["tid"].(string)
	switch n := claims["ver"].(type) {
	case float64:
		ver = int(n)
	case int:
		ver = n
	}
	if sub == "" || claims["aud"] != "tako-api" {
		return "", "", 0, jwt.ErrTokenInvalidClaims
	}
	return sub, tid, ver, nil
}
