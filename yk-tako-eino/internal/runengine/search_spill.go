package runengine

import (
	"context"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"strings"
)

// spillIfTruncated 是截断落盘出口（H3，doc/21 §3.2）：真丢行时把不设上限的全文写进
// 运行资源区（项目 runtime/tmp/search 或纯会话 .tako/search）的 <runId>_<n>.md，内联结果在
// 「其余命中已截断。」之后加一行路径；写失败静默退化（不加路径行，其余字节与落盘机制存在前相同）。
// 无截断 = 原样返回，不碰文件系统。
func spillIfTruncated(ctx context.Context, inline, full string, truncated bool, workspace string, box *noteBox) string {
	if !truncated {
		return inline
	}
	rel, ok := SpillSearchResult(ctx, workspace, box, full)
	if !ok {
		return inline
	}
	return inline + "\n完整结果已写入 " + rel + "。"
}

// spillSearchResult 把完整渲染写进运行资源区的 search/ 下（n = noteBox 每 run 计数器顺编；
// 主/子代理共用同一份 noteBox = 同序列天然不撞）。一次一写：O_EXCL 撞名即视为写失败；
// 路径闸复用 resolveInWorkspace，MkdirAll / 打开 / 写入任一步失败都返回 ok=false
// （doc/21 §3.2：写失败不报错，退化为纯截断行为）。
func SpillSearchResult(ctx context.Context, workspace string, box *noteBox, full string) (string, bool) {
	return SpillNote(ctx, workspace, box, ".tako/search", full)
}

// spillNote 是两类落盘的共同实现（doc/21 的搜索截断、doc/57 的整页抓取）：subdir 是逻辑
// 路径（.tako/search、.tako/fetch），物理落点由 runtimeOutputDir 决定（doc/76 §6.1）。
func SpillNote(ctx context.Context, workspace string, box *noteBox, subdir, full string) (string, bool) {
	kind := strings.TrimPrefix(subdir, ".tako/")
	physDir, relDir := RuntimeOutputDir(ctx, workspace, kind)
	name := fmt.Sprintf("%s_%d.md", box.Run, box.TickSpill())
	fullPath, err := resolveInWorkspace(physDir, name)
	if err != nil {
		log.Printf("spillNote: resolve %s/%s: %v", relDir, name, err)
		return "", false
	}
	if err := os.MkdirAll(filepath.Dir(fullPath), 0o755); err != nil {
		log.Printf("spillNote: mkdir %s: %v", physDir, err)
		return "", false
	}
	f, err := os.OpenFile(fullPath, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644)
	if err != nil {
		log.Printf("spillNote: open %s: %v", fullPath, err)
		return "", false
	}
	if _, err := f.WriteString(full); err != nil {
		f.Close()
		log.Printf("spillNote: write %s: %v", fullPath, err)
		return "", false
	}
	if err := f.Close(); err != nil {
		log.Printf("spillNote: close %s: %v", fullPath, err)
		return "", false
	}
	return relDir + "/" + name, true
}
