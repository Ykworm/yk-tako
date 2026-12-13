package mcp

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/cloudwego/eino/adk"
	"github.com/cloudwego/eino/components/tool"
	"github.com/cloudwego/eino/schema"
	mcpsdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"yk-tako-eino/internal/runengine"
)

type fakeSession struct{ onClose func() }

func (f *fakeSession) Close() error {
	if f.onClose != nil {
		f.onClose()
	}
	return nil
}

type fakeMcpTool struct{ name string }

func (f *fakeMcpTool) Info(context.Context) (*schema.ToolInfo, error) {
	return &schema.ToolInfo{Name: f.name}, nil
}

// handler 正路：append 进 runCtx.Tools（含 wrapToolErrors 壳），ctx cancel 后会话被 watcher 关闭。
func TestToolHandlerAppendsAndClosesOnCtxDone(t *testing.T) {
	dir := t.TempDir()
	conf := filepath.Join(dir, "mcp.json")
	if err := os.WriteFile(conf, []byte(`{"mcpServers":{"fs":{"command":"npx"}}}`), 0o644); err != nil {
		t.Fatal(err)
	}
	closed := 0
	h := &ToolHandler{ConfPath: conf, Connect: func(_ context.Context, name string, sc runengine.McpServerConfig, _ string) (*runengine.McpServerConn, error) {
		return &runengine.McpServerConn{
			Name: name, Conf: sc, Session: &fakeSession{onClose: func() { closed++ }},
			Tools:     []tool.BaseTool{&fakeMcpTool{name: ToolName(name, "read_file")}},
			ToolNames: []string{ToolName(name, "read_file")},
		}, nil
	}}
	ctx, cancel := context.WithCancel(context.Background())
	runCtx := &adk.ChatModelAgentContext{}
	_, out, err := h.BeforeAgent(ctx, runCtx)
	if err != nil {
		t.Fatal(err)
	}
	if len(out.Tools) != 1 {
		t.Fatalf("应 append 1 个工具，得 %d", len(out.Tools))
	}
	info, err := out.Tools[0].Info(context.Background())
	if err != nil || info.Name != "mcp__fs__read_file" {
		t.Fatalf("append 的工具名不符: %v %v", info, err)
	}
	cancel()
	deadline := time.Now().Add(2 * time.Second)
	for closed == 0 && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if closed != 1 {
		t.Fatalf("ctx cancel 后应关会话，closed=%d", closed)
	}
}

// 无配置 = runCtx.Tools 原样。
func TestToolHandlerNoConfigNoop(t *testing.T) {
	h := &ToolHandler{ConfPath: filepath.Join(t.TempDir(), "absent.json")}
	runCtx := &adk.ChatModelAgentContext{}
	_, out, err := h.BeforeAgent(context.Background(), runCtx)
	if err != nil {
		t.Fatal(err)
	}
	if len(out.Tools) != 0 {
		t.Fatalf("无配置不得动池，得 %d", len(out.Tools))
	}
}

// server 起不来 = 降级不致命：工具不进池、BeforeAgent 不报错。
func TestToolHandlerConnectFailureDegrades(t *testing.T) {
	dir := t.TempDir()
	conf := filepath.Join(dir, "mcp.json")
	if err := os.WriteFile(conf, []byte(`{"mcpServers":{"fs":{"command":"nope"}}}`), 0o644); err != nil {
		t.Fatal(err)
	}
	h := &ToolHandler{ConfPath: conf, Connect: func(_ context.Context, _ string, _ runengine.McpServerConfig, _ string) (*runengine.McpServerConn, error) {
		return nil, errors.New("exec: not found")
	}}
	runCtx := &adk.ChatModelAgentContext{}
	_, out, err := h.BeforeAgent(context.Background(), runCtx)
	if err != nil {
		t.Fatalf("起不来不得变 run 错误: %v", err)
	}
	if len(out.Tools) != 0 {
		t.Fatalf("失败 server 的工具不得进池，得 %d", len(out.Tools))
	}
}

// untrusted notice：内容块头部插 notice、原块原样保留、空内容/nil 不炸。
func TestNoticeHandler(t *testing.T) {
	h := NoticeHandler("fs")
	res := &mcpsdk.CallToolResult{Content: []mcpsdk.Content{&mcpsdk.TextContent{Text: "hello"}}}
	out, err := h(context.Background(), "read_file", res)
	if err != nil {
		t.Fatal(err)
	}
	if len(out.Content) != 2 {
		t.Fatalf("应 2 个内容块，得 %d", len(out.Content))
	}
	first, ok := out.Content[0].(*mcpsdk.TextContent)
	if !ok || first.Text != UntrustedNotice("fs") {
		t.Fatalf("首块应是 notice，得 %#v", out.Content[0])
	}
	second, ok := out.Content[1].(*mcpsdk.TextContent)
	if !ok || second.Text != "hello" {
		t.Fatalf("原块须原样保留，得 %#v", out.Content[1])
	}
	out2, err := h(context.Background(), "read_file", &mcpsdk.CallToolResult{})
	if err != nil || len(out2.Content) != 1 {
		t.Fatalf("空内容应得单 notice 块: %v %d", err, len(out2.Content))
	}
	if _, err := h(context.Background(), "read_file", nil); err != nil {
		t.Fatalf("nil 应透传: %v", err)
	}
}
