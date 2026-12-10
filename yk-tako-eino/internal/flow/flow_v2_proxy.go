package flow

// Driver 内的 call 级 HTTP/1.1 模型代理。子代理只持票；厂商 URL、密钥和 HTTP 客户端
// 都由 Driver 侧注入。代理不运行 Agent loop，也不持久化任何 prompt/响应正文。

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
	"unicode/utf8"

	"yk-tako-eino/internal/flowdriver"
	"yk-tako-eino/internal/runengine"
)

const (
	flowV2ProxyMaxRequestBytes = 64 << 20
	flowV2ProxyMaxJSONBytes    = 64 << 20

	// 通用出站路径（95-flow-net-hitl §4.7）：与模型 relay 同一 socket，按路径区分。
	flowNetSearchPath = "/v1/net/search"
	flowNetFetchPath  = "/v1/net/fetch"

	// 通用出站请求体上限：query ≤ 128 rune / url ≤ 8192 字符，4 KiB 原文足够。
	flowNetMaxRequestBytes = 4 << 10
)

type FlowTicketIdentity struct {
	TenantID    string `json:"tenantId"`
	CallID      string `json:"callId"`
	ExecutionID string `json:"executionId"`
	PGID        int    `json:"pgid"`
	Nonce       string `json:"nonce"`
	ProbeSecret string `json:"probeSecret,omitempty"`
}

type FlowTicketIssuer struct {
	secret []byte
}

func NewFlowTicketIssuer() (*FlowTicketIssuer, error) {
	secret := make([]byte, 32)
	if _, err := rand.Read(secret); err != nil {
		return nil, err
	}
	return &FlowTicketIssuer{secret: secret}, nil
}

func (i *FlowTicketIssuer) Issue(identity FlowTicketIdentity) (string, error) {
	if identity.TenantID == "" || identity.CallID == "" || identity.ExecutionID == "" || identity.PGID <= 0 || identity.Nonce == "" {
		return "", errors.New("incomplete ticket identity")
	}
	payload, err := json.Marshal(identity)
	if err != nil {
		return "", err
	}
	encoded := base64.RawURLEncoding.EncodeToString(payload)
	mac := hmac.New(sha256.New, i.secret)
	_, _ = mac.Write([]byte(encoded))
	return "v1." + encoded + "." + base64.RawURLEncoding.EncodeToString(mac.Sum(nil)), nil
}

func (i *FlowTicketIssuer) Verify(ticket string) (FlowTicketIdentity, error) {
	var identity FlowTicketIdentity
	parts := strings.Split(ticket, ".")
	if len(parts) != 3 || parts[0] != "v1" {
		return identity, errors.New("invalid ticket")
	}
	mac := hmac.New(sha256.New, i.secret)
	_, _ = mac.Write([]byte(parts[1]))
	want := mac.Sum(nil)
	got, err := base64.RawURLEncoding.Strict().DecodeString(parts[2])
	if err != nil || !hmac.Equal(want, got) {
		return identity, errors.New("ticket signature mismatch")
	}
	payload, err := base64.RawURLEncoding.Strict().DecodeString(parts[1])
	if err != nil {
		return identity, errors.New("invalid ticket payload")
	}
	if err := flowV2DecodeStrictObject(payload, &identity); err != nil {
		return identity, err
	}
	if identity.TenantID == "" || identity.CallID == "" || identity.ExecutionID == "" || identity.PGID <= 0 || identity.Nonce == "" {
		return identity, errors.New("incomplete ticket identity")
	}
	return identity, nil
}

// FlowModelRouteConfig 由 Driver 解封后构造，绝不来自子代理请求。
type FlowModelRouteConfig struct {
	TenantID    string
	CallID      string
	ExecutionID string
	SessionID   string // flow_runs.source_session_id：审批记忆与审批行的 session 键
	FlowID      string // flow_runs.id：审批行与 SSE 事件要带
	AgentName   string // call 的子代理名：审批卡与 SSE 事件要带
	Protocol    string // openai / anthropic
	Model       string
	// Vendor 是生效模型 ref 斜杠前的厂商 id（web_search/web_fetch 的选择器键）。
	Vendor           string
	NetPolicy        string // full / autonomous / ask_each（flow_runs.net_policy）
	OutputSchema     json.RawMessage
	UpstreamBase     *url.URL
	Upstream         func(*http.Request) (*http.Response, error)
	AuthorizeRound   func(context.Context, string) error // 查 PG 日额度并确认 call/lease 仍有效
	NetGate          *FlowNetGate                        // 通用出站的放行判定（95-flow-net-hitl）；nil = 出站一律拒绝
	// NetAPIKey 是通用出站（web_search／web_fetch）用的厂商钥。Driver 出生 env
	// 故意不带 *_API_KEY，出站不能靠 os.Getenv；由 Resolve 从租户密封 secrets 解封写入。
	// 不进子代理 env、不进日志、不进错误文案。
	// doc/111 M5 起它与 LLM 厂商解耦：租户网络工具配置 > DEEPSEEK_WEB_API_KEY >
	// 旧层（vendor == deepseek 的槽位钥）——同一条解析链（ResolveWebToolKey）。
	NetAPIKey        string
	// NetBaseURL 是租户网络工具配置给的自定义地址（只随租户层命中而来）。空 = 既有默认。
	NetBaseURL       string
	ReceiptSigner    FlowReceiptSigner
	ReceiptIngester  FlowReceiptIngester
	ExecutionRoot    string
	CallRoot         string
	ProxyAliasRoot   string
	OnError          func(error)
	OnReceiptSpooled func(FlowModelUsageReceipt) error
}

