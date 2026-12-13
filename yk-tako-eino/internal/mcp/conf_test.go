package mcp

import (
	"path/filepath"
	"strings"
	"testing"
)

func TestLoadConfigMissingFile(t *testing.T) {
	cfg, err := LoadConfig(filepath.Join(t.TempDir(), "absent.json"))
	if err != nil {
		t.Fatalf("文件不存在应视同无配置，得 err: %v", err)
	}
	if len(cfg.McpServers) != 0 {
		t.Fatalf("应得空名单，得 %v", cfg.McpServers)
	}
}

func TestParseConfigOk(t *testing.T) {
	cfg, err := ParseConfig([]byte(`{"mcpServers":{"fs":{"command":"npx","args":["-y","@modelcontextprotocol/server-filesystem","./workspace"],"env":{}}}}`))
	if err != nil {
		t.Fatalf("合法配置应载入，得 err: %v", err)
	}
	sc, ok := cfg.McpServers["fs"]
	if !ok {
		t.Fatalf("缺 server fs")
	}
	if sc.Command != "npx" || len(sc.Args) != 3 {
		t.Fatalf("command/args 未按原样载入: %+v", sc)
	}
}

func TestParseConfigEmptyServers(t *testing.T) {
	cfg, err := ParseConfig([]byte(`{"mcpServers":{}}`))
	if err != nil {
		t.Fatalf("空名单不是错误，得 err: %v", err)
	}
	if len(cfg.McpServers) != 0 {
		t.Fatalf("应得空名单")
	}
}

func TestParseConfigRejectsUnknownKey(t *testing.T) {
	_, err := ParseConfig([]byte(`{"mcpServers":{"fs":{"command":"npx","transport":"stdio"}}}`))
	if err == nil {
		t.Fatal("未知键须拒载")
	}
	if !strings.Contains(err.Error(), "command/args/env") {
		t.Fatalf("报错应列出已知键，得: %v", err)
	}
}

func TestParseConfigRejectsBadShortName(t *testing.T) {
	_, err := ParseConfig([]byte(`{"mcpServers":{"FS":{"command":"npx"}}}`))
	if err == nil {
		t.Fatal("坏短名须拒载")
	}
	if !strings.Contains(err.Error(), `短名 "FS" 不合法`) {
		t.Fatalf("报错应带短名与规则，得: %v", err)
	}
}

func TestParseConfigRejectsMissingCommand(t *testing.T) {
	_, err := ParseConfig([]byte(`{"mcpServers":{"fs":{}}}`))
	if err == nil {
		t.Fatal("缺 command 须拒载")
	}
	if !strings.Contains(err.Error(), "缺必填字段 command") {
		t.Fatalf("报错应点名 command，得: %v", err)
	}
}

func TestToolNameNoCollision(t *testing.T) {
	if ToolName("fs", "read_file") == "read_file" {
		t.Fatal("mcp 名不得与一手工具名同形")
	}
	if ToolName("fs", "x") == ToolName("bar", "x") {
		t.Fatal("不同 server 的同名工具必须不同名")
	}
	if !strings.HasPrefix(ToolName("fs", "x"), "mcp__fs__") {
		t.Fatal("拼装点格式漂移")
	}
}
