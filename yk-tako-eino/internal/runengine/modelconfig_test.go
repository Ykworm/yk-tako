// 本文件：模型配置面在宿主这一侧的测试——
//
//	① 「谁都没填」时记忆抽取的解析结果与**今天逐字节相同**（对照测试）；
//	② 六个新端点的响应字节与业务码。
//
// 对照测试的公式**手写**在测试里，不从被测代码取（取了就是自证）。
package runengine

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/Ykworm/yk-tako-mem/modelconfig"
	"github.com/gin-gonic/gin"
	"gorm.io/gorm"
)

func init() {
	// 生产是 app 在 init 里指过来的（internal/app/modelconfig.go）。这里同样指一下，
	// 让 OpenStore 的迁移把用户级那张表建出来。
	ApplyModelConfigSchema = func(db *gorm.DB) error { return modelconfig.Migrate(db, "public") }
	ApplyDurableModelConfigSchema = func(db *gorm.DB) error { return modelconfig.Migrate(db, "") }
}

// fakeModelSource 记下每次建客户端的（缓存键、引用、环境变量对）。
type fakeModelSource struct {
	mu    sync.Mutex
	calls []modelSourceCall
}

type modelSourceCall struct {
	CacheKey       string
	Ref            string
	Env            []string
	ReasoningLevel string
}

func (f *fakeModelSource) Build(ctx context.Context, cacheKey, ref string, env []string, reasoningLevel, catalogRef string) (TenantBuilt, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, modelSourceCall{CacheKey: cacheKey, Ref: ref, Env: append([]string{}, env...), ReasoningLevel: reasoningLevel})
	return TenantBuilt{Ref: ref, Provider: "deepseek", ModelID: "deepseek-chat", ReasoningLevel: reasoningLevel}, nil
}

// fixedProber 是 embedding 维度实测的替身：固定维度，不发网络请求。
type fixedProber struct {
	dim int
	err error
}

func (p fixedProber) ProbeDim(ctx context.Context, in modelconfig.ProbeInput) (int, error) {
	if p.err != nil {
		return 0, p.err
	}
	return p.dim, nil
}

// newModelConfigForTest 装一套模型配置真源（app 那套装配的替身）。
func newModelConfigForTest(t *testing.T, s *Store, models *TenantModels) *modelconfig.Resolver {
	t.Helper()
	resolver := NewModelConfig(s, models, ModelConfigOptions{AllowPrivate: true})
	if resolver == nil {
		t.Fatal("模型配置真源没装上")
	}
	resolver.SetProber(fixedProber{dim: 1024})
	s.SetModelConfig(resolver)
	models.SetSlots(resolver)
	return resolver
}

// ===== 对照测试：没填任何格时与今天逐字节相同 =====

func TestMemoryModelUnconfiguredMatchesTodayFormula(t *testing.T) {
	s := newTestStore(t, testLease, testTTL)
	ctx := context.Background()
	t.Setenv("TAKO_DATA_KEY", "0123456789abcdef0123456789abcdef")
	user, tenant, _, err := s.Signup(ctx, "modelcfg-today@example.com", "hash")
	if err != nil {
		t.Fatal(err)
	}
	if err := s.PutRuntimeConfig(ctx, tenant.ID, user.ID, runtimeConfig{
		ModelRef: "deepseek/deepseek-chat",
		Secrets:  map[string]string{"DEEPSEEK_API_KEY": "org-key"},
	}); err != nil {
		t.Fatal(err)
	}

	// 平台环境里带一把密钥：今天的口径是**丢掉**平台 *_API_KEY，只用租户自己解开的密钥。
	platform := []string{
		"DEEPSEEK_API_KEY=platform-key",
		"TAKO_MODEL=deepseek/deepseek-chat",
		"OTHER=1",
	}
	models := NewTenantModels(&fakeModelSource{}, platform, "deepseek/deepseek-chat")
	s.SetTenantModels(models)
	// 装上模型配置真源——「谁都没填」时它必须**不改变任何字节**。
	newModelConfigForTest(t, s, models)

	plan, err := s.planMemoryModel(ctx, tenant.ID, user.ID)
	if err != nil {
		t.Fatal(err)
	}

	// —— 今天的公式，手写在这（不从被测代码取）——
	// 引用 = effectiveModelRef("", 组织 ModelRef, 实例主模型) = 组织的 ModelRef。
	wantRef := "deepseek/deepseek-chat"
	// 环境 = 平台环境去掉 *_API_KEY，再叠组织 Secrets（按键名排序）。
	wantEnv := []string{
		"TAKO_MODEL=deepseek/deepseek-chat",
		"OTHER=1",
		"DEEPSEEK_API_KEY=org-key",
	}
	// 缓存键 = 租户 + \x00 + 引用 + \x00 + 组织配置原文的 sha256 十六进制。
	_, raw, err := s.RuntimeConfigRecord(ctx, tenant.ID)
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256([]byte(raw))
	wantCacheKey := tenant.ID + "\x00" + wantRef + "\x00" + hex.EncodeToString(sum[:])

	if plan.Ref != wantRef {
		t.Fatalf("引用 = %q, want %q", plan.Ref, wantRef)
	}
	if !reflect.DeepEqual(plan.Env, wantEnv) {
		t.Fatalf("环境变量对 = %#v, want %#v", plan.Env, wantEnv)
	}
	if plan.CacheKey != wantCacheKey {
		t.Fatalf("缓存键 = %q, want %q", plan.CacheKey, wantCacheKey)
	}
}