// response_format 的注入档位（95-flow-net-hitl §4.6）：rfAlways = output_schema 非空时
// 每轮注入；rfNoTools = 厂商拒绝与 tools 并传后只在无工具轮注入（回退档）；
// rfOff = 注入彻底关闭（只剩剥围栏兜底）。档位只降不升，挂在 route 上。
const (
	rfAlways = iota
	rfNoTools
	rfOff
)

type FlowCallProxy interface {
	http.Handler
	// BindProcessGroup 在真实 Start() 成功后调用；首连接再以 peer PID 核对组成员身份。
	BindProcessGroup(int) error
	Path() string
	Revoke() error
	Close() error
}

type FlowCallProxyFactory func(FlowModelRouteConfig) (FlowCallProxy, error)

type flowV2ProxyRoute struct {
	config FlowModelRouteConfig
	ticket string

	mu       sync.Mutex
	pgid     int
	boundPID int
	rounds   int
	revoked  bool
	closed   bool
	ctx      context.Context
	cancel   context.CancelFunc
	rfMode     int
	rfResponse bool
}

// FlowHTTPModelProxy 一个 call 一个 Unix socket，生命周期由 Driver 持有。
type FlowHTTPModelProxy struct {
	path       string
	aliasPath  string
	ownedAlias bool
	listener   net.Listener
	server     *http.Server
	route      *flowV2ProxyRoute
	closeOnce  sync.Once
}

