package runengine

// 本文件：tako 侧的 tm 推送（doc/109 §7.3；tm 第二包 M6）。
//
// 配置改了真源就异步推 tm 的 /platform 接口：fire-and-forget goroutine +
// 失败重试（1/5/30 分钟三档退避，同 memoryRetryBackoff 口径）＋ 每小时全量对账兜底。
// TAKO_TM_BASE_URL / TAKO_TM_SERVICE_SECRET 都非空才启用；**没配 = 一个字都不推，
// 行为与今天逐字节一致**。服务 token：HS256 {sub:"tako-platform", typ:"service"}，
// 用 TAKO_JWT_SECRET 签——tm 侧 TM_SERVICE_SECRET / TM_TRUSTED_SECRET 与它同值。
// 脱敏纪律：服务 token 与密钥不进日志。

import (
	"bytes"
	"context"
	"encoding/json"
	"log"
	"net/http"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/golang-jwt/jwt/v5"
)

// tmPushRetryBackoff 与 memoryRetryBackoff 同口径：三档退避后放弃（对账兜底）。
var tmPushRetryBackoff = []time.Duration{time.Minute, 5 * time.Minute, 30 * time.Minute}

// TmPusher 把真源变更推给 tm。
type TmPusher struct {
	base   string
	secret string
	issuer string
	client *http.Client

	mu    sync.Mutex
	queue []tmRetryItem
	stop  chan struct{}
	once  sync.Once
}

type tmRetryItem struct {
	kind    string
	path    string
	body    map[string]interface{}
	attempt int
	nextAt  time.Time
}

var (
	tmPusherMu sync.RWMutex
	tmPusher   *TmPusher
	tmStore    *Store
)

// InitTmPusher 从环境装配全局推送器；没配 = nil（全包 nil-safe）。
// main.go 在 Store 建好后调用一次（对账快照要读真源表）。
func InitTmPusher(store *Store) {
	base := strings.TrimSpace(os.Getenv("TAKO_TM_BASE_URL"))
	secret := strings.TrimSpace(os.Getenv("TAKO_TM_SERVICE_SECRET"))
	tmPusherMu.Lock()
	tmStore = store
	tmPusherMu.Unlock()
	if base == "" || secret == "" {
		log.Printf("tm push: 未配置 TAKO_TM_BASE_URL/TAKO_TM_SERVICE_SECRET，配置推送关闭")
		return
	}
	issuer := strings.TrimSpace(os.Getenv("TAKO_TM_TRUSTED_ISSUER"))
	if issuer == "" {
		issuer = "tako"
	}
	p := &TmPusher{
		base:   strings.TrimRight(base, "/"),
		secret: secret,
		issuer: issuer,
		client: &http.Client{Timeout: 10 * time.Second},
		stop:   make(chan struct{}),
	}
	go p.retryLoop()
	go p.reconcileLoop()
	tmPusherMu.Lock()
	tmPusher = p
	tmPusherMu.Unlock()
	log.Printf("tm push: enabled (base=%s)", base)
}

// TmPusherOf 返回全局推送器（nil = 未启用，调用方跳过）。
func TmPusherOf() *TmPusher {
	tmPusherMu.RLock()
	defer tmPusherMu.RUnlock()
	return tmPusher
}

// signServiceToken 签一张 5 分钟的服务 token。
func (p *TmPusher) signServiceToken() (string, error) {
	now := time.Now()
	claims := jwt.MapClaims{
		"sub": "tako-platform",
		"typ": "service",
		"iss": p.issuer,
		"iat": now.Unix(),
		"exp": now.Add(5 * time.Minute).Unix(),
	}
	return jwt.NewWithClaims(jwt.SigningMethodHS256, claims).SignedString([]byte(p.secret))
}

// push 发一次（失败进重试队列）。slot 路径是 PUT（tm 的路由形状），其余 POST。
func (p *TmPusher) push(kind, path string, body map[string]interface{}) {
	if p == nil {
		return
	}
	method := http.MethodPost
	if strings.Contains(path, "/slots/") {
		method = http.MethodPut
	}
	go func() {
		if err := p.post(kind, path, body, method); err != nil {
			log.Printf("tm push: %s 推送失败（进重试）：%v", kind, err)
			p.enqueue(tmRetryItem{kind: kind, path: path, body: body, attempt: 1, nextAt: time.Now().Add(tmPushRetryBackoff[0])})
		}
	}()
}

func (p *TmPusher) post(kind, path string, body map[string]interface{}, method string) error {
	token, err := p.signServiceToken()
	if err != nil {
		return err
	}
	data, err := json.Marshal(body)
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(context.Background(), method, p.base+path, bytes.NewReader(data))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+token)
	resp, err := p.client.Do(req)
	if err != nil {
		return err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode >= 300 {
		return &tmPushStatusError{Kind: kind, Status: resp.StatusCode}
	}
	return nil
}

