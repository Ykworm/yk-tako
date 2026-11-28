package runengine

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"
)

func TestFlowUsageObserver(t *testing.T) {
	for _, tc := range []struct {
		name, protocol string
		stream         bool
		body           string
		input, output  int64
		present        bool
	}{
		{"openai-json-cache-not-double-counted", "openai", false, `{"usage":{"prompt_tokens":10,"completion_tokens":4,"prompt_tokens_details":{"cached_tokens":6}}}`, 10, 4, true},
		{"openai-json-no-usage", "openai", false, `{"choices":[]}`, 0, 0, false},
		{"openai-sse", "openai", true, "data: {\"usage\":{\"prompt_tokens\":9,\"completion_tokens\":3}}\n\ndata: [DONE]\n", 9, 3, true},
		{"anthropic-json", "anthropic", false, `{"usage":{"input_tokens":10,"output_tokens":4,"cache_creation_input_tokens":2,"cache_read_input_tokens":3}}`, 15, 4, true},
		{"anthropic-sse", "anthropic", true, "event: message_start\ndata: {\"type\":\"message_start\",\"message\":{\"usage\":{\"input_tokens\":10,\"cache_creation_input_tokens\":2,\"cache_read_input_tokens\":3}}}\n\nevent: message_delta\ndata: {\"type\":\"message_delta\",\"usage\":{\"output_tokens\":4}}\n", 15, 4, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			o := newFlowUsageObserver(tc.protocol, tc.stream)
			for _, chunk := range []string{tc.body[:len(tc.body)/2], tc.body[len(tc.body)/2:]} {
				if _, err := o.Write([]byte(chunk)); err != nil {
					t.Fatal(err)
				}
			}
			o.Finish()
			usage, err := o.Usage()
			if err != nil {
				t.Fatal(err)
			}
			if usage.Input != tc.input || usage.Output != tc.output || usage.Present != tc.present {
				t.Fatalf("usage = %+v", usage)
			}
		})
	}
}

func TestFlowHTTPProxyReceiptTrailerAndModelPin(t *testing.T) {
	for _, tc := range []struct{ protocol, path, body, response string }{
		{"openai", "/v1/chat/completions", `{"model":"attacker","messages":[]}`, `{"usage":{"prompt_tokens":8,"completion_tokens":2}}`},
		{"anthropic", "/v1/messages", `{"model":"attacker","max_tokens":10,"messages":[]}`, `{"usage":{"input_tokens":8,"output_tokens":2}}`},
	} {
		t.Run(tc.protocol, func(t *testing.T) {
			root := flowProxyTestRoot(t)
			socket := filepath.Join(root, "model.sock")
			signer, _ := NewFlowHMACReceiptSigner("mk_test")
			ingest := &flowV2ProxyIngestFake{root: root}
			var gotModel string
			issuer, _ := NewFlowTicketIssuer()
			ticket, err := issuer.Issue(FlowTicketIdentity{TenantID: "tenant", CallID: "call", ExecutionID: "execution", PGID: syscall.Getpgrp(), Nonce: "nonce"})
			if err != nil {
				t.Fatal(err)
			}
			// Construct with the real signed ticket rather than the placeholder above.
			proxy, err := NewFlowHTTPModelProxy(socket, proxyRouteConfigForTest(tc.protocol, root, signer, ingest, func(r *http.Request) (*http.Response, error) {
				var body map[string]any
				_ = json.NewDecoder(r.Body).Decode(&body)
				gotModel, _ = body["model"].(string)
				return &http.Response{StatusCode: 200, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(tc.response)), ContentLength: int64(len(tc.response)), Request: r}, nil
			}), ticket)
			if err != nil {
				t.Fatal(err)
			}
			defer proxy.Close()
			if err := proxy.BindProcessGroup(syscall.Getpgrp()); err != nil {
				t.Fatal(err)
			}
			client := flowV2UnixClient(socket)
			req, _ := http.NewRequest(http.MethodPost, "http://unix"+tc.path, strings.NewReader(tc.body))
			req.Header.Set("Authorization", "Bearer "+ticket)
			resp, err := client.Do(req)
			if err != nil {
				t.Fatal(err)
			}
			raw, err := io.ReadAll(resp.Body)
			resp.Body.Close()
			if err != nil || string(raw) != tc.response {
				t.Fatalf("response = %q, %v", raw, err)
			}
			if gotModel != "pinned-model" {
				t.Fatalf("upstream model = %q", gotModel)
			}
			encoded := resp.Trailer.Get("X-Tako-Flow-Receipt")
			receiptRaw, err := base64.RawURLEncoding.DecodeString(encoded)
			if err != nil {
				t.Fatal(err)
			}
			var receipt FlowModelUsageReceipt
			if err := json.Unmarshal(receiptRaw, &receipt); err != nil {
				t.Fatal(err)
			}
			if receipt.InputTokens != 8 || receipt.OutputTokens != 2 || receipt.RoundNo != 1 || !receipt.UsagePresent {
				t.Fatalf("receipt = %+v", receipt)
			}
			if resp.Trailer.Get("X-Tako-Flow-Receipt-Signature") == "" || ingest.calls != 1 || !ingest.spooled {
				t.Fatalf("signature/ingest missing: calls=%d spooled=%v", ingest.calls, ingest.spooled)
			}
		})
	}
}