func NewFlowHTTPModelProxy(socketPath string, config FlowModelRouteConfig, ticket string) (*FlowHTTPModelProxy, error) {
	if config.CallID == "" || config.ExecutionID == "" || config.TenantID == "" || config.Model == "" {
		return nil, errors.New("incomplete model route")
	}
	if config.Protocol != "openai" && config.Protocol != "anthropic" {
		return nil, errors.New("unsupported model protocol")
	}
	if config.Upstream == nil || config.UpstreamBase == nil || config.UpstreamBase.Scheme != "https" && config.UpstreamBase.Scheme != "http" {
		return nil, errors.New("missing trusted upstream")
	}
	if config.ReceiptSigner == nil || config.ReceiptIngester == nil || config.ExecutionRoot == "" || config.CallRoot == "" {
		return nil, errors.New("missing receipt accounting or call root")
	}
	if _, err := canonicalExistingDir(config.ExecutionRoot); err != nil {
		return nil, fmt.Errorf("resolve receipt spool root: %w", err)
	}
	socketPath, aliasPath, ownedAlias, err := prepareFlowProxySocketPath(socketPath, config.CallRoot, config.ProxyAliasRoot)
	if err != nil {
		return nil, err
	}
	cleanupAlias := func() {
		if ownedAlias {
			_ = os.Remove(aliasPath)
		}
	}
	if err := os.MkdirAll(config.CallRoot, 0o700); err != nil {
		cleanupAlias()
		return nil, err
	}
	if info, err := os.Lstat(socketPath); err == nil {
		if info.Mode()&os.ModeSocket == 0 {
			cleanupAlias()
			return nil, errors.New("refusing to replace non-socket model path")
		}
		if err := os.Remove(socketPath); err != nil {
			cleanupAlias()
			return nil, err
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		cleanupAlias()
		return nil, err
	}
	listener, err := net.Listen("unix", socketPath)
	if err != nil {
		cleanupAlias()
		return nil, err
	}
	if err := os.Chmod(socketPath, 0o600); err != nil {
		listener.Close()
		os.Remove(socketPath)
		cleanupAlias()
		return nil, err
	}
	routeCtx, cancel := context.WithCancel(context.Background())
	// response_format 注入开关（95-flow-net-hitl §4.6）：output_schema 非空且协议是 OpenAI
	// 才开；Anthropic 没有这个参数，围栏剥离兜底照常生效。
	rfResponse := config.Protocol == "openai" && len(config.OutputSchema) > 0 && string(config.OutputSchema) != "null"
	proxy := &FlowHTTPModelProxy{path: socketPath, aliasPath: aliasPath, ownedAlias: ownedAlias, listener: listener,
		route: &flowV2ProxyRoute{config: config, ticket: ticket, ctx: routeCtx, cancel: cancel, rfResponse: rfResponse, rfMode: rfAlways}}
	proxy.server = &http.Server{
		Handler: proxy, ReadHeaderTimeout: 10 * time.Second, MaxHeaderBytes: 1 << 20,
		ConnContext: func(ctx context.Context, conn net.Conn) context.Context { return flowdriver.WithUnixPeer(ctx, conn) },
	}
	go func() { _ = proxy.server.Serve(listener) }()
	return proxy, nil
}

const flowProxyMaxUnixSocketBytes = 103

func flowProxyAliasRoot() (string, error) {
	tempRoot, err := canonicalExistingDir("/tmp")
	if err != nil {
		return "", fmt.Errorf("resolve model proxy temporary root: %w", err)
	}
	root := filepath.Join(tempRoot, fmt.Sprintf("tako-flow-proxy-%d", os.Getuid()))
	if err := os.MkdirAll(root, 0o700); err != nil {
		return "", fmt.Errorf("create model proxy alias root: %w", err)
	}
	info, err := os.Lstat(root)
	if err != nil {
		return "", fmt.Errorf("inspect model proxy alias root: %w", err)
	}
	if !info.IsDir() || info.Mode()&os.ModeSymlink != 0 || info.Mode().Perm() != 0o700 {
		return "", errors.New("model proxy alias root must be a private directory")
	}
	if stat, ok := info.Sys().(*syscall.Stat_t); !ok || stat.Uid != uint32(os.Getuid()) {
		return "", errors.New("model proxy alias root has the wrong owner")
	}
	return root, nil
}

func prepareFlowProxySocketPath(socketPath, callRoot, aliasRoot string) (string, string, bool, error) {
	if !filepath.IsAbs(socketPath) {
		return "", "", false, errors.New("model socket must be a filename in the call root")
	}
	callRoot, err := canonicalExistingDir(callRoot)
	if err != nil {
		return "", "", false, fmt.Errorf("resolve model call root: %w", err)
	}
	parent, err := canonicalExistingDir(filepath.Dir(socketPath))
	if err != nil || parent != callRoot {
		return "", "", false, errors.New("model socket must be a filename in the call root")
	}
	socketPath = filepath.Join(parent, filepath.Base(socketPath))
	if len(socketPath) <= flowProxyMaxUnixSocketBytes {
		return socketPath, "", false, nil
	}
	if aliasRoot == "" || !filepath.IsAbs(aliasRoot) {
		return "", "", false, errors.New("long model socket path requires a private alias root")
	}
	if err := os.MkdirAll(aliasRoot, 0o700); err != nil {
		return "", "", false, err
	}
	aliasRoot, err = canonicalExistingDir(aliasRoot)
	if err != nil {
		return "", "", false, err
	}
	digest := sha256.Sum256([]byte(callRoot))
	aliasPath := filepath.Join(aliasRoot, hex.EncodeToString(digest[:8]))
	owned := false
	if info, statErr := os.Lstat(aliasPath); statErr == nil {
		if info.Mode()&os.ModeSymlink == 0 {
			return "", "", false, errors.New("model socket alias is not a symlink")
		}
		resolved, resolveErr := filepath.EvalSymlinks(aliasPath)
		if resolveErr != nil || resolved != callRoot {
			return "", "", false, errors.New("model socket alias resolves outside the call root")
		}
	} else if errors.Is(statErr, os.ErrNotExist) {
		if err := os.Symlink(callRoot, aliasPath); err != nil {
			return "", "", false, err
		}
		owned = true
	} else {
		return "", "", false, statErr
	}
	aliasedSocket := filepath.Join(aliasPath, filepath.Base(socketPath))
	resolvedParent, err := canonicalExistingDir(filepath.Dir(aliasedSocket))
	if err != nil || resolvedParent != callRoot {
		if owned {
			_ = os.Remove(aliasPath)
		}
		return "", "", false, errors.New("model socket alias does not resolve to the call root")
	}
	if len(aliasedSocket) > flowProxyMaxUnixSocketBytes {
		if owned {
			_ = os.Remove(aliasPath)
		}
		return "", "", false, errors.New("model socket alias is still too long")
	}
	return aliasedSocket, aliasPath, owned, nil
}

func (p *FlowHTTPModelProxy) Path() string { return p.path }

func (p *FlowHTTPModelProxy) BindProcessGroup(pgid int) error {
	if pgid <= 0 {
		return errors.New("invalid process group")
	}
	p.route.mu.Lock()
	defer p.route.mu.Unlock()
	if p.route.closed || p.route.revoked {
		return errors.New("model route is closed")
	}
	if p.route.pgid != 0 && p.route.pgid != pgid {
		return errors.New("model route already bound to another process group")
	}
	p.route.pgid = pgid
	return nil
}

func (p *FlowHTTPModelProxy) Revoke() error {
	p.route.mu.Lock()
	p.route.revoked = true
	p.route.cancel()
	p.route.mu.Unlock()
	return nil
}

func (p *FlowHTTPModelProxy) Close() error {
	var err error
	p.closeOnce.Do(func() {
		p.route.mu.Lock()
		p.route.closed = true
		p.route.cancel()
		p.route.mu.Unlock()
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		err = p.server.Shutdown(ctx)
		_ = p.listener.Close()
		_ = os.Remove(p.path)
		if p.ownedAlias {
			_ = os.Remove(p.aliasPath)
		}
	})
	return err
}

func (p *FlowHTTPModelProxy) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	path := r.URL.Path
	// 通用出站（95-flow-net-hitl §4.7）：web_search / web_fetch 从子代理经同一 socket、
	// 同一张 ticket 打进来；代理按路径区分模型 relay 与通用出站。
	if path == flowNetSearchPath || path == flowNetFetchPath {
		p.serveNetOutbound(w, r, path)
		return
	}
	if r.ProtoMajor != 1 || path != "/v1/chat/completions" && path != "/v1/messages" {
		p.reject(w, "not found", http.StatusNotFound)
		return
	}
	wantPath := "/v1/chat/completions"
	if p.route.config.Protocol == "anthropic" {
		wantPath = "/v1/messages"
	}
	if path != wantPath {
		p.reject(w, "not found", http.StatusNotFound)
		return
	}
	if r.Method != http.MethodPost {
		w.Header().Set("Allow", http.MethodPost)
		p.reject(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	identity, err := p.configIdentity(r)
	if err != nil {
		p.reject(w, "unauthorized: "+err.Error(), http.StatusUnauthorized)
		return
	}
	pid, err := flowdriver.UnixPeerPID(r.Context())
	if err != nil {
		p.reject(w, "unauthorized: peer pid unavailable", http.StatusUnauthorized)
		return
	}
	round, err := p.route.authorizePeer(r.Context(), identity, pid)
	if err != nil {
		status := http.StatusUnauthorized
		if errors.Is(err, errFlowRoundLimit) {
			status = http.StatusTooManyRequests
		} else if errors.Is(err, errFlowQuota) {
			status = http.StatusServiceUnavailable
		}
		p.reject(w, "model request rejected: "+err.Error(), status)
		return
	}
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, flowV2ProxyMaxRequestBytes))
	if err != nil {
		p.reject(w, "invalid model request: "+err.Error(), http.StatusBadRequest)
		return
	}
	_, stream, obj, perr := p.prepareRequestBody(path, body)
	if perr != nil {
		p.reject(w, "invalid model request: "+perr.Error(), http.StatusBadRequest)
		return
	}
	upstream, _, uerr := p.sendUpstream(path, obj, stream, r.Header)
	if uerr != nil {
		http.Error(w, uerr.Error(), http.StatusBadGateway)
		return
	}
	defer upstream.Body.Close()

	copyFlowProxyHeaders(w.Header(), upstream.Header)
	w.Header().Del("Content-Length")
	w.Header().Del("Connection")
	w.Header().Del("Trailer")
	w.Header().Add("Trailer", "X-Tako-Flow-Receipt")
	w.Header().Add("Trailer", "X-Tako-Flow-Receipt-Signature")
	observer := newFlowUsageObserver(p.route.config.Protocol, stream)
	reader := io.TeeReader(upstream.Body, observer)
	w.WriteHeader(upstream.StatusCode)
	flusher, _ := w.(http.Flusher)
	buf := make([]byte, 32*1024)
	var readTotal int64
	var readErr, writeErr error
	canWrite := true
	for {
		n, err := reader.Read(buf)
		if n > 0 {
			readTotal += int64(n)
			if canWrite {
				if _, werr := w.Write(buf[:n]); werr != nil {
					writeErr = werr
					canWrite = false
				} else if flusher != nil {
					flusher.Flush()
				}
			}
		}
		if err != nil {
			if err == io.EOF {
				readErr = nil
			} else {
				readErr = err
			}
			break
		}
	}
	complete := readErr == nil && (upstream.ContentLength < 0 || readTotal == upstream.ContentLength)
	if !complete {
		// 已开始 chunked 响应后，直接返回会被 HTTP 服务端补上结束块；先夺走连接才能让下游看见截断。
		if hijacker, ok := w.(http.Hijacker); ok {
			if conn, _, hijackErr := hijacker.Hijack(); hijackErr == nil {
				_ = conn.Close()
			}
		}
		w.Header().Set("Connection", "close")
		p.report(fmt.Errorf("incomplete upstream response call=%s round=%d bytes=%d contentLength=%d: %v", identity.CallID, round, readTotal, upstream.ContentLength, readErr))
		return
	}
	observer.Finish()
	usage, err := observer.Usage()
	if err != nil {
		p.report(fmt.Errorf("parse upstream usage call=%s round=%d: %w", identity.CallID, round, err))
		return
	}
	receipt, err := NewFlowModelUsageReceipt(identity.TenantID, identity.CallID, p.route.config.Model, round, usage.Input, usage.Output, usage.Present, flowProviderRequestID(upstream.Header), time.Now())
	if err != nil {
		p.report(err)
		return
	}
	signature, err := p.route.config.ReceiptSigner.Sign(receipt)
	if err != nil {
		p.report(err)
		return
	}
	if err := SpoolFlowReceipt(p.route.config.ExecutionRoot, identity.CallID, round, receipt, signature, p.route.config.ReceiptSigner.KeyID()); err != nil {
		p.report(fmt.Errorf("spool model receipt: %w", err))
		return
	}
	if p.route.config.OnReceiptSpooled != nil {
		if err := p.route.config.OnReceiptSpooled(receipt); err != nil {
			p.report(fmt.Errorf("Flow acceptance receipt window: %w", err))
			return
		}
	}
	encodedReceipt := base64.RawURLEncoding.EncodeToString(mustFlowReceiptJSON(receipt))
	w.Header().Set("X-Tako-Flow-Receipt", encodedReceipt)
	w.Header().Set("X-Tako-Flow-Receipt-Signature", signature)
	// 响应已完整读到 EOF；即使子代理写入失败，也必须继续完成 Driver 直接入账。
	if writeErr != nil {
		p.report(fmt.Errorf("downstream disconnected after complete upstream call=%s round=%d: %w", identity.CallID, round, writeErr))
	}
	ingestCtx, cancelIngest := context.WithTimeout(context.WithoutCancel(p.route.ctx), 15*time.Minute)
	defer cancelIngest()
	if _, err := p.route.config.ReceiptIngester.IngestModelReceipt(ingestCtx, p.route.config.ReceiptSigner.KeyID(), receipt, signature, map[string]any{"roundNo": round}); err != nil {
		// spool 已持久化，子代理可用 trailer 重试；启动对账也会补扫。
		p.report(fmt.Errorf("ingest model receipt call=%s round=%d: %w", identity.CallID, round, err))
	}
}

