package tenant

import (
	"errors"
	"log"
	"net/http"
	"time"

	"github.com/gin-gonic/gin"
	"golang.org/x/crypto/bcrypt"
	"gorm.io/gorm"

	"yk-tako-eino/internal/runengine"
)

type memberItem struct {
	UserID string `json:"userId"`
	Email  string `json:"email"`
	Role   string `json:"role"`
	Status string `json:"status"`
}

type membersData struct {
	Members []memberItem `json:"members"`
}

type memberData struct {
	Member memberItem `json:"member"`
}

type tenantAdminItem struct {
	ID        string    `json:"id"`
	Kind      string    `json:"kind"`
	Name      string    `json:"name"`
	Status    string    `json:"status"`
	Plan      string    `json:"plan"`
	CreatedAt time.Time `json:"createdAt"`
}

type userAdminItem struct {
	ID          string    `json:"id"`
	Email       string    `json:"email"`
	SystemAdmin bool      `json:"systemAdmin"`
	Disabled    bool      `json:"disabled"`
	CreatedAt   time.Time `json:"createdAt"`
}

type auditItem struct {
	ID          string    `json:"id"`
	TenantID    string    `json:"tenantId"`
	ActorUserID string    `json:"actorUserId"`
	ActorRole   string    `json:"actorRole"`
	Action      string    `json:"action"`
	TargetType  string    `json:"targetType"`
	TargetID    string    `json:"targetId"`
	Outcome     string    `json:"outcome"`
	Details     string    `json:"details"`
	CreatedAt   time.Time `json:"createdAt"`
}

type auditData struct {
	Rows []auditItem `json:"rows"`
}

func toMemberItem(row runengine.MemberRow) memberItem {
	return memberItem{UserID: row.UserID, Email: row.Email, Role: row.Role, Status: row.Status}
}

// fail 与内核 (*Auth).fail 逐字相同：有 err 就记一行日志（不进响应），再写信封。
func fail(c *gin.Context, status, code int, message string, err error) {
	if err != nil {
		log.Printf("%s %s: %v", c.Request.Method, c.Request.URL.Path, err)
	}
	runengine.WriteEnvelope(c, status, code, message, nil)
}

// RegisterMembers 注册租户组上的 7 条身份路由。viewer / owner / admin 由内核递进来，
// 分别是 RequireTenantRole 的三个门槛（审计是 admin，不是 owner）。
func (a *API) RegisterMembers(g gin.IRouter, viewer, owner, admin gin.HandlerFunc) {
	g.GET("/members", viewer, a.listMembers)
	g.POST("/members", owner, a.addMember)
	g.PUT("/members/:user_id", owner, a.updateMember)
	g.DELETE("/members/:user_id", owner, a.removeMember)
	g.POST("/leave", viewer, a.leaveTenant)
	g.POST("/transfer-owner", owner, a.transferOwner)
	g.GET("/audit-log", admin, a.tenantAudit)
}

// RegisterSystemAdmin 注册平台管理员 6 条。调用方的组上已经挂了登录与系统管理员校验。
func (a *API) RegisterSystemAdmin(g gin.IRouter) {
	g.GET("/tenants", a.listAdminTenants)
	g.GET("/users", a.listAdminUsers)
	g.POST("/users", a.createAdminUser)
	g.POST("/promote", a.promoteAdmin)
	g.POST("/revoke", a.revokeAdmin)
	g.GET("/audit-log", a.systemAudit)
}

func (a *API) listMembers(c *gin.Context) {
	rows, err := a.store.ListMembers(c.Request.Context(), c.Param("id"))
	if err != nil {
		fail(c, http.StatusInternalServerError, runengine.CodeInternal, "服务暂时不可用，请再试一次", err)
		return
	}
	items := make([]memberItem, 0, len(rows))
	for _, row := range rows {
		items = append(items, toMemberItem(row))
	}
	runengine.WriteEnvelope(c, http.StatusOK, runengine.CodeOK, "", membersData{Members: items})
}

func (a *API) addMember(c *gin.Context) {
	p, _ := runengine.PrincipalFrom(c)
	var req struct {
		Email string `json:"email"`
		Role  string `json:"role"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		runengine.WriteEnvelope(c, http.StatusBadRequest, runengine.CodeBadJSON, "请求格式不对", nil)
		return
	}
	email, ok := runengine.NormalizeEmail(req.Email)
	if !ok {
		runengine.WriteEnvelope(c, http.StatusBadRequest, runengine.CodeBadInput, "邮箱或密码不符合要求", nil)
		return
	}
	row, err := a.store.AddMemberByEmail(c.Request.Context(), c.Param("id"), email, req.Role, p)
	if err != nil {
		a.writeMemberErr(c, err)
		return
	}
	runengine.WriteEnvelope(c, http.StatusCreated, runengine.CodeOK, "", memberData{Member: toMemberItem(row)})
}

func (a *API) updateMember(c *gin.Context) {
	p, _ := runengine.PrincipalFrom(c)
	var req struct {
		Role string `json:"role"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		runengine.WriteEnvelope(c, http.StatusBadRequest, runengine.CodeBadJSON, "请求格式不对", nil)
		return
	}
	row, err := a.store.UpdateMemberRole(c.Request.Context(), c.Param("id"), c.Param("user_id"), req.Role, p)
	if err != nil {
		a.writeMemberErr(c, err)
		return
	}
	runengine.WriteEnvelope(c, http.StatusOK, runengine.CodeOK, "", memberData{Member: toMemberItem(row)})
}