func TestMemoryModelUnconfiguredWithoutOrgModelRefMatchesTodayFormula(t *testing.T) {
	s := newTestStore(t, testLease, testTTL)
	ctx := context.Background()
	t.Setenv("TAKO_DATA_KEY", "0123456789abcdef0123456789abcdef")
	user, tenant, _, err := s.Signup(ctx, "modelcfg-instance@example.com", "hash")
	if err != nil {
		t.Fatal(err)
	}
	// 组织没配 ModelRef：落到实例主模型。
	platform := []string{"TAKO_MODEL=deepseek/deepseek-chat"}
	models := NewTenantModels(&fakeModelSource{}, platform, "deepseek/deepseek-chat")
	s.SetTenantModels(models)
	newModelConfigForTest(t, s, models)

	plan, err := s.planMemoryModel(ctx, tenant.ID, user.ID)
	if err != nil {
		t.Fatal(err)
	}
	_, raw, err := s.RuntimeConfigRecord(ctx, tenant.ID)
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256([]byte(raw))
	wantRef := "deepseek/deepseek-chat"
	wantCacheKey := tenant.ID + "\x00" + wantRef + "\x00" + hex.EncodeToString(sum[:])
	if plan.Ref != wantRef {
		t.Fatalf("引用 = %q, want %q", plan.Ref, wantRef)
	}
	if plan.CacheKey != wantCacheKey {
		t.Fatalf("缓存键 = %q, want %q", plan.CacheKey, wantCacheKey)
	}
	if !reflect.DeepEqual(plan.Env, []string{"TAKO_MODEL=deepseek/deepseek-chat"}) {
		t.Fatalf("环境变量对 = %#v", plan.Env)
	}
}

// ===== 端点 =====

// slotRouter 起一套带模型配置真源的路由。
func slotRouter(t *testing.T) (*gin.Engine, *Store, string, string) {
	t.Helper()
	s := newTestStore(t, testLease, testTTL)
	t.Setenv("TAKO_JWT_SECRET", "contract-test-jwt-secret-32bytes-ok!")
	models := NewTenantModels(&fakeModelSource{}, []string{"TAKO_MODEL=deepseek/deepseek-chat"}, "deepseek/deepseek-chat")
	s.SetTenantModels(models)
	newModelConfigForTest(t, s, models)
	// 模型格 7 条在域包：RouterFor 前装上，否则 404。
	if OpenModelRoutes == nil {
		t.Fatal("OpenModelRoutes 未装配（modelhost_link_test 的 init 应装上）")
	}
	oldRoutes := ModelRoutes
	ModelRoutes = OpenModelRoutes(s)
	t.Cleanup(func() { ModelRoutes = oldRoutes })
	a, err := NewAuth(s, false)
	if err != nil {
		t.Fatal(err)
	}
	srv := NewServer(s, 200, false, nil, 3, a, "")
	// 控制面（runtime-config 等）在租户域：RouterFor 前装上，否则 404。
	if OpenProductRoutes == nil {
		t.Fatal("OpenProductRoutes 未装配（product_link_test 的 init 应装上）")
	}
	oldTenant := TenantRoutes
	TenantRoutes = OpenProductRoutes(s, srv)
	t.Cleanup(func() { TenantRoutes = oldTenant })
	r := srv.RouterFor()
	email, tenantID := seedCookieUser(t, s, "model-slots@example.com")
	return r, s, email, tenantID
}