func (p *FlowHTTPModelProxy) report(err error) {
	if p.route.config.OnError != nil {
		p.route.config.OnError(err)
	}
}

// serveNetOutbound 是通用出站（web_search / web_fetch）的代理面：子代理持同一张 call
// ticket 打进来，代理核对身份 → 网关三档放行判定（挂起审批在网关里）→ 用 Driver 进程
// 的网络 + 路由里解封好的 NetAPIKey 执行厂商请求 → JSON 回给子代理。密钥与真实出站
// 都不进沙箱子进程（validateFlowEnvironment 本就禁止 *_API_KEY 进 call 出生 env；
// Driver 出生 env 也不带 *_API_KEY，出站钥只活在本路由内存里）。
func (p *FlowHTTPModelProxy) serveNetOutbound(w http.ResponseWriter, r *http.Request, path string) {
	if r.ProtoMajor != 1 || r.Method != http.MethodPost {
		p.reject(w, "not found", http.StatusNotFound)
		return
	}
	identity, err := p.configIdentity(r)
	if err != nil {
		p.reject(w, "unauthorized: "+err.Error(), http.StatusUnauthorized)
		return
	}
	pid, err := flowdriver.UnixPeerPID(r.Context())
	if err != nil {
		p.reject(w, "unauthorized: peer pid unavailable", http.StatusUnauthorized)
		return
	}
	if err := p.route.verifyPeer(r.Context(), identity, pid); err != nil {
		p.reject(w, "unauthorized: "+err.Error(), http.StatusUnauthorized)
		return
	}
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, flowNetMaxRequestBytes))
	if err != nil {
		p.reject(w, "invalid net request", http.StatusBadRequest)
		return
	}
	// 放行判定（施工包 §4.7）：call 身份 ticket（上面）→ net_policy。网关缺失 = fail closed。
	gate := p.route.config.NetGate
	if gate == nil {
		p.writeNetJSON(w, http.StatusServiceUnavailable, map[string]any{"error": "net_gate_unavailable"})
		return
	}
	decision, err := gate.Authorize(r.Context(), FlowNetGateRequest{
		TenantID:  p.route.config.TenantID,
		SessionID: p.route.config.SessionID,
		FlowID:    p.route.config.FlowID,
		CallID:    p.route.config.CallID,
		AgentName: p.route.config.AgentName,
		Policy:    p.route.config.NetPolicy,
	})
	if err != nil {
		// 网关自身故障（审批等人的路径不再有超时——「一个提示一直等」）：fail closed 503。
		p.report(fmt.Errorf("net gate call=%s: %v", identity.CallID, err))
		p.writeNetJSON(w, http.StatusServiceUnavailable, map[string]any{"error": "net_gate_unavailable"})
		return
	}
	if !decision.Allow {
		p.writeNetJSON(w, http.StatusForbidden, map[string]any{"error": "net_denied", "message": decision.DenyText})
		return
	}
	switch path {
	case flowNetSearchPath:
		p.serveNetSearch(w, r, identity, body)
	case flowNetFetchPath:
		p.serveNetFetch(w, r, identity, body)
	default:
		p.writeNetJSON(w, http.StatusNotFound, map[string]any{"error": "not found"})
	}
}

