package runengine

import (
	"context"
	"log"
	"net/http"
	"strings"

	"github.com/gin-gonic/gin"
)

// ensureMcpConn 按「配置没变就复用、变了就换、失败不缓存」维护连接。失败不缓存：诊断端点
// 每次 curl 都重试拉起——command 修好后下一发 curl 自愈，不用重启引擎。
// 临时语义：连接跟引擎进程同生命周期；A3 起 run 走自己的连接，端点这套只服务诊断面。
func (s *Server) ensureMcpConn(name string, sc McpServerConfig, root string) (*McpServerConn, error) {
	connect := s.mcpConnect
	if connect == nil {
		connect = connectMcpServer
	}
	s.mcpMu.Lock()
	defer s.mcpMu.Unlock()
	if s.mcpConns == nil {
		s.mcpConns = map[string]*McpServerConn{}
	}
	// 缓存键含围栏根：同一份配置在两个租户下围栏根不同 → 必须各连一次。
	if cur := s.mcpConns[name]; cur != nil && mcpConfEqual(cur.Conf, sc) && cur.Root == root {
		return cur, nil
	}
	conn, err := connect(context.Background(), name, sc, root)
	if err != nil {
		return nil, err
	}
	if cur := s.mcpConns[name]; cur != nil {
		_ = cur.Session.Close()
	}
	s.mcpConns[name] = conn
	return conn, nil
}

func (s *Server) getMcpStatus(c *gin.Context) {
	p, ok := PrincipalFrom(c)
	if !ok {
		WriteEnvelope(c, http.StatusUnauthorized, codeMissingToken, "请先登录", nil)
		return
	}
	cfg, _, err := s.store.RuntimeConfigRecord(c.Request.Context(), p.TenantID)
	if err != nil {
		InternalError(c, err)
		return
	}
	secrets, err := UnsealSecretMap(cfg.Secrets)
	if err != nil {
		log.Printf("mcp-status unseal tenant=%s: %v", p.TenantID, err)
		InternalError(c, err)
		return
	}
	sys, lerr := loadMcpConfig(s.mcpConfPath)
	if lerr != nil {
		log.Printf("mcp-status system: %v", lerr)
		sys = McpConfig{}
	}
	tenantServers, merr := materializeServers(cfg.McpServers, secrets)
	if merr != nil {
		WriteEnvelope(c, http.StatusBadRequest, codeMcpIllegal, merr.Error(), nil)
		return
	}
	connect := s.mcpConnect
	if connect == nil {
		connect = connectMcpServer
	}
	type item struct {
		Name   string   `json:"name"`
		State  string   `json:"state"`
		Tools  []string `json:"tools"`
		Reason string   `json:"reason,omitempty"`
	}
	data := struct {
		System []item `json:"system"`
		Custom []item `json:"custom"`
	}{System: []item{}, Custom: []item{}}
	tenantRoot := TenantStorageRoot(s.mediaRoot, p.TenantID)
	for _, srv := range mergeServers(sys.McpServers, tenantServers) {
		it := item{Name: srv.name, Tools: []string{}}
		if strings.TrimSpace(srv.conf.Command) == "" {
			it.State = "disabled"
		} else if conn, cerr := connect(c.Request.Context(), srv.name, srv.conf, mcpFenceRoot(srv, tenantRoot)); cerr != nil {
			if srv.custom {
				it.State = "failed"
			} else {
				it.State = "degraded"
			}
			it.Reason = cerr.Error()
		} else {
			it.State = "connected"
			it.Tools = append([]string{}, conn.ToolNames...)
			if conn.Session != nil {
				_ = conn.Session.Close()
			}
		}
		if srv.custom {
			data.Custom = append(data.Custom, it)
		} else {
			data.System = append(data.System, it)
		}
	}
	WriteEnvelope(c, http.StatusOK, codeOK, "", data)
}

func (s *Server) getMcpServers(c *gin.Context) {
	cfg, err := loadMcpConfig(s.mcpConfPath)
	if err != nil {
		WriteEnvelope(c, http.StatusBadRequest, codeBadMcpConf, "MCP 配置读不出来", gin.H{"reason": err.Error()})
		return
	}
	names := sortedServerNames(cfg)
	type mcpServerStatus struct {
		Name    string   `json:"name"`
		Command string   `json:"command"`
		State   string   `json:"state"`
		Tools   []string `json:"tools"`
		Reason  string   `json:"reason,omitempty"`
	}
	type mcpServersResponse struct {
		Servers []mcpServerStatus `json:"servers"`
		Count   int               `json:"count"`
	}
	resp := mcpServersResponse{Servers: make([]mcpServerStatus, 0, len(names)), Count: len(names)}
	for _, name := range names {
		sc := cfg.McpServers[name]
		status := mcpServerStatus{Name: name, Command: sc.Command, Tools: []string{}}
		// 这是**系统** mcp.json 的状态端点 → 平台自己配的 server → 不围栏（root 空）。
		conn, err := s.ensureMcpConn(name, sc, "")
		if err != nil {
			status.State = "failed"
			status.Reason = err.Error()
		} else {
			status.State = "connected"
			status.Tools = append([]string{}, conn.ToolNames...)
		}
		resp.Servers = append(resp.Servers, status)
	}
	WriteEnvelope(c, http.StatusOK, codeOK, "", resp)
}