func TestFlowHTTPProxyLongPathUsesCallRootAlias(t *testing.T) {
	root := flowProxyTestRoot(t)
	longSegment := strings.Repeat("long-project-segment-", 3)
	executionRoot := filepath.Join(root, "runtime", "flows", longSegment, "execution")
	callRoot := filepath.Join(executionRoot, "calls", "call")
	if err := os.MkdirAll(callRoot, 0o700); err != nil {
		t.Fatal(err)
	}
	longSocket := filepath.Join(callRoot, "model.sock")
	if len(longSocket) <= flowProxyMaxUnixSocketBytes {
		t.Fatalf("fixture socket is not long: %q", longSocket)
	}
	aliasRoot := filepath.Join(root, "alias")
	signer, _ := NewFlowHMACReceiptSigner("mk_test")
	ingest := &flowV2ProxyIngestFake{root: executionRoot}
	config := proxyRouteConfigForTest("openai", executionRoot, signer, ingest, func(r *http.Request) (*http.Response, error) {
		body := `{"usage":{"prompt_tokens":1,"completion_tokens":1}}`
		return &http.Response{StatusCode: 200, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(body)), ContentLength: int64(len(body)), Request: r}, nil
	})
	config.CallRoot = callRoot
	config.ProxyAliasRoot = aliasRoot
	issuer, _ := NewFlowTicketIssuer()
	identity := FlowTicketIdentity{TenantID: "tenant", CallID: "call", ExecutionID: "execution", PGID: syscall.Getpgrp(), Nonce: "nonce"}
	ticket, _ := issuer.Issue(identity)
	proxy, err := NewFlowHTTPModelProxy(longSocket, config, ticket)
	if err != nil {
		t.Fatal(err)
	}
	defer proxy.Close()
	if proxy.Path() == longSocket || len(proxy.Path()) > flowProxyMaxUnixSocketBytes {
		t.Fatalf("proxy did not use short alias: %q", proxy.Path())
	}
	resolvedParent, err := filepath.EvalSymlinks(filepath.Dir(proxy.Path()))
	canonicalCallRoot, canonicalErr := filepath.EvalSymlinks(callRoot)
	if err != nil || canonicalErr != nil || resolvedParent != canonicalCallRoot {
		t.Fatalf("alias parent=%q callRoot=%q err=%v canonicalErr=%v", resolvedParent, callRoot, err, canonicalErr)
	}
	if err := proxy.BindProcessGroup(identity.PGID); err != nil {
		t.Fatal(err)
	}
	client := flowV2UnixClient(proxy.Path())
	req, _ := http.NewRequest(http.MethodPost, "http://unix/v1/chat/completions", strings.NewReader(`{"messages":[]}`))
	req.Header.Set("Authorization", "Bearer "+ticket)
	resp, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status=%d", resp.StatusCode)
	}
}

