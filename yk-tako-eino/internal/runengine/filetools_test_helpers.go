package runengine

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/cloudwego/eino/components/tool"
)

func writeToolFor(t *testing.T, root string) tool.InvokableTool {
	t.Helper()
	raw, err := NewWriteFileTool(root)
	if err != nil {
		t.Fatal(err)
	}
	return raw.(tool.InvokableTool)
}

func readToolFor(t *testing.T, root string) tool.InvokableTool {
	t.Helper()
	raw, err := NewReadFileTool(root)
	if err != nil {
		t.Fatal(err)
	}
	return raw.(tool.InvokableTool)
}

func tempFilesIn(t *testing.T, dir string) []string {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), ".tako-tmp-") {
			out = append(out, filepath.Join(dir, e.Name()))
		}
	}
	return out
}
