// media_test.go 是内核侧的媒体接缝钉子：GET /api/media 端点三路（200 逐字节 / 越界 400 /
// 缺失 404）、ModelMessage.MediaTokens 不进 JSON 但计入 countInput、TAKO_MEDIA_SEND=off 不挂包壳。
// 媒体域自己的行为（落盘、占位、还原、计价）在 internal/media 的测试里；这里的用例经注入点
// 用到媒体域（media_link_test.go 在 init 里装配），走的是与生产同一条接缝。
package runengine

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"image"
	"image/color"
	"image/draw"
	"image/png"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/cloudwego/eino/adk"
	"github.com/cloudwego/eino/schema"
	"github.com/gin-gonic/gin"
)

func testPNG(t *testing.T, w, h int) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	draw.Draw(img, img.Bounds(), &image.Uniform{C: color.RGBA{R: 255, A: 255}}, image.Point{}, draw.Src)
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatalf("encode png: %v", err)
	}
	return buf.Bytes()
}

func shaOf(raw []byte) string {
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:])
}

// A2 翻案后图与 token 准入线彻底解耦：图的硬上限（白名单/张数/单文件字节）就是图唯一的门，
// 归媒体域测；本组只钉内核这一侧——图片 token 计入长度估算、但不进落库面的 JSON。
func TestCountInputMediaTokens(t *testing.T) {
	counter := fakeCounter{f: func(s string) int { return len([]rune(s)) }}
	row := ModelMessage{Role: "user", Text: "hello"}
	base := countInput(counter, "sys", []ModelMessage{row})
	row.MediaTokens = 422
	if got := countInput(counter, "sys", []ModelMessage{row}); got != base+422 {
		t.Fatalf("countInput = %d, want %d", got, base+422)
	}
	raw, err := json.Marshal(row)
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(raw, []byte("MediaTokens")) || bytes.Contains(raw, []byte("422")) {
		t.Fatalf("图片 token 进了 JSON: %s", raw)
	}
}

func TestGetMediaEndpoint(t *testing.T) {
	root := t.TempDir()
	raw := []byte{0x89, 0x50, 0x4E, 0x47, 0x0D, 0x0A}
	if err := os.MkdirAll(filepath.Join(root, ".media"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, ".media", "abc123.png"), raw, 0o644); err != nil {
		t.Fatal(err)
	}
	s := &Server{mediaRoot: root}
	gin.SetMode(gin.TestMode)

	call := func(url string) *httptest.ResponseRecorder {
		w := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(w)
		c.Request = httptest.NewRequest(http.MethodGet, url, nil)
		s.getMedia(c)
		return w
	}

	if w := call("/api/media?path=.media/abc123.png"); w.Code != http.StatusOK || w.Body.String() != string(raw) || w.Header().Get("Content-Type") != "image/png" {
		t.Fatalf("金路径应逐字节回流: code=%d body=%q mime=%q", w.Code, w.Body.String(), w.Header().Get("Content-Type"))
	}
	if w := call("/api/media?path=../.env"); w.Code != http.StatusBadRequest {
		t.Fatalf("越界应 400: code=%d", w.Code)
	}
	if w := call("/api/media?path=.media/absent.png"); w.Code != http.StatusNotFound {
		t.Fatalf("缺失应 404: code=%d", w.Code)
	}
	if w := call("/api/media"); w.Code != http.StatusBadRequest {
		t.Fatalf("缺 path 应 400: code=%d", w.Code)
	}
}

func TestGetMediaReadsRuntimePrefix(t *testing.T) {
	ctx := context.Background()
	store := newTestStore(t, testLease, testTTL)
	root := t.TempDir()
	ws, err := store.CreateWorkspace(ctx, testOwner.TenantID, testOwner.UserID, "runtime media")
	if err != nil {
		t.Fatal(err)
	}
	_, runtimeDir, err := EnsureProjectLayout(root, testOwner.TenantID, ws.ID)
	if err != nil {
		t.Fatal(err)
	}
	resultPath := filepath.Join(runtimeDir, "flows", "fl_x", "fe_x", "calls", "fc_x", "result.json")
	if err := os.MkdirAll(filepath.Dir(resultPath), 0o755); err != nil {
		t.Fatal(err)
	}
	want := []byte(`{"ok":true}`)
	if err := os.WriteFile(resultPath, want, 0o644); err != nil {
		t.Fatal(err)
	}
	s := &Server{store: store, mediaRoot: root}
	gin.SetMode(gin.TestMode)
	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	c.Set("tako.principal", testOwner)
	c.Request = httptest.NewRequest(http.MethodGet, "/api/media?path=workspaces/"+ws.ID+"/runtime/flows/fl_x/fe_x/calls/fc_x/result.json", nil)
	s.getMedia(c)
	if w.Code != http.StatusOK || w.Body.String() != string(want) {
		t.Fatalf("runtime/ 路径应回流字节: code=%d body=%q", w.Code, w.Body.String())
	}
}

// TestMediaSendOff 钉 handler 链的装配：TAKO_MEDIA_SEND=off 时链长不变（模型看到的输入与
// 没做发送侧时逐字节相同）；开时在原位追加一层媒体包壳——包壳由媒体域造，内核不 import 它，
// 所以按包路径认。
func TestMediaSendOff(t *testing.T) {
	marker := &journalWrapHandler{BaseChatModelAgentMiddleware: &adk.BaseChatModelAgentMiddleware{}}
	off := withMediaRestore([]adk.ChatModelAgentMiddleware{marker}, false, nil, t.TempDir())
	if len(off) != 1 || off[0] != marker {
		t.Fatalf("TAKO_MEDIA_SEND=off 时不应追加媒体包壳，链长 %d", len(off))
	}
	on := withMediaRestore([]adk.ChatModelAgentMiddleware{marker}, true, nil, t.TempDir())
	if len(on) != 2 {
		t.Fatalf("开时链长 = %d, want 2", len(on))
	}
	if pkg := reflect.TypeOf(on[1]).Elem().PkgPath(); !strings.HasSuffix(pkg, "internal/media") {
		t.Fatalf("开时应挂媒体域的包壳，得到 %T（包 %s）", on[1], pkg)
	}

	raw := testPNG(t, 4, 4)
	line := MediaReceiptPlaceholder("a.png", "image/png", len(raw), shaOf(raw))
	text := "看\n" + line
	input := []*schema.Message{schema.UserMessage(text)}
	stub := &stubChatModel{chunks: []*schema.Message{schema.AssistantMessage("ok", nil)}}
	sr, err := stub.Stream(context.Background(), input)
	if err != nil {
		t.Fatal(err)
	}
	if got := drainStream(t, sr); len(got) != 1 || got[0] != "ok" {
		t.Fatalf("未挂包壳的模型应直接看到原输入并正常回复: %v", got)
	}
	if len(stub.inputs) != 1 || stub.inputs[0][0] != input[0] || stub.inputs[0][0].Content != text {
		t.Fatal("没挂包壳时模型输入应与占位逐字节相同")
	}
}
