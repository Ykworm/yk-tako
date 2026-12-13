package runengine

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"os"
)

// ── 文件遍历与哈希 ──────────────────────────────────────────────────────────

// hashFile 读普通文件算 SHA-256 与大小。
func hashFile(path string) (string, int64, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", 0, err
	}
	defer f.Close()
	h := sha256.New()
	n, err := io.Copy(h, f)
	if err != nil {
		return "", 0, err
	}
	return hex.EncodeToString(h.Sum(nil)), n, nil
}

// hashFileIfExists 返回 (sha, exists, err)；不存在 = ("", false, nil)；非普通文件按错误。
func hashFileIfExists(path string) (string, bool, error) {
	info, err := os.Stat(path)
	if os.IsNotExist(err) {
		return "", false, nil
	}
	if err != nil {
		return "", false, err
	}
	if !info.Mode().IsRegular() {
		return "", true, fmt.Errorf("路径不是普通文件：%s", path)
	}
	sha, _, err := hashFile(path)
	return sha, true, err
}

// HashFile 读普通文件算 SHA-256 与大小（项目迁移等域用）。
func HashFile(path string) (string, int64, error) { return hashFile(path) }

// HashFileIfExists 返回 (sha, exists, err)；不存在 = ("", false, nil)。
func HashFileIfExists(path string) (string, bool, error) { return hashFileIfExists(path) }
