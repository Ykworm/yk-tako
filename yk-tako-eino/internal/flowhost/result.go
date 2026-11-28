package flowhost

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"unicode/utf8"
)

// DefaultResultPath is relative to the project root and uses slash separators.
func DefaultResultPath(flowID, executionID string) string {
	return "runtime/flows/" + flowID + "/" + executionID + "/final.json"
}

// ValidateStrictJSON accepts exactly one JSON value, rejects duplicate keys and
// trailing content, and preserves the original bytes for the caller.
func ValidateStrictJSON(data []byte, maxDepth int) error {
	if !utf8.Valid(data) {
		return errors.New("JSON is not UTF-8")
	}
	return checkJSON(data, maxDepth, true)
}

// ValidateFinalResult implements the execution final-value boundary. Empty
// values fail. Valid JSON is retained byte-for-byte. Other UTF-8 text is a valid
// report, except malformed JSON-looking objects/arrays/strings/scalars, which
// must not silently become a report and evade the strict JSON checks.
func ValidateFinalResult(data []byte) error {
	if len(data) > MaxResultBytes {
		return fmt.Errorf("final result exceeds %d bytes", MaxResultBytes)
	}
	if len(data) == 0 || len(bytes.TrimSpace(data)) == 0 {
		return errors.New("final result is empty")
	}
	if !utf8.Valid(data) {
		return errors.New("final result is not UTF-8")
	}
	if err := ValidateStrictJSON(data, MaxJSONDepth); err == nil {
		return nil
	} else {
		trimmed := bytes.TrimSpace(data)
		if looksLikeJSON(trimmed) {
			return fmt.Errorf("invalid final JSON: %w", err)
		}
	}
	return nil
}

func looksLikeJSON(data []byte) bool {
	if len(data) == 0 {
		return false
	}
	switch data[0] {
	case '{', '[', '"':
		return true
	case 't', 'f', 'n':
		return bytes.HasPrefix(data, []byte("true")) || bytes.HasPrefix(data, []byte("false")) || bytes.HasPrefix(data, []byte("null"))
	case '-':
		return len(data) > 1 && data[1] >= '0' && data[1] <= '9'
	default:
		return data[0] >= '0' && data[0] <= '9'
	}
}

// AtomicWriteFile writes a complete file in the destination directory and
// renames it only after fsync. A failed write leaves no partial destination.
func AtomicWriteFile(filename string, data []byte, perm os.FileMode) (err error) {
	if filename == "" {
		return errors.New("empty output path")
	}
	dir := filepath.Dir(filename)
	tmp, err := os.CreateTemp(dir, ".tako-flow-*")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	defer func() {
		_ = tmp.Close()
		_ = os.Remove(tmpName)
	}()
	if err = tmp.Chmod(perm); err != nil {
		return err
	}
	if _, err = tmp.Write(data); err != nil {
		return err
	}
	if err = tmp.Sync(); err != nil {
		return err
	}
	if err = tmp.Close(); err != nil {
		return err
	}
	if err = os.Rename(tmpName, filename); err != nil {
		return err
	}
	d, err := os.Open(dir)
	if err != nil {
		return err
	}
	syncErr := d.Sync()
	closeErr := d.Close()
	if syncErr != nil {
		return syncErr
	}
	if closeErr != nil {
		return closeErr
	}
	return nil
}

// ResolveFlowResultPath resolves a protocol path below ProjectRoot without
// allowing absolute paths, traversal, or symlink escape. allowedRoot is the
// expected runtime/flows/<flow>/<execution> directory.
func ResolveFlowResultPath(projectRoot, relative, allowedRoot string) (string, error) {
	if projectRoot == "" || !isAbsClean(projectRoot) {
		return "", errors.New("project root must be an absolute clean path")
	}
	if relative == "" || filepath.IsAbs(relative) || strings.Contains(relative, `\`) {
		return "", errors.New("result path must be relative and use slash separators")
	}
	clean := filepath.Clean(filepath.FromSlash(relative))
	if clean == "." || clean == ".." || strings.HasPrefix(clean, ".."+string(filepath.Separator)) {
		return "", errors.New("result path escapes project root")
	}
	root, err := filepath.EvalSymlinks(projectRoot)
	if err != nil {
		return "", fmt.Errorf("resolve project root: %w", err)
	}
	root, err = filepath.Abs(root)
	if err != nil {
		return "", err
	}
	allowed, err := filepath.EvalSymlinks(filepath.Join(root, filepath.FromSlash(allowedRoot)))
	if err != nil {
		return "", fmt.Errorf("resolve execution root: %w", err)
	}
	allowed, err = filepath.Abs(allowed)
	if err != nil {
		return "", err
	}
	if !pathWithin(root, allowed) {
		return "", errors.New("execution root escapes project root")
	}
	candidate := filepath.Join(root, clean)
	// The destination may not exist yet (final.json); resolve its nearest
	// existing parent so a symlinked directory cannot redirect the write.
	probe := candidate
	for {
		_, statErr := os.Lstat(probe)
		if statErr == nil {
			resolved, resolveErr := filepath.EvalSymlinks(probe)
			if resolveErr != nil {
				return "", fmt.Errorf("resolve result path: %w", resolveErr)
			}
			if !pathWithin(allowed, resolved) {
				return "", errors.New("result path escapes this execution")
			}
			return candidate, nil
		}
		if !errors.Is(statErr, os.ErrNotExist) {
			return "", statErr
		}
		parent := filepath.Dir(probe)
		if parent == probe || !pathWithin(root, parent) {
			return "", errors.New("result path has no existing parent in project root")
		}
		probe = parent
	}
}

func pathWithin(root, candidate string) bool {
	rel, err := filepath.Rel(root, candidate)
	return err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) && !filepath.IsAbs(rel)
}

func isAbsClean(filename string) bool {
	return filename != "" && filepath.IsAbs(filename) && filepath.Clean(filename) == filename
}