type tmPushStatusError struct {
	Kind   string
	Status int
}

func (e *tmPushStatusError) Error() string {
	return strconv.Itoa(e.Status) + " on " + e.Kind
}

func (p *TmPusher) enqueue(item tmRetryItem) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.queue = append(p.queue, item)
}

// retryLoop 每 20 秒扫一次重试队列（1/5/30 分钟三档退避，三次后放弃）。
func (p *TmPusher) retryLoop() {
	t := time.NewTicker(20 * time.Second)
	defer t.Stop()
	for {
		select {
		case <-p.stop:
			return
		case <-t.C:
		}
		p.mu.Lock()
		var rest []tmRetryItem
		now := time.Now()
		for _, item := range p.queue {
			if item.nextAt.After(now) {
				rest = append(rest, item)
				continue
			}
			itemMethod := http.MethodPost
			if strings.Contains(item.path, "/slots/") {
				itemMethod = http.MethodPut
			}
			if err := p.post(item.kind, item.path, item.body, itemMethod); err != nil {
				if item.attempt < len(tmPushRetryBackoff) {
					item.attempt++
					item.nextAt = now.Add(tmPushRetryBackoff[item.attempt-1])
					rest = append(rest, item)
					log.Printf("tm push: %s 第 %d 次重试失败：%v", item.kind, item.attempt, err)
				} else {
					log.Printf("tm push: %s 三次重试后放弃（每小时对账兜底）", item.kind)
				}
				continue
			}
		}
		p.queue = rest
		p.mu.Unlock()
	}
}

// reconcileLoop 每小时全量对账（真源快照重推；tm 侧幂等）。
func (p *TmPusher) reconcileLoop() {
	t := time.NewTicker(time.Hour)
	defer t.Stop()
	for {
		select {
		case <-p.stop:
			return
		case <-t.C:
		}
		snapshot, err := tmReconcileSnapshot(tmStore)
		if err != nil {
			log.Printf("tm push: 对账快照失败：%v", err)
			continue
		}
		if tmStore == nil {
			continue
		}
		if err := p.post("reconcile", "/platform/reconcile", snapshot, http.MethodPost); err != nil {
			log.Printf("tm push: 对账失败（下轮再试）：%v", err)
		}
	}
}