type flowNetSearchRequest struct {
	Query string `json:"query"`
}

func (p *FlowHTTPModelProxy) serveNetSearch(w http.ResponseWriter, r *http.Request, identity FlowTicketIdentity, body []byte) {
	var in flowNetSearchRequest
	if err := json.Unmarshal(body, &in); err != nil {
		p.writeNetJSON(w, http.StatusBadRequest, map[string]any{"error": "invalid net request"})
		return
	}
	query := strings.TrimSpace(in.Query)
	if query == "" || utf8.RuneCountInString(query) > runengine.WebSearchQueryMaxRunes {
		p.writeNetJSON(w, http.StatusBadRequest, map[string]any{"error": "invalid net request"})
		return
	}
	source, note, hits, err := runengine.SearchExecute(r.Context(), query, p.route.config.Vendor,
		runengine.WebToolKey{Key: p.route.config.NetAPIKey, BaseURL: p.route.config.NetBaseURL})
	if err != nil {
		p.report(fmt.Errorf("net search call=%s vendor=%s: %v", identity.CallID, p.route.config.Vendor, err))
		p.writeNetJSON(w, http.StatusBadGateway, map[string]any{"error": "net_upstream_failed", "message": err.Error()})
		return
	}
	p.writeNetJSON(w, http.StatusOK, map[string]any{"source": source, "note": note, "hits": hits})
}

type flowNetFetchRequest struct {
	URL string `json:"url"`
}

func (p *FlowHTTPModelProxy) serveNetFetch(w http.ResponseWriter, r *http.Request, identity FlowTicketIdentity, body []byte) {
	var in flowNetFetchRequest
	if err := json.Unmarshal(body, &in); err != nil {
		p.writeNetJSON(w, http.StatusBadRequest, map[string]any{"error": "invalid net request"})
		return
	}
	target := strings.TrimSpace(in.URL)
	if target == "" || utf8.RuneCountInString(target) > runengine.WebFetchURLMax {
		p.writeNetJSON(w, http.StatusBadRequest, map[string]any{"error": "invalid net request"})
		return
	}
	page, err := runengine.FetchExecute(r.Context(), target, p.route.config.Vendor,
		runengine.WebToolKey{Key: p.route.config.NetAPIKey, BaseURL: p.route.config.NetBaseURL})
	if err != nil {
		p.report(fmt.Errorf("net fetch call=%s vendor=%s: %v", identity.CallID, p.route.config.Vendor, err))
		p.writeNetJSON(w, http.StatusBadGateway, map[string]any{"error": "net_upstream_failed", "message": err.Error()})
		return
	}
	p.writeNetJSON(w, http.StatusOK, map[string]any{"url": page.URL, "title": page.Title, "content": page.Content})
}

func (p *FlowHTTPModelProxy) writeNetJSON(w http.ResponseWriter, status int, payload map[string]any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(payload)
}

// reject 在所有早退路径上既有响应也留事件：Driver stderr 为 nil，拒绝不留痕
// 就永远无法区分「票错/进程组错/额度拒」和「上游/回执失败」。
func (p *FlowHTTPModelProxy) reject(w http.ResponseWriter, text string, status int) {
	p.report(errors.New(text))
	http.Error(w, text, status)
}

