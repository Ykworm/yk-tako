package runengine

// CSRF 补强（施工包 auth-cookie-session §3「已拍定的设计选择」表）：
// HttpOnly Cookie 上线后，浏览器对站内请求自动带 cookie，防跨站写请求只剩两层——
// SameSite=Lax 与 Origin 校验。Lax 只拦「跨站」的 POST，拦不住**同站不同端口**：
// localhost:9999 上开的一个恶意页对 http://127.0.0.1:8943 发 POST 属于 same-site，
// Lax 放行、cookie 照带。现代浏览器对不安全方法（POST/PATCH/PUT/DELETE）恒发 Origin
// 头，且浏览器不许 JS 伪造它——所以这里比对 Origin 与请求的 authority：
// 带了 Origin 且不一致 → 403 111106；没带 Origin 的客户端（curl、原生 App、EventSource
// 的 GET）不受影响。GET/HEAD/OPTIONS 不校验：Lax 下跨站 GET 本就不带 cookie，
// 且 SSE/媒体读全是 GET，拦了会误伤。

import (
	"net/http"
	"net/url"
	"strings"

	"github.com/gin-gonic/gin"
)

func originGuard() gin.HandlerFunc {
	return func(c *gin.Context) {
		switch c.Request.Method {
		case http.MethodPost, http.MethodPatch, http.MethodPut, http.MethodDelete:
		default:
			c.Next()
			return
		}
		origin := strings.TrimSpace(c.GetHeader("Origin"))
		if origin == "" {
			c.Next()
			return
		}
		u, err := url.Parse(origin)
		if err != nil || u.Host == "" {
			// "null"（沙箱 iframe）与解析不出的东西一律不信任。
			writeEnvelope(c, http.StatusForbidden, codeOriginUntrusted, "请求来源不被信任", nil)
			c.Abort()
			return
		}
		if !sameAuthority(u, c.Request.Host, c.GetHeader("X-Forwarded-Proto")) {
			writeEnvelope(c, http.StatusForbidden, codeOriginUntrusted, "请求来源不被信任", nil)
			c.Abort()
			return
		}
		c.Next()
	}
}

// sameAuthority 比 hostname + 生效端口（缺省端口按各自 scheme 补齐）。
// **不直接比 scheme 字符串**：引擎在 TLS 终止代理后面收到的是 http 请求，浏览器 Origin
// 却是 https——这时按 X-Forwarded-Proto 判定请求侧的缺省端口；直连场景（本机开发、
// curl 实跑）没有这个头，按 http 处理。效果：
//   - http://localhost:5173 打 localhost:5173（Vite 代理对象形式 changeOrigin:false，
//     浏览器 Host 原样透传）→ 同 → 放行；**字符串简写形式不行**——Vite 会硬编码
//     changeOrigin:true 把 Host 改写成引擎地址，本守卫必判 403（2026-12-03 浏览器
//     走查实测踩中，vite.config.ts 已改对象形式）；
//   - http://localhost:9999 打 127.0.0.1:8943 → 不同（这正是要挡的 same-site 跨站）；
//   - https://example.com（443 缺省）打 TLS 代理后的引擎（XFP=https，Host 无端口）→ 同。
func sameAuthority(origin *url.URL, requestHost, forwardedProto string) bool {
	oh, op := origin.Hostname(), origin.Port()
	if op == "" {
		op = defaultPort(origin.Scheme)
	}
	th, tp := splitAuthority(requestHost)
	if tp == "" {
		tp = defaultPort(forwardedProto)
		if tp == "" {
			tp = defaultPort("http")
		}
	}
	return strings.EqualFold(oh, th) && op == tp
}

func splitAuthority(host string) (name, port string) {
	name = host
	if i := strings.LastIndexByte(host, ':'); i >= 0 && !strings.Contains(host[i:], "]") {
		name, port = host[:i], host[i+1:]
	}
	return strings.Trim(name, "[]"), port
}

func defaultPort(scheme string) string {
	switch strings.ToLower(scheme) {
	case "https", "wss":
		return "443"
	case "http", "ws":
		return "80"
	}
	return ""
}