// tmReconcileSnapshot 从真源表读全量快照：组织（tenants）、用户（memberships）、
// 用户三格（model_slot_settings）、组织两格（org_model_slot_settings——doc/109 §5.4
// 落独立表后就是一条 SELECT，与 TmPushOrgSlotsFromTruth 同口径只含
// memory.extract/embedding——agent 组织格不进 tm）。
//
// **完整性铁律**：tm 的 Reconcile 把「快照里没有的活行」当「真源已删」软删——快照缺一类的
// 代价是 tm 把那类副本清空（2026-12-08 活体盘查发现：旧版快照写死 orgSlots 为空数组，
// 每小时对账会把副本组织格全数软删）。所以：表级查询失败 = 不知道真源 = 放弃整轮
// （返回 error，对账循环下小时再试），绝不推半份；单行解封失败 = 真源已知但读不了 =
// 跳过该行（坏密钥本来就用不了，软删后落到实例默认是一致的降级）。
func tmReconcileSnapshot(store *Store) (map[string]interface{}, error) {
	if store == nil {
		return nil, errTmPushNoStore
	}
	orgs := []map[string]interface{}{}
	users := []map[string]interface{}{}
	userSlots := []map[string]interface{}{}
	orgSlots := []map[string]interface{}{}
	// 组织（真源 tenants）。
	type orgRow struct {
		ID   string
		Name string
	}
	var orgRows []orgRow
	if err := store.db.Raw(`SELECT id, name FROM tenants ORDER BY id`).Scan(&orgRows).Error; err != nil {
		return nil, err
	}
	for _, o := range orgRows {
		orgs = append(orgs, map[string]interface{}{"orgId": o.ID, "name": o.Name, "version": 1})
	}
	// 用户（真源 memberships：org、user、role）。
	type memberRow struct {
		TenantID string
		UserID   string
		Role     string
	}
	var memberRows []memberRow
	if err := store.db.Raw(`SELECT tenant_id, user_id, role FROM tenant_members WHERE status = 'active' ORDER BY tenant_id, user_id`).Scan(&memberRows).Error; err != nil {
		return nil, err
	}
	seen := map[string]bool{}
	for _, m := range memberRows {
		key := m.TenantID + "|" + m.UserID
		if seen[key] {
			continue
		}
		seen[key] = true
		users = append(users, map[string]interface{}{
			"orgId": m.TenantID, "userId": m.UserID, "role": m.Role, "version": 1,
		})
	}
	// 用户三格（真源 model_slot_settings；密钥解封）。reasoning_level 是 doc/111 的可选键：
	// 空串不进快照条目（与即时推同口径）。
	type slotRow struct {
		TenantID       string
		UserID         string
		Slot           string
		Ref            string
		BaseURL        string
		Protocol       string
		APIKeySealed   string
		ReasoningLevel string
	}
	var slotRows []slotRow
	if err := store.db.Raw(`SELECT tenant_id, user_id, slot, ref, base_url, protocol, api_key_sealed, reasoning_level
	  FROM model_slot_settings ORDER BY tenant_id, user_id, slot`).Scan(&slotRows).Error; err != nil {
		return nil, err
	}
	for _, s := range slotRows {
		plain, err := unsealSecret(s.APIKeySealed)
		if err != nil {
			log.Printf("tm push: 对账跳过一格（解封失败，不推密钥坏行）：%v", err)
			continue
		}
		entry := map[string]interface{}{
			"orgId": s.TenantID, "userId": s.UserID, "slot": s.Slot,
			"ref": s.Ref, "baseUrl": s.BaseURL, "protocol": s.Protocol,
			"apiKey": plain, "version": 1,
		}
		if s.ReasoningLevel != "" {
			entry["reasoningLevel"] = s.ReasoningLevel
		}
		userSlots = append(userSlots, entry)
	}
	// 组织两格（真源 org_model_slot_settings，一条 SELECT；密钥解封）。与即时推同口径：
	// 只含 memory.extract/embedding——agent 组织格的密钥在 Secrets 池里形状不同，不进 tm。
	// 表级查询失败 = 不知道真源 = 放弃整轮（完整性铁律，绝不推半份）。
	var orgSlotRows []slotRow
	if err := store.db.Raw(`SELECT tenant_id, '' AS user_id, slot, ref, base_url, protocol, api_key_sealed, reasoning_level
	  FROM org_model_slot_settings ORDER BY tenant_id, slot`).Scan(&orgSlotRows).Error; err != nil {
		return nil, err
	}
	for _, s := range orgSlotRows {
		plain, err := unsealSecret(s.APIKeySealed)
		if err != nil {
			log.Printf("tm push: 对账跳过组织格（解封失败，不推密钥坏行；该格会在 tm 侧被软删落实例默认）：%v", err)
			continue
		}
		entry := map[string]interface{}{
			"orgId": s.TenantID, "slot": s.Slot,
			"ref": s.Ref, "baseUrl": s.BaseURL, "protocol": s.Protocol,
			"apiKey": plain, "version": 1,
		}
		if s.ReasoningLevel != "" {
			entry["reasoningLevel"] = s.ReasoningLevel
		}
		orgSlots = append(orgSlots, entry)
	}
	return map[string]interface{}{
		"orgs": orgs, "users": users, "userSlots": userSlots, "orgSlots": orgSlots,
	}, nil
}

var errTmPushNoStore = &tmPushStatusError{Kind: "reconcile", Status: 0}

// ===== 推送触发点（fire-and-forget；nil 推送器 = 无操作）=====

// TmPushSignup 在注册成功后推一人组织 + 用户（C 端组织从这里进 tm，§7.3）。
func TmPushSignup(userID, orgID, orgName, role string) {
	p := TmPusherOf()
	if p == nil {
		return
	}
	p.push("org", "/platform/organizations", map[string]interface{}{"orgId": orgID, "name": orgName, "version": time.Now().UnixNano()})
	p.push("user", "/platform/users", map[string]interface{}{
		"orgId": orgID, "userId": userID, "role": role, "version": time.Now().UnixNano(),
	})
}

// TmPushUserSlot 在用户格保存后推一格。ref/baseURL/protocol/apiKey 是**保存后的真源值**。
// reasoningLevel 是 doc/111 的可选键：空串时键整个不进推送体（旧 tm 收到的字节不变）。
func TmPushUserSlot(orgID, userID, slot, ref, baseURL, protocol, apiKey, reasoningLevel string) {
	p := TmPusherOf()
	if p == nil {
		return
	}
	body := map[string]interface{}{
		"ref": ref, "baseUrl": baseURL, "protocol": protocol, "apiKey": apiKey, "version": time.Now().UnixNano(),
	}
	if reasoningLevel != "" {
		body["reasoningLevel"] = reasoningLevel
	}
	p.push("user_slot", "/platform/users/"+orgID+"/"+userID+"/slots/"+slot, body)
}