func TestModelSlotsEndpoints(t *testing.T) {
	r, _, email, _ := slotRouter(t)
	w := cookieLogin(t, r, email)
	if w.Code != http.StatusOK {
		t.Fatalf("login = %d %s", w.Code, w.Body.String())
	}
	cookie := sessionCookieValue(t, w)

	// GET /api/me/model-slots：三个键永远都在，没填的格是 null。
	w = slotRequest(t, r, cookie, http.MethodGet, "/api/me/model-slots", "")
	if w.Code != http.StatusOK {
		t.Fatalf("GET model-slots = %d %s", w.Code, w.Body.String())
	}
	body := w.Body.String()
	for _, want := range []string{
		`"code":0`, `"message":""`,
		`"agent":null`, `"memory.extract":null`, `"embedding":null`,
	} {
		if !strings.Contains(body, want) {
			t.Fatalf("GET model-slots 响应缺 %s：%s", want, body)
		}
	}

	// PUT /api/me/model-slots/agent：回写后的那一格视图（data 不包 slots）。
	w = slotRequest(t, r, cookie, http.MethodPut, "/api/me/model-slots/agent",
		`{"ref":"openai/gpt-4o","apiKey":"sk-member-7f3a"}`)
	if w.Code != http.StatusOK {
		t.Fatalf("PUT model-slots/agent = %d %s", w.Code, w.Body.String())
	}
	body = w.Body.String()
	if !strings.HasPrefix(body, `{"code":0,"message":"","data":{"ref":"openai/gpt-4o","baseUrl":"","protocol":"","keyFP":"`) {
		t.Fatalf("PUT 响应字节 = %s", body)
	}
	if strings.Contains(body, "sk-member-7f3a") {
		t.Fatalf("响应里带出了密钥明文：%s", body)
	}
	// 指纹是 12 位十六进制。
	fp := between(t, body, `"keyFP":"`, `"`)
	if len(fp) != 12 {
		t.Fatalf("keyFP = %q, want 12 位十六进制", fp)
	}
	for _, r := range fp {
		if !strings.ContainsRune("0123456789abcdef", r) {
			t.Fatalf("keyFP = %q, want 十六进制", fp)
		}
	}

	// GET /api/me/model-slots：现在 agent 那一格有内容，另两格还是 null。
	w = slotRequest(t, r, cookie, http.MethodGet, "/api/me/model-slots", "")
	body = w.Body.String()
	if !strings.Contains(body, `"agent":{"ref":"openai/gpt-4o"`) {
		t.Fatalf("GET model-slots 响应 = %s", body)
	}
	if !strings.Contains(body, `"memory.extract":null`) {
		t.Fatalf("GET model-slots 响应 = %s", body)
	}

	// GET /api/me/model-slots/effective：三格此刻生效的那一份。
	w = slotRequest(t, r, cookie, http.MethodGet, "/api/me/model-slots/effective", "")
	if w.Code != http.StatusOK {
		t.Fatalf("GET effective = %d %s", w.Code, w.Body.String())
	}
	body = w.Body.String()
	if !strings.Contains(body, `"agent":{"slot":"agent","level":"user","ref":"openai/gpt-4o","baseUrl":"","protocol":"","keyFP":"`) {
		t.Fatalf("GET effective 响应 = %s", body)
	}
	if !strings.Contains(body, `"origin":"u:`) {
		t.Fatalf("GET effective 缺 origin：%s", body)
	}
	// 抽取格走到第三跳（用户自己填的 agent 格）——级别是 user，来源格是 agent。
	if !strings.Contains(body, `"memory.extract":{"slot":"memory.extract","level":"user","ref":"openai/gpt-4o"`) {
		t.Fatalf("GET effective 响应 = %s", body)
	}
	if !strings.Contains(body, `"embedding":{"slot":"embedding","level":"none","ref":"","baseUrl":"","protocol":"","keyFP":"","origin":""}`) {
		t.Fatalf("GET effective 响应 = %s", body)
	}

	// DELETE /api/me/model-slots/agent：清掉这一格。
	w = slotRequest(t, r, cookie, http.MethodDelete, "/api/me/model-slots/agent", "")
	if w.Code != http.StatusOK {
		t.Fatalf("DELETE model-slots/agent = %d %s", w.Code, w.Body.String())
	}
	if got := w.Body.String(); got != `{"code":0,"message":"","data":null}` {
		t.Fatalf("DELETE 响应字节 = %s", got)
	}
}