func (p *FlowHTTPModelProxy) configIdentity(r *http.Request) (FlowTicketIdentity, error) {
	auth := r.Header.Get("Authorization")
	if !strings.HasPrefix(auth, "Bearer ") {
		return FlowTicketIdentity{}, errors.New("missing ticket")
	}
	// 每 call 独立 issuer，由工厂在构造时签发；验证在 route 中通过预存票的恒等比较完成。
	identity, err := decodeFlowTicketWithoutVerify(p.route.ticket)
	if err != nil {
		return FlowTicketIdentity{}, err
	}
	provided, err := decodeFlowTicketWithoutVerify(strings.TrimPrefix(auth, "Bearer "))
	if err != nil || !hmac.Equal([]byte(provided.CallID), []byte(identity.CallID)) {
		return FlowTicketIdentity{}, errors.New("ticket does not belong to call")
	}
	// 工厂只接受 Driver 当场签发的一张票；逐字节比较避免重复实现一套密钥管理。
	if auth != "Bearer "+p.route.ticket {
		return FlowTicketIdentity{}, errors.New("ticket mismatch")
	}
	return identity, nil
}

func decodeFlowTicketWithoutVerify(ticket string) (FlowTicketIdentity, error) {
	var identity FlowTicketIdentity
	parts := strings.Split(ticket, ".")
	if len(parts) != 3 || parts[0] != "v1" {
		return identity, errors.New("invalid ticket")
	}
	payload, err := base64.RawURLEncoding.Strict().DecodeString(parts[1])
	if err != nil {
		return identity, err
	}
	if err := flowV2DecodeStrictObject(payload, &identity); err != nil {
		return identity, err
	}
	return identity, nil
}

var (
	errFlowRoundLimit = errors.New("model round limit")
	errFlowQuota      = errors.New("quota unavailable")
)

func (r *flowV2ProxyRoute) authorizePeer(ctx context.Context, identity FlowTicketIdentity, pid int) (int, error) {
	if err := r.verifyPeer(ctx, identity, pid); err != nil {
		return 0, err
	}
	// 硬轮上限先于配额校验短路（TestFlowHTTPProxyRoundLimitAndPeerBinding 钉的行为）：
	// 超上限这一轮已经被拒，不再去查日额度/租约——被拒的轮次不该消耗一次授权。
	r.mu.Lock()
	if r.closed || r.revoked {
		r.mu.Unlock()
		return 0, errors.New("model route revoked")
	}
	if r.rounds >= flowV2MaxModelRounds {
		r.mu.Unlock()
		return 0, errFlowRoundLimit
	}
	r.mu.Unlock()
	if r.config.AuthorizeRound != nil {
		if err := r.config.AuthorizeRound(ctx, r.config.Model); err != nil {
			return 0, fmt.Errorf("%w: %v", errFlowQuota, err)
		}
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.closed || r.revoked {
		return 0, errors.New("model route revoked")
	}
	r.rounds++
	return r.rounds, nil
}

// verifyPeer 是模型轮与通用出站共用的身份核验：路由活着、票的 PGID 与真实连接的进程组
// 一致、且首连即绑定真实 PID（PG 查询失败不能换一个进程继续用这张票）。不推进模型轮数。
func (r *flowV2ProxyRoute) verifyPeer(ctx context.Context, identity FlowTicketIdentity, pid int) error {
	r.mu.Lock()
	if r.closed || r.revoked || r.pgid == 0 {
		r.mu.Unlock()
		return errors.New("model route is not active")
	}
	if identity.PGID != r.pgid {
		r.mu.Unlock()
		return errors.New("ticket process group mismatch")
	}
	if r.boundPID != 0 && r.boundPID != pid {
		r.mu.Unlock()
		return errors.New("ticket already bound to another peer pid")
	}
	// 首次认证连接即绑定真实 PID。
	r.boundPID = pid
	r.mu.Unlock()

	pgid, err := syscallGetpgid(pid)
	if err != nil || pgid != identity.PGID {
		return errors.New("peer is not in ticket process group")
	}
	return nil
}

func syscallGetpgid(pid int) (int, error) {
	pgid, err := flowdriver.ProcessGroupID(pid)
	if err != nil {
		return 0, err
	}
	return pgid, nil
}

func (p *FlowHTTPModelProxy) prepareRequestBody(path string, body []byte) ([]byte, bool, map[string]any, error) {
	if p.route.config.Protocol == "anthropic" {
		value, err := flowV2DecodeJSONValue(body, 0)
		if err != nil {
			return nil, false, nil, err
		}
		obj, ok := value.(map[string]any)
		if !ok {
			return nil, false, nil, errors.New("Anthropic request must be an object")
		}
		stream, _ := obj["stream"].(bool)
		obj["model"] = p.route.config.Model
		return nil, stream, obj, nil
	}
	value, err := flowV2DecodeJSONValue(body, 0)
	if err != nil {
		return nil, false, nil, err
	}
	obj, ok := value.(map[string]any)
	if !ok {
		return nil, false, nil, errors.New("OpenAI request must be an object")
	}
	stream, _ := obj["stream"].(bool)
	obj["model"] = p.route.config.Model
	if stream {
		options, ok := obj["stream_options"].(map[string]any)
		if !ok {
			options = make(map[string]any)
			obj["stream_options"] = options
		}
		options["include_usage"] = true
	}
	return nil, stream, obj, nil
}

// flowUpstreamCtx 是上游调用的独立 ctx：不随子代理断开取消（上游生命周期归 Driver，
// 否则已计费响应会变成不完整而漏签回执），15 分钟超时兜底。cancel 返回给调用方：
// 失败路径必须调用；成功路径故意不调——取消会掐还在读的流式 body（95 handoff §4
// 的既定取舍）。ctx 创建收进本函数、cancel 经返回值交出去，vet 的 lostcancel
// 只分析创建点所在函数，返回即算「用」，不再误报。
func flowUpstreamCtx(parent context.Context) (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.WithoutCancel(parent), 15*time.Minute)
}