func (a *API) removeMember(c *gin.Context) {
	p, _ := runengine.PrincipalFrom(c)
	err := a.store.RemoveMember(c.Request.Context(), c.Param("id"), c.Param("user_id"), p)
	if err != nil {
		a.writeMemberErr(c, err)
		return
	}
	runengine.WriteEnvelope(c, http.StatusOK, runengine.CodeOK, "", map[string]bool{"removed": true})
}

func (a *API) leaveTenant(c *gin.Context) {
	p, _ := runengine.PrincipalFrom(c)
	err := a.store.LeaveTenant(c.Request.Context(), c.Param("id"), p.UserID, p)
	if err != nil {
		a.writeMemberErr(c, err)
		return
	}
	runengine.WriteEnvelope(c, http.StatusOK, runengine.CodeOK, "", map[string]bool{"left": true})
}

func (a *API) transferOwner(c *gin.Context) {
	p, _ := runengine.PrincipalFrom(c)
	var req struct {
		UserID string `json:"userId"`
	}
	if err := c.ShouldBindJSON(&req); err != nil || req.UserID == "" {
		runengine.WriteEnvelope(c, http.StatusBadRequest, runengine.CodeBadJSON, "请求格式不对", nil)
		return
	}
	err := a.store.TransferOwner(c.Request.Context(), c.Param("id"), req.UserID, p)
	if err != nil {
		a.writeMemberErr(c, err)
		return
	}
	runengine.WriteEnvelope(c, http.StatusOK, runengine.CodeOK, "", map[string]string{"owner": req.UserID})
}

func (a *API) writeMemberErr(c *gin.Context, err error) {
	switch {
	case errors.Is(err, runengine.ErrBadRole):
		runengine.WriteEnvelope(c, http.StatusBadRequest, runengine.CodeBadInput, "邮箱或密码不符合要求", nil)
	case errors.Is(err, runengine.ErrAlreadyMember), errors.Is(err, runengine.ErrEmailTaken):
		runengine.WriteEnvelope(c, http.StatusConflict, runengine.CodeEmailTaken, "这个邮箱已经注册", nil)
	case errors.Is(err, runengine.ErrLastOwner):
		runengine.WriteEnvelope(c, http.StatusConflict, runengine.CodeLastOwner, "至少要留一个所有者", nil)
	case errors.Is(err, runengine.ErrNotMember):
		runengine.WriteEnvelope(c, http.StatusNotFound, runengine.CodeNotMember, "你不是这个工作区的成员", nil)
	default:
		fail(c, http.StatusInternalServerError, runengine.CodeInternal, "服务暂时不可用，请再试一次", err)
	}
}

func (a *API) listAdminTenants(c *gin.Context) {
	rows, err := a.store.ListAllTenants(c.Request.Context())
	if err != nil {
		fail(c, http.StatusInternalServerError, runengine.CodeInternal, "服务暂时不可用，请再试一次", err)
		return
	}
	items := make([]tenantAdminItem, 0, len(rows))
	for _, row := range rows {
		items = append(items, tenantAdminItem{ID: row.ID, Kind: row.Kind, Name: row.Name, Status: row.Status, Plan: row.Plan, CreatedAt: row.CreatedAt})
	}
	runengine.WriteEnvelope(c, http.StatusOK, runengine.CodeOK, "", struct {
		Tenants []tenantAdminItem `json:"tenants"`
	}{Tenants: items})
}

func (a *API) listAdminUsers(c *gin.Context) {
	rows, err := a.store.ListUsers(c.Request.Context())
	if err != nil {
		fail(c, http.StatusInternalServerError, runengine.CodeInternal, "服务暂时不可用，请再试一次", err)
		return
	}
	items := make([]userAdminItem, 0, len(rows))
	for _, row := range rows {
		items = append(items, userAdminItem{ID: row.ID, Email: row.Email, SystemAdmin: row.IsSystemAdmin, Disabled: row.Disabled, CreatedAt: row.CreatedAt})
	}
	runengine.WriteEnvelope(c, http.StatusOK, runengine.CodeOK, "", struct {
		Users []userAdminItem `json:"users"`
	}{Users: items})
}