func TestModelSlotKeyKeptAbsentMaskedAndCleared(t *testing.T) {
	r, s, email, tenantID := slotRouter(t)
	// 组织侧备一把同名厂商的密钥：清空自己这一格的密钥后，这一格改用组织的密钥。
	if err := s.PutRuntimeConfig(context.Background(), tenantID, "", runtimeConfig{
		ModelRef: "deepseek/deepseek-chat",
		Secrets:  map[string]string{"OPENAI_API_KEY": "org-openai-key"},
	}); err != nil {
		t.Fatal(err)
	}
	w := cookieLogin(t, r, email)
	cookie := sessionCookieValue(t, w)

	// 先存一把密钥。
	w = slotRequest(t, r, cookie, http.MethodPut, "/api/me/model-slots/agent",
		`{"ref":"openai/gpt-4o","apiKey":"sk-first"}`)
	if w.Code != http.StatusOK {
		t.Fatalf("PUT = %d %s", w.Code, w.Body.String())
	}
	firstFP := between(t, w.Body.String(), `"keyFP":"`, `"`)

	// 密钥缺席 = 保留旧密钥（只改模型名，厂商没变）。
	w = slotRequest(t, r, cookie, http.MethodPut, "/api/me/model-slots/agent",
		`{"ref":"openai/gpt-4o-mini"}`)
	if w.Code != http.StatusOK {
		t.Fatalf("PUT = %d %s", w.Code, w.Body.String())
	}
	if got := between(t, w.Body.String(), `"keyFP":"`, `"`); got != firstFP {
		t.Fatalf("密钥缺席后指纹变了：%q vs %q", got, firstFP)
	}

	// 密钥给「••••」= 保留旧密钥。
	w = slotRequest(t, r, cookie, http.MethodPut, "/api/me/model-slots/agent",
		`{"ref":"openai/gpt-4o","apiKey":"••••"}`)
	if w.Code != http.StatusOK {
		t.Fatalf("PUT = %d %s", w.Code, w.Body.String())
	}
	if got := between(t, w.Body.String(), `"keyFP":"`, `"`); got != firstFP {
		t.Fatalf("掩码后指纹变了：%q vs %q", got, firstFP)
	}

	// 显式空串 = 清掉密钥。
	w = slotRequest(t, r, cookie, http.MethodPut, "/api/me/model-slots/agent",
		`{"ref":"openai/gpt-4o","apiKey":""}`)
	if w.Code != http.StatusOK {
		t.Fatalf("PUT = %d %s", w.Code, w.Body.String())
	}
	if got := between(t, w.Body.String(), `"keyFP":"`, `"`); got != "" {
		t.Fatalf("清掉密钥后指纹 = %q, want 空", got)
	}
}