// sendUpstream 组装上游请求并处理 response_format 兼容性回退（95-flow-net-hitl §4.6）：
// 上游 400 且错误体提到 response_format/json_object 时降一档注入档位（always → noTools →
// off）并原样重发；最多两降。回退事实经 OnError 落 Flow 事件流，验收台账据此记结论。
func (p *FlowHTTPModelProxy) sendUpstream(path string, obj map[string]any, stream bool, header http.Header) (*http.Response, []byte, error) {
	for attempt := 0; ; attempt++ {
		body, err := p.encodeModelRequest(path, obj, stream)
		if err != nil {
			return nil, nil, err
		}
		upstreamURL := *p.route.config.UpstreamBase
		upstreamURL.Path = path
		upstreamURL.RawQuery = ""
		upstreamCtx, cancelUpstream := flowUpstreamCtx(p.route.ctx)
		upstreamReq, err := http.NewRequestWithContext(upstreamCtx, http.MethodPost, upstreamURL.String(), bytes.NewReader(body))
		if err != nil {
			cancelUpstream()
			return nil, nil, errors.New("model route unavailable")
		}
		copyFlowProxyHeaders(upstreamReq.Header, header)
		upstreamReq.Header.Del("Authorization")
		upstreamReq.Header.Del("Cookie")
		upstreamReq.Header.Del("Proxy-Authorization")
		upstreamReq.Header.Set("Accept-Encoding", "identity")
		upstreamReq.ContentLength = int64(len(body))
		upstream, err := p.route.config.Upstream(upstreamReq)
		if err != nil {
			cancelUpstream()
			return nil, nil, errors.New("upstream unavailable")
		}
		if upstream.StatusCode == http.StatusBadRequest && attempt < 2 && p.rfDowngradeOnConflict(upstream) {
			_, _ = io.Copy(io.Discard, io.LimitReader(upstream.Body, 64<<10))
			_ = upstream.Body.Close()
			cancelUpstream()
			continue
		}
		// 成功路径故意不 cancel：上游 ctx 断了会把还在读的 body/流掐掉。
		// 15 分钟超时兜底（flowUpstreamCtx）；与上方 ingestCtx 同款取舍。
		return upstream, body, nil
	}
}

// encodeModelRequest 按当前注入档位序列化请求体：output_schema 非空（rfResponse 开）时，
// always 档每轮注入 response_format；noTools 档只在本轮没有工具时注入；off 档不注入。
// 注入同时兜「prompt 必须提到 json」的厂商要求：消息里没有任何大小写 json 字样时，
// 给 system 消息补一句。
func (p *FlowHTTPModelProxy) encodeModelRequest(path string, obj map[string]any, stream bool) ([]byte, error) {
	if path == "/v1/chat/completions" && p.route.rfResponse {
		mode := p.route.rfMode
		if _, hasTools := obj["tools"]; mode == rfNoTools && hasTools {
			delete(obj, "response_format")
		} else {
			obj["response_format"] = map[string]any{"type": "json_object"}
			ensureJSONWordInMessages(obj)
		}
	} else {
		delete(obj, "response_format")
	}
	return json.Marshal(obj)
}

// ensureJSONWordInMessages 检查 messages 的序列化字节里有没有（不分大小写）"json"；
// 没有就给最后一条 system 消息补一小句，满足 DeepSeek json_object 的「prompt 提到 json」前置。
func ensureJSONWordInMessages(obj map[string]any) {
	raw, err := json.Marshal(obj["messages"])
	if err == nil && strings.Contains(strings.ToLower(string(raw)), "json") {
		return
	}
	messages, ok := obj["messages"].([]any)
	if !ok {
		return
	}
	for i := len(messages) - 1; i >= 0; i-- {
		message, ok := messages[i].(map[string]any)
		if !ok || message["role"] != "system" {
			continue
		}
		if text, ok := message["content"].(string); ok {
			message["content"] = text + "\n（Output must be valid json.）"
			return
		}
	}
}

// rfDowngradeOnConflict 判定上游 400 是否在拒绝 response_format 与 tools 的组合；
// 是则降一档注入档位并留事件（回退事实），返回是否发生了降级。
func (p *FlowHTTPModelProxy) rfDowngradeOnConflict(upstream *http.Response) bool {
	if !p.route.rfResponse || p.route.rfMode >= rfOff {
		return false
	}
	raw, err := io.ReadAll(io.LimitReader(upstream.Body, 8<<10))
	if err != nil {
		return false
	}
	lower := strings.ToLower(string(raw))
	if !strings.Contains(lower, "response_format") && !strings.Contains(lower, "json_object") {
		return false
	}
	p.route.mu.Lock()
	if p.route.rfMode < rfOff {
		p.route.rfMode++
	}
	mode := p.route.rfMode
	p.route.mu.Unlock()
	label := "final-round-only"
	if mode == rfOff {
		label = "disabled"
	}
	p.report(fmt.Errorf("response_format rejected by upstream (status %d); injection downgraded: %s", upstream.StatusCode, label))
	return true
}

func copyFlowProxyHeaders(dst, src http.Header) {
	for key, values := range src {
		if isFlowHopHeader(key) || strings.HasPrefix(strings.ToLower(key), "x-tako-flow-") {
			continue
		}
		dst[key] = append([]string(nil), values...)
	}
}

func isFlowHopHeader(key string) bool {
	switch strings.ToLower(key) {
	case "connection", "proxy-connection", "keep-alive", "proxy-authenticate", "proxy-authorization", "te", "trailer", "transfer-encoding", "upgrade", "content-length":
		return true
	default:
		return false
	}
}