// TmPushUserSlotDeleted 在用户格清空后推软删。
func TmPushUserSlotDeleted(orgID, userID, slot string) {
	p := TmPusherOf()
	if p == nil {
		return
	}
	p.push("user_slot", "/platform/users/"+orgID+"/"+userID+"/slots/"+slot, map[string]interface{}{
		"ref": "", "baseUrl": "", "protocol": "openai", "apiKey": "", "deleted": true, "version": time.Now().UnixNano(),
	})
}

// TmPushOrgSlot 在组织格（runtime-config 的 memoryExtract / embedding / agent）变化后推。
// reasoningLevel 同 TmPushUserSlot：空串不进推送体。
func TmPushOrgSlot(orgID, slot, ref, baseURL, protocol, apiKey, reasoningLevel string) {
	p := TmPusherOf()
	if p == nil {
		return
	}
	body := map[string]interface{}{
		"ref": ref, "baseUrl": baseURL, "protocol": protocol, "apiKey": apiKey, "version": time.Now().UnixNano(),
	}
	if reasoningLevel != "" {
		body["reasoningLevel"] = reasoningLevel
	}
	p.push("org_slot", "/platform/orgs/"+orgID+"/slots/"+slot, body)
}

// TmPushOrgSlotDeleted 在组织格被清空（PUT 给 null）后推软删——tm 侧 tm_org_slots
// 有 deleted 列，与用户格 TmPushUserSlotDeleted 同款。不推的话副本要留着旧格
// 直到每小时对账才软删（清空也是「改」，也该立刻生效）。
func TmPushOrgSlotDeleted(orgID, slot string) {
	p := TmPusherOf()
	if p == nil {
		return
	}
	p.push("org_slot", "/platform/orgs/"+orgID+"/slots/"+slot, map[string]interface{}{
		"ref": "", "baseUrl": "", "protocol": "openai", "apiKey": "", "deleted": true, "version": time.Now().UnixNano(),
	})
}

// ===== 真源重读推送（钩子用；保存成功后从真源表重读，密钥解封）=====

// TmPushUserSlotFromTruth 从真源表重读一格并推送（保存成功后调用）。
// 格被并发改动时推的是最新值——推净（idempotent）语义下没问题。
func TmPushUserSlotFromTruth(store *Store, orgID, userID, slot string) {
	p := TmPusherOf()
	if p == nil || store == nil {
		return
	}
	var row struct {
		Ref            string
		BaseURL        string
		Protocol       string
		APIKeySealed   string
		ReasoningLevel string
	}
	if err := store.db.Raw(
		`SELECT ref, base_url, protocol, api_key_sealed, reasoning_level FROM model_slot_settings
		  WHERE tenant_id = ? AND user_id = ? AND slot = ?`, orgID, userID, slot,
	).Scan(&row).Error; err != nil || row.Ref == "" {
		return // 行没了/读失败：跳过（对账兜底）
	}
	plain, err := unsealSecret(row.APIKeySealed)
	if err != nil {
		return
	}
	TmPushUserSlot(orgID, userID, slot, row.Ref, row.BaseURL, row.Protocol, plain, row.ReasoningLevel)
}

// 推送挂点（施工包 M9／D4）：putRuntimeConfig 保存成功后经这两个变量推 tm。
// 包级变量是为了测试能 stub 观察「改一格 → 推送被调用」（变异验证：撤掉挂点 → 红）。
// 生产就是这两个函数；推送器没装配（TAKO_TM_* 空）时它们是 no-op。
var (
	tmPushOrgSlotsFromTruthHook = TmPushOrgSlotsFromTruth
	tmPushOrgSlotDeletedHook    = TmPushOrgSlotDeleted
)

// TmPushOrgSlotsFromTruth 从组织格真源表重读两格并推送（putRuntimeConfig 保存成功后
// 调用，D4 的即时推挂点；agent 格 = ModelRef + Secrets 同源的实例默认语义，
// 这里只推 memoryExtract 与 embedding 两格——agent 组织格的密钥在 Secrets 池里，形状不同，不推）。
//
// 真源是 org_model_slot_settings（doc/109 §5.4）：一条 SELECT，不再「解析 JSON + 解封」两步。
// 清空的格不在这里推（行没了不知道它存在过）——putRuntimeConfig 对给 null 的格
// 单独推 TmPushOrgSlotDeleted。
func TmPushOrgSlotsFromTruth(store *Store, orgID string) {
	p := TmPusherOf()
	if p == nil || store == nil {
		return
	}
	rows, err := store.ListOrgModelSlots(context.Background(), orgID)
	if err != nil {
		return
	}
	for _, row := range rows {
		if row.Ref == "" {
			continue
		}
		plain, err := unsealSecret(row.APIKeySealed)
		if err != nil {
			continue
		}
		TmPushOrgSlot(orgID, row.Slot, row.Ref, row.BaseURL, row.Protocol, plain, row.ReasoningLevel)
	}
}