func TestModelSlotErrorCodes(t *testing.T) {
	r, _, email, _ := slotRouter(t)
	w := cookieLogin(t, r, email)
	cookie := sessionCookieValue(t, w)

	cases := []struct {
		name string
		path string
		body string
		code int
	}{
		{"格名不对", "/api/me/model-slots/nosuch", `{"ref":"openai/gpt-4o"}`, 121001},
		{"引用格式不对", "/api/me/model-slots/agent", `{"ref":"gpt-4o"}`, 121002},
		{"厂商不在目录里", "/api/me/model-slots/agent", `{"ref":"nosuchvendor/x","apiKey":"k"}`, 121002},
		{"地址不合法", "/api/me/model-slots/agent", `{"ref":"openai/gpt-4o","baseUrl":"ftp://x/v1","apiKey":"k"}`, 121003},
		{"密钥格式不对", "/api/me/model-slots/agent", `{"ref":"openai/gpt-4o","apiKey":"sk bad"}`, 121004},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			w := slotRequest(t, r, cookie, http.MethodPut, tc.path, tc.body)
			if !strings.Contains(w.Body.String(), `"code":`+strconv.Itoa(tc.code)) {
				t.Fatalf("响应 = %s, want code %d", w.Body.String(), tc.code)
			}
			if !strings.Contains(w.Body.String(), `"data":null`) {
				t.Fatalf("失败体缺 data:null：%s", w.Body.String())
			}
		})
	}
}

func TestModelSlotKeyChangedIsConflict(t *testing.T) {
	r, _, email, _ := slotRouter(t)
	w := cookieLogin(t, r, email)
	cookie := sessionCookieValue(t, w)

	w = slotRequest(t, r, cookie, http.MethodPut, "/api/me/model-slots/agent",
		`{"ref":"openai/gpt-4o","apiKey":"sk-first"}`)
	if w.Code != http.StatusOK {
		t.Fatalf("PUT = %d %s", w.Code, w.Body.String())
	}
	// 换厂商还要求保留旧密钥 → 121005。
	w = slotRequest(t, r, cookie, http.MethodPut, "/api/me/model-slots/agent",
		`{"ref":"deepseek/deepseek-chat","apiKey":"••••"}`)
	if w.Code != http.StatusConflict {
		t.Fatalf("状态码 = %d, want 409：%s", w.Code, w.Body.String())
	}
	if !strings.Contains(w.Body.String(), `"code":121005`) {
		t.Fatalf("响应 = %s, want code 121005", w.Body.String())
	}
}

func TestMemberModelSlotEndpoints(t *testing.T) {
	r, s, email, tenantID := slotRouter(t)
	w := cookieLogin(t, r, email)
	cookie := sessionCookieValue(t, w)

	// 找到这位用户的 id。
	userID := memberUserID(t, s, tenantID, email)

	// 代配：写一格。
	w = slotRequest(t, r, cookie, http.MethodPut,
		"/api/tenants/"+tenantID+"/members/"+userID+"/model-slots/agent",
		`{"ref":"openai/gpt-4o","apiKey":"sk-admin-set"}`)
	if w.Code != http.StatusOK {
		t.Fatalf("代配 PUT = %d %s", w.Code, w.Body.String())
	}
	if strings.Contains(w.Body.String(), "sk-admin-set") {
		t.Fatalf("代配响应带出了密钥：%s", w.Body.String())
	}

	// 代配：读回来。
	w = slotRequest(t, r, cookie, http.MethodGet,
		"/api/tenants/"+tenantID+"/members/"+userID+"/model-slots/agent", "")
	if w.Code != http.StatusOK {
		t.Fatalf("代配 GET = %d %s", w.Code, w.Body.String())
	}
	if !strings.Contains(w.Body.String(), `"ref":"openai/gpt-4o"`) {
		t.Fatalf("代配 GET 响应 = %s", w.Body.String())
	}

	// 代配：清掉。
	w = slotRequest(t, r, cookie, http.MethodDelete,
		"/api/tenants/"+tenantID+"/members/"+userID+"/model-slots/agent", "")
	if w.Code != http.StatusOK {
		t.Fatalf("代配 DELETE = %d %s", w.Code, w.Body.String())
	}
	if got := w.Body.String(); got != `{"code":0,"message":"","data":null}` {
		t.Fatalf("代配 DELETE 响应字节 = %s", got)
	}

	// 不是本组织成员 → 121007。
	w = slotRequest(t, r, cookie, http.MethodGet,
		"/api/tenants/"+tenantID+"/members/u_not_a_member/model-slots/agent", "")
	if !strings.Contains(w.Body.String(), `"code":121007`) {
		t.Fatalf("响应 = %s, want code 121007", w.Body.String())
	}
}

