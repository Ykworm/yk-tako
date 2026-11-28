package runengine

import (
	"crypto/sha256"
	"encoding/hex"
	"io"
	"os"
	"strings"
	"sync"
)

var (
	flowBuildOnce sync.Once
	flowBuildID   string
)

func currentFlowBuildID() string {
	flowBuildOnce.Do(func() {
		if configured := strings.TrimSpace(os.Getenv("TAKO_BUILD_ID")); configured != "" {
			flowBuildID = configured
			return
		}
		path, err := os.Executable()
		if err != nil {
			flowBuildID = "unavailable"
			return
		}
		file, err := os.Open(path)
		if err != nil {
			flowBuildID = "unavailable"
			return
		}
		defer file.Close()
		h := sha256.New()
		if _, err := io.Copy(h, file); err != nil {
			flowBuildID = "unavailable"
			return
		}
		flowBuildID = hex.EncodeToString(h.Sum(nil))
	})
	return flowBuildID
}