func TestFlowHTTPProxyLongWorkspaceUsesPrivateShortAlias(t *testing.T) {
	root := flowProxyTestRoot(t)
	executionRoot := filepath.Join(root, strings.Repeat("long-workspace-segment-", 8), "runtime", "flows", "execution")
	callRoot := filepath.Join(executionRoot, "calls", "call")
	if err := os.MkdirAll(callRoot, 0o700); err != nil {
		t.Fatal(err)
	}
	aliasRoot, err := flowProxyAliasRoot()
	if err != nil {
		t.Fatal(err)
	}
	signer, _ := NewFlowHMACReceiptSigner("mk_test")
	config := proxyRouteConfigForTest("openai", executionRoot, signer, &flowV2ProxyIngestFake{root: executionRoot}, func(*http.Request) (*http.Response, error) {
		return nil, errors.New("unused")
	})
	config.CallRoot = callRoot
	config.ProxyAliasRoot = aliasRoot
	proxy, err := NewFlowHTTPModelProxy(filepath.Join(callRoot, "model.sock"), config, "ticket")
	if err != nil {
		t.Fatal(err)
	}
	defer proxy.Close()
	if len(proxy.Path()) > flowProxyMaxUnixSocketBytes || !strings.HasPrefix(proxy.Path(), aliasRoot+string(os.PathSeparator)) {
		t.Fatalf("proxy path is not a short private alias: %q", proxy.Path())
	}
	resolvedParent, err := filepath.EvalSymlinks(filepath.Dir(proxy.Path()))
	canonicalCallRoot, canonicalErr := filepath.EvalSymlinks(callRoot)
	if err != nil || canonicalErr != nil || resolvedParent != canonicalCallRoot {
		t.Fatalf("alias parent=%q callRoot=%q err=%v canonicalErr=%v", resolvedParent, callRoot, err, canonicalErr)
	}
}

func TestFlowHTTPProxyRejectsSocketOutsideCallRoot(t *testing.T) {
	root := flowProxyTestRoot(t)
	callRoot := filepath.Join(root, "calls", "call")
	sibling := filepath.Join(root, "calls", "sibling")
	for _, dir := range []string{callRoot, sibling} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	signer, _ := NewFlowHMACReceiptSigner("mk_test")
	config := proxyRouteConfigForTest("openai", root, signer, &flowV2ProxyIngestFake{root: root}, func(*http.Request) (*http.Response, error) {
		return nil, errors.New("unused")
	})
	config.CallRoot = callRoot
	if _, err := NewFlowHTTPModelProxy(filepath.Join(sibling, "model.sock"), config, "ticket"); err == nil {
		t.Fatal("proxy accepted a socket in a sibling call root")
	}
}

func proxyRouteConfigForTest(protocol, root string, signer FlowReceiptSigner, ingest FlowReceiptIngester, upstream func(*http.Request) (*http.Response, error)) FlowModelRouteConfig {
	base, _ := url.Parse("https://provider.invalid")
	return FlowModelRouteConfig{TenantID: "tenant", CallID: "call", ExecutionID: "execution", Protocol: protocol, Model: "pinned-model", UpstreamBase: base, Upstream: upstream, ReceiptSigner: signer, ReceiptIngester: ingest, ExecutionRoot: root, CallRoot: root}
}