func flowProviderRequestID(h http.Header) string {
	for _, key := range []string{"x-request-id", "request-id", "anthropic-request-id"} {
		if value := h.Get(key); value != "" {
			return value
		}
	}
	return ""
}

func mustFlowReceiptJSON(receipt FlowModelUsageReceipt) []byte {
	raw, err := json.Marshal(receipt)
	if err != nil {
		panic(err)
	}
	return raw
}

type flowV2Usage struct {
	Input   int64
	Output  int64
	Present bool
}

type flowV2UsageObserver struct {
	protocol  string
	stream    bool
	pending   string
	body      bytes.Buffer
	openAI    flowV2OpenAIUsage
	anthropic flowV2AnthropicUsage
}

func newFlowUsageObserver(protocol string, stream bool) *flowV2UsageObserver {
	return &flowV2UsageObserver{protocol: protocol, stream: stream}
}

func (o *flowV2UsageObserver) Write(p []byte) (int, error) {
	if o.stream {
		o.pending += string(p)
		for {
			idx := strings.IndexByte(o.pending, '\n')
			if idx < 0 {
				break
			}
			line := strings.TrimSuffix(o.pending[:idx], "\r")
			o.pending = o.pending[idx+1:]
			o.consumeSSELine(line)
		}
		if len(o.pending) > 1<<20 {
			return 0, errors.New("SSE event exceeds 1 MiB")
		}
	} else if o.body.Len()+len(p) <= flowV2ProxyMaxJSONBytes {
		o.body.Write(p)
	} else {
		return 0, errors.New("model JSON response exceeds 64 MiB")
	}
	return len(p), nil
}

func (o *flowV2UsageObserver) consumeSSELine(line string) {
	if !strings.HasPrefix(line, "data:") {
		return
	}
	data := strings.TrimSpace(strings.TrimPrefix(line, "data:"))
	if data == "" || data == "[DONE]" {
		return
	}
	var event map[string]json.RawMessage
	if json.Unmarshal([]byte(data), &event) != nil {
		return
	}
	if o.protocol == "openai" {
		if usage := event["usage"]; len(usage) > 0 && string(usage) != "null" {
			_ = json.Unmarshal(usage, &o.openAI)
			o.openAI.Present = true
		}
		return
	}
	var kind string
	_ = json.Unmarshal(event["type"], &kind)
	switch kind {
	case "message_start":
		var message struct {
			Usage flowV2AnthropicUsage `json:"usage"`
		}
		if raw := event["message"]; len(raw) > 0 && json.Unmarshal(raw, &message) == nil {
			o.anthropic.InputTokens = message.Usage.InputTokens
			o.anthropic.CacheCreationInputTokens = message.Usage.CacheCreationInputTokens
			o.anthropic.CacheReadInputTokens = message.Usage.CacheReadInputTokens
			o.anthropic.Present = true
		}
	case "message_delta":
		var usage flowV2AnthropicUsage
		if raw := event["usage"]; len(raw) > 0 && json.Unmarshal(raw, &usage) == nil {
			// message_delta.output_tokens 是最终累计值，不能求和。
			o.anthropic.OutputTokens = usage.OutputTokens
			o.anthropic.Present = true
		}
	}
}

func (o *flowV2UsageObserver) Finish() {
	if o.stream && o.pending != "" {
		o.consumeSSELine(strings.TrimSuffix(o.pending, "\r"))
		o.pending = ""
	}
}

func (o *flowV2UsageObserver) Usage() (flowV2Usage, error) {
	if o.protocol == "openai" {
		if o.stream {
			return flowV2Usage{Input: o.openAI.PromptTokens, Output: o.openAI.CompletionTokens, Present: o.openAI.Present}, nil
		}
		var response struct {
			Usage *flowV2OpenAIUsage `json:"usage"`
		}
		if err := json.Unmarshal(o.body.Bytes(), &response); err != nil {
			return flowV2Usage{}, err
		}
		if response.Usage == nil {
			return flowV2Usage{}, nil
		}
		return flowV2Usage{Input: response.Usage.PromptTokens, Output: response.Usage.CompletionTokens, Present: true}, nil
	}
	if o.stream {
		return flowV2Usage{Input: o.anthropic.InputTokens + o.anthropic.CacheCreationInputTokens + o.anthropic.CacheReadInputTokens, Output: o.anthropic.OutputTokens, Present: o.anthropic.Present}, nil
	}
	var response struct {
		Usage *flowV2AnthropicUsage `json:"usage"`
	}
	if err := json.Unmarshal(o.body.Bytes(), &response); err != nil {
		return flowV2Usage{}, err
	}
	if response.Usage == nil {
		return flowV2Usage{}, nil
	}
	return flowV2Usage{Input: response.Usage.InputTokens + response.Usage.CacheCreationInputTokens + response.Usage.CacheReadInputTokens, Output: response.Usage.OutputTokens, Present: true}, nil
}

type flowV2OpenAIUsage struct {
	PromptTokens     int64 `json:"prompt_tokens"`
	CompletionTokens int64 `json:"completion_tokens"`
	Present          bool
}

type flowV2AnthropicUsage struct {
	InputTokens              int64 `json:"input_tokens"`
	OutputTokens             int64 `json:"output_tokens"`
	CacheCreationInputTokens int64 `json:"cache_creation_input_tokens"`
	CacheReadInputTokens     int64 `json:"cache_read_input_tokens"`
	Present                  bool
}

// flowV2JSONInt 保留给 usage 兼容实现，拒绝负数/浮点而不是静默截断。
func flowV2JSONInt(raw json.RawMessage) (int64, error) {
	value, err := strconv.ParseInt(string(raw), 10, 64)
	if err != nil || value < 0 {
		return 0, errors.New("invalid usage token count")
	}
	return value, nil
}
