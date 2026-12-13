package mcp

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"regexp"
	"sort"

	"yk-tako-eino/internal/runengine"
)

// 短名是 mcp__<短名>__<工具名> 三段式的中段（doc/33 §4.1），收窄字符集保证拼出来的工具名无歧义。
var serverNameRe = regexp.MustCompile(`^[a-z0-9_-]+$`)

// LoadConfig 读引擎 cwd 下的 mcp.json（引擎须从 yk-tako-eino/ 起，与 agents/、workspace/ 同级）。
// 每次调用都重读文件——配置真源是文件、改完下一场 run 生效，与 agents 规格扫盘同一惯例；
// 不做进程内缓存，避免「改了配置某处还拿着旧值」的第二真源。
func LoadConfig(path string) (runengine.McpConfig, error) {
	raw, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return runengine.McpConfig{}, nil
	}
	if err != nil {
		return runengine.McpConfig{}, fmt.Errorf("mcp.json 读取失败: %w", err)
	}
	return ParseConfig(raw)
}

// ParseConfig：未知键拒载（DisallowUnknownFields 对齐 agents 规格 KnownFields(true) 的纪律——
// 拼写手误没有「悄悄忽略」的通道），短名与 command 在 parse 层大声报错。
func ParseConfig(raw []byte) (runengine.McpConfig, error) {
	var cfg runengine.McpConfig
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&cfg); err != nil {
		return runengine.McpConfig{}, fmt.Errorf("mcp.json 解析失败（已知键：顶层 mcpServers；server 内 command/args/env）: %w", err)
	}
	for _, name := range SortedServerNames(cfg) {
		sc := cfg.McpServers[name]
		if !serverNameRe.MatchString(name) {
			return runengine.McpConfig{}, fmt.Errorf("mcp.json server 短名 %q 不合法（只允许 a-z 0-9 _ -）", name)
		}
		if sc.Command == "" {
			return runengine.McpConfig{}, fmt.Errorf("mcp.json server %q 缺必填字段 command", name)
		}
	}
	return cfg, nil
}

// SortedServerNames 把 map 键定序：配置无序、响应字节必须有序（同份配置两次请求同字节）。
func SortedServerNames(cfg runengine.McpConfig) []string {
	names := make([]string, 0, len(cfg.McpServers))
	for name := range cfg.McpServers {
		names = append(names, name)
	}
	sort.Strings(names)
	return names
}