func TestFlowHTTPProxyRoundLimitAndPeerBinding(t *testing.T) {
	root := flowProxyTestRoot(t)
	socket := filepath.Join(root, "model.sock")
	signer, _ := NewFlowHMACReceiptSigner("mk_test")
	ingest := &flowV2ProxyIngestFake{root: root}
	var authorizations int
	config := proxyRouteConfigForTest("openai", root, signer, ingest, func(r *http.Request) (*http.Response, error) {
		body := `{"usage":{"prompt_tokens":1,"completion_tokens":1}}`
		return &http.Response{StatusCode: 200, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(body)), ContentLength: int64(len(body)), Request: r}, nil
	})
	config.AuthorizeRound = func(context.Context, string) error { authorizations++; return nil }
	issuer, _ := NewFlowTicketIssuer()
	identity := FlowTicketIdentity{TenantID: "tenant", CallID: "call", ExecutionID: "execution", PGID: syscall.Getpgrp(), Nonce: "nonce"}
	ticket, _ := issuer.Issue(identity)
	proxy, err := NewFlowHTTPModelProxy(socket, config, ticket)
	if err != nil {
		t.Fatal(err)
	}
	defer proxy.Close()
	if err := proxy.BindProcessGroup(identity.PGID); err != nil {
		t.Fatal(err)
	}
	client := flowV2UnixClient(socket)
	for i := 1; i <= 50; i++ {
		req, _ := http.NewRequest(http.MethodPost, "http://unix/v1/chat/completions", strings.NewReader(`{"messages":[]}`))
		req.Header.Set("Authorization", "Bearer "+ticket)
		resp, err := client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		_, _ = io.Copy(io.Discard, resp.Body)
		resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("round %d status = %d", i, resp.StatusCode)
		}
	}
	req, _ := http.NewRequest(http.MethodPost, "http://unix/v1/chat/completions", strings.NewReader(`{}`))
	req.Header.Set("Authorization", "Bearer "+ticket)
	resp, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusTooManyRequests || authorizations != 50 {
		t.Fatalf("51st round status=%d authorizations=%d", resp.StatusCode, authorizations)
	}
	if _, err := proxy.route.authorizePeer(context.Background(), identity, os.Getpid()+100000); err == nil {
		t.Fatal("different peer PID accepted")
	}
	wrongGroup := identity
	wrongGroup.PGID++
	if _, err := proxy.route.authorizePeer(context.Background(), wrongGroup, os.Getpid()); err == nil {
		t.Fatal("wrong process group accepted")
	}
}

func TestFlowHTTPProxyRejectsTicketAndIncompleteUpstream(t *testing.T) {
	root := flowProxyTestRoot(t)
	socket := filepath.Join(root, "model.sock")
	signer, _ := NewFlowHMACReceiptSigner("mk_test")
	ingest := &flowV2ProxyIngestFake{root: root}
	config := proxyRouteConfigForTest("openai", root, signer, ingest, func(*http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: 200, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(`{"usage":{}}`)), ContentLength: 100}, nil
	})
	issuer, _ := NewFlowTicketIssuer()
	ticket, _ := issuer.Issue(FlowTicketIdentity{TenantID: "tenant", CallID: "call", ExecutionID: "execution", PGID: syscall.Getpgrp(), Nonce: "nonce"})
	proxy, err := NewFlowHTTPModelProxy(socket, config, ticket)
	if err != nil {
		t.Fatal(err)
	}
	defer proxy.Close()
	_ = proxy.BindProcessGroup(syscall.Getpgrp())
	client := flowV2UnixClient(socket)
	req, _ := http.NewRequest(http.MethodPost, "http://unix/v1/chat/completions", strings.NewReader(`{}`))
	req.Header.Set("Authorization", "Bearer v1.bad.bad")
	resp, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusUnauthorized || ingest.calls != 0 {
		t.Fatalf("bad ticket status=%d ingest=%d", resp.StatusCode, ingest.calls)
	}
	req, _ = http.NewRequest(http.MethodPost, "http://unix/v1/chat/completions", strings.NewReader(`{}`))
	req.Header.Set("Authorization", "Bearer "+ticket)
	resp, err = client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	_, err = io.Copy(io.Discard, resp.Body)
	resp.Body.Close()
	if err == nil || ingest.calls != 0 || resp.Trailer.Get("X-Tako-Flow-Receipt") != "" {
		t.Fatalf("incomplete response accounted: err=%v calls=%d trailer=%q", err, ingest.calls, resp.Trailer.Get("X-Tako-Flow-Receipt"))
	}
}

func flowProxyTestRoot(t *testing.T) string {
	t.Helper()
	root, err := os.MkdirTemp("/tmp", "flow-proxy-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(root) })
	return root
}

func flowV2UnixClient(socket string) *http.Client {
	return &http.Client{Transport: &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, "unix", socket)
	}}, Timeout: 10 * time.Second}
}

type flowV2ProxyIngestFake struct {
	mu      sync.Mutex
	root    string
	calls   int
	spooled bool
	err     error
}

func (f *flowV2ProxyIngestFake) IngestModelReceipt(_ context.Context, _ string, _ FlowModelUsageReceipt, _ string, _ map[string]any) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls++
	items, err := ReadFlowReceiptSpool(f.root)
	f.spooled = err == nil && len(items) > 0
	return "accepted", f.err
}

var _ = bytes.MinRead
var _ = errors.Is