func TestRuntimeConfigKeepsOrgSlotsOnAbsentAndClearsOnNull(t *testing.T) {
	r, _, email, tenantID := slotRouter(t)
	w := cookieLogin(t, r, email)
	cookie := sessionCookieValue(t, w)

	// 存一格组织级抽取模型。
	w = slotRequest(t, r, cookie, http.MethodPut, "/api/tenants/"+tenantID+"/runtime-config",
		`{"modelRef":"deepseek/deepseek-chat","mcpServers":{},"secrets":{},"sandbox":{"network":false},`+
			`"memoryExtract":{"ref":"openai/gpt-4o","apiKey":"sk-org"}}`)
	if w.Code != http.StatusOK {
		t.Fatalf("PUT runtime-config = %d %s", w.Code, w.Body.String())
	}
	body := w.Body.String()
	if !strings.Contains(body, `"memoryExtract":{"ref":"openai/gpt-4o","baseUrl":"","protocol":"","keyFP":"`) {
		t.Fatalf("GET runtime-config 响应 = %s", body)
	}
	if !strings.Contains(body, `"embedding":null`) {
		t.Fatalf("GET runtime-config 缺 embedding:null：%s", body)
	}
	if strings.Contains(body, "sk-org") {
		t.Fatalf("runtime-config 响应带出了密钥：%s", body)
	}

	// 老前端整份回存（body 里没有新键）→ 这一格不动。
	w = slotRequest(t, r, cookie, http.MethodPut, "/api/tenants/"+tenantID+"/runtime-config",
		`{"modelRef":"deepseek/deepseek-chat","mcpServers":{},"secrets":{},"sandbox":{"network":false}}`)
	if w.Code != http.StatusOK {
		t.Fatalf("PUT runtime-config = %d %s", w.Code, w.Body.String())
	}
	if !strings.Contains(w.Body.String(), `"memoryExtract":{"ref":"openai/gpt-4o"`) {
		t.Fatalf("整份回存后这一格被抹掉了：%s", w.Body.String())
	}

	// 给 null = 清空这一格。
	w = slotRequest(t, r, cookie, http.MethodPut, "/api/tenants/"+tenantID+"/runtime-config",
		`{"modelRef":"deepseek/deepseek-chat","mcpServers":{},"secrets":{},"sandbox":{"network":false},"memoryExtract":null}`)
	if w.Code != http.StatusOK {
		t.Fatalf("PUT runtime-config = %d %s", w.Code, w.Body.String())
	}
	if !strings.Contains(w.Body.String(), `"memoryExtract":null`) {
		t.Fatalf("给 null 后这一格没被清掉：%s", w.Body.String())
	}
}

// ===== 小工具 =====

// slotRequest 发一个带会话 cookie 的请求。
func slotRequest(t *testing.T, r *gin.Engine, cookie string, method, path, body string) *httptest.ResponseRecorder {
	t.Helper()
	w := httptest.NewRecorder()
	var reader io.Reader
	if body != "" {
		reader = strings.NewReader(body)
	}
	req := httptest.NewRequest(method, path, reader)
	req.Header.Set("Content-Type", "application/json")
	req.AddCookie(&http.Cookie{Name: webSessionCookie, Value: cookie})
	r.ServeHTTP(w, req)
	return w
}

// between 取两个标记之间的那一段。
func between(t *testing.T, s, left, right string) string {
	t.Helper()
	i := strings.Index(s, left)
	if i < 0 {
		t.Fatalf("响应里没有 %s：%s", left, s)
	}
	rest := s[i+len(left):]
	j := strings.Index(rest, right)
	if j < 0 {
		t.Fatalf("响应里没有 %s：%s", right, s)
	}
	return rest[:j]
}

// memberUserID 找一位成员的用户 id。
func memberUserID(t *testing.T, s *Store, tenantID, email string) string {
	t.Helper()
	rows, err := s.ListMembers(context.Background(), tenantID)
	if err != nil {
		t.Fatal(err)
	}
	for _, row := range rows {
		if row.Email == email {
			return row.UserID
		}
	}
	t.Fatalf("租户 %s 里找不到 %s", tenantID, email)
	return ""
}