func (a *API) createAdminUser(c *gin.Context) {
	var req struct {
		Email    string `json:"email"`
		Password string `json:"password"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		runengine.WriteEnvelope(c, http.StatusBadRequest, runengine.CodeBadJSON, "请求格式不对", nil)
		return
	}
	email, ok := runengine.NormalizeEmail(req.Email)
	if !ok || len([]rune(req.Password)) < 8 {
		runengine.WriteEnvelope(c, http.StatusBadRequest, runengine.CodeBadInput, "邮箱或密码不符合要求", nil)
		return
	}
	hash, err := bcrypt.GenerateFromPassword([]byte(req.Password), bcrypt.DefaultCost)
	if err != nil {
		fail(c, http.StatusInternalServerError, runengine.CodeInternal, "服务暂时不可用，请再试一次", err)
		return
	}
	user, ten, member, err := a.store.Signup(c.Request.Context(), email, string(hash))
	if errors.Is(err, runengine.ErrEmailTaken) {
		runengine.WriteEnvelope(c, http.StatusConflict, runengine.CodeEmailTaken, "这个邮箱已经注册", nil)
		return
	}
	if err != nil {
		fail(c, http.StatusInternalServerError, runengine.CodeInternal, "服务暂时不可用，请再试一次", err)
		return
	}
	runengine.WriteEnvelope(c, http.StatusCreated, runengine.CodeOK, "", struct {
		User   runengine.UserBody   `json:"user"`
		Tenant runengine.TenantBody `json:"tenant"`
		Member runengine.MemberBody `json:"membership"`
	}{
		User:   runengine.UserBody{ID: user.ID, Email: user.Email},
		Tenant: runengine.TenantBody{ID: ten.ID, Kind: ten.Kind, Name: ten.Name},
		Member: runengine.MemberBody{TenantID: member.TenantID, Role: member.Role},
	})
}

func (a *API) promoteAdmin(c *gin.Context) {
	a.setAdminFlag(c, true)
}

func (a *API) revokeAdmin(c *gin.Context) {
	a.setAdminFlag(c, false)
}

func (a *API) setAdminFlag(c *gin.Context, on bool) {
	p, _ := runengine.PrincipalFrom(c)
	var req struct {
		UserID string `json:"userId"`
		Email  string `json:"email"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		runengine.WriteEnvelope(c, http.StatusBadRequest, runengine.CodeBadJSON, "请求格式不对", nil)
		return
	}
	userID := req.UserID
	if userID == "" {
		email, ok := runengine.NormalizeEmail(req.Email)
		if !ok {
			runengine.WriteEnvelope(c, http.StatusBadRequest, runengine.CodeBadJSON, "请求格式不对", nil)
			return
		}
		user, err := a.store.GetUserByEmail(c.Request.Context(), email)
		if errors.Is(err, gorm.ErrRecordNotFound) {
			runengine.WriteEnvelope(c, http.StatusNotFound, runengine.CodeNotMember, "你不是这个工作区的成员", nil)
			return
		}
		if err != nil {
			fail(c, http.StatusInternalServerError, runengine.CodeInternal, "服务暂时不可用，请再试一次", err)
			return
		}
		userID = user.ID
	}
	err := a.store.SetSystemAdmin(c.Request.Context(), userID, on, p)
	switch {
	case errors.Is(err, runengine.ErrLastAdmin):
		runengine.WriteEnvelope(c, http.StatusConflict, runengine.CodeLastAdmin, "至少要留一个平台管理员", nil)
	case err != nil:
		fail(c, http.StatusInternalServerError, runengine.CodeInternal, "服务暂时不可用，请再试一次", err)
	default:
		runengine.WriteEnvelope(c, http.StatusOK, runengine.CodeOK, "", struct {
			UserID string `json:"userId"`
			Admin  bool   `json:"systemAdmin"`
		}{UserID: userID, Admin: on})
	}
}

func (a *API) tenantAudit(c *gin.Context) {
	rows, err := a.store.ListAudit(c.Request.Context(), c.Param("id"), false, 50)
	if err != nil {
		fail(c, http.StatusInternalServerError, runengine.CodeInternal, "服务暂时不可用，请再试一次", err)
		return
	}
	runengine.WriteEnvelope(c, http.StatusOK, runengine.CodeOK, "", auditData{Rows: toAuditItems(rows)})
}

func (a *API) systemAudit(c *gin.Context) {
	rows, err := a.store.ListAudit(c.Request.Context(), "", true, 50)
	if err != nil {
		fail(c, http.StatusInternalServerError, runengine.CodeInternal, "服务暂时不可用，请再试一次", err)
		return
	}
	runengine.WriteEnvelope(c, http.StatusOK, runengine.CodeOK, "", auditData{Rows: toAuditItems(rows)})
}

func toAuditItems(rows []runengine.AuditLog) []auditItem {
	items := make([]auditItem, 0, len(rows))
	for _, row := range rows {
		items = append(items, auditItem{
			ID: row.ID, TenantID: row.TenantID, ActorUserID: row.ActorUserID, ActorRole: row.ActorRole,
			Action: row.Action, TargetType: row.TargetType, TargetID: row.TargetID,
			Outcome: row.Outcome, Details: row.Details, CreatedAt: row.CreatedAt,
		})
	}
	return items
}
