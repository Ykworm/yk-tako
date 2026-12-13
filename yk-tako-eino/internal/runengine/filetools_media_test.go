package runengine

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/cloudwego/eino/components/tool"
)

func TestFirstPartyFileEffectsPassLint(t *testing.T) {
	if err := lintFileEffects(firstPartyFileEffects); err != nil {
		t.Fatal(err)
	}
}

func TestReadMediaFileTool(t *testing.T) {
	root := t.TempDir()
	pngBytes := []byte{0x89, 0x50, 0x4e, 0x47, 0x0d, 0x0a, 0x1a, 0x0a}
	if err := os.WriteFile(filepath.Join(root, "pic.png"), pngBytes, 0o644); err != nil {
		t.Fatal(err)
	}
	raw, err := NewReadMediaFileTool(nil, root)
	if err != nil {
		t.Fatal(err)
	}
	inv, ok := raw.(tool.InvokableTool)
	if !ok {
		t.Fatalf("type %T", raw)
	}
	out, err := inv.InvokableRun(context.Background(), `{"path":"pic.png"}`)
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(pngBytes)
	want := MediaReceiptPlaceholder("pic.png", "image/png", len(pngBytes), hex.EncodeToString(sum[:]))
	if strings.TrimSpace(out) != strings.TrimSpace(want) {
		t.Fatalf("got %q want %q", out, want)
	}
}
