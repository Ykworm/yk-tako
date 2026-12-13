// pathfs.go 是通用路径 / 目录工具（结构重组第 4 步前置断环）。
//
// 这些函数原先散落在技能文件里（skilltools / skillinstall / skills_scan），
// 但沙箱与工具根也在用——放错文件造出了「沙箱 → 技能」的假环。
// 挪到内核底座后，技能与沙箱都引用这里；文件围栏域落地后再考虑是否再搬一次。
package runengine

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// pathWithin 判定 target 是否落在 root 内（两侧都应是 EvalSymlinks 之后的真实路径）。
// rel=="." 也算在内（目标就是根自己）；`..` 前缀才是出界。
func pathWithin(root, target string) bool {
	rel, err := filepath.Rel(root, target)
	if err != nil {
		return false
	}
	return rel == "." || (rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)))
}

// PathWithin 是 pathWithin 的导出薄封装（沙箱域与文件围栏跨包用）。
func PathWithin(root, target string) bool { return pathWithin(root, target) }

// trashPath 造一个不撞的回收目录：`.trash/<name>-<unixnano>/`。
// 回收而不是直接删：rename 是原子的、rm -rf 不是；「装错了立刻还能捞回来」也靠它。
func trashPath(root, name string) string {
	return filepath.Join(root, ".trash", fmt.Sprintf("%s-%d", name, time.Now().UnixNano()))
}

// skillTrashPath 保留旧名：技能安装路径仍按这个名字调用（行为与 trashPath 相同）。
func skillTrashPath(root, name string) string { return trashPath(root, name) }

// moveAsideToTrash 把根下的同名片先挪进回收目录。
//
// 目录形态与平铺形态都挪：旧条目可能是手工拷进来的 `<name>.md`，只挪目录会留下
// 「新目录装好了、旧平铺文件还在」——两者同名，扫描会按路径序把其中一个判成 invalid。
// 返回是否真的挪了东西（没有旧东西时什么都不建，免得垃圾目录堆积）。
func moveAsideToTrash(root, name string) (bool, error) {
	dirPath := filepath.Join(root, name)
	flatPath := filepath.Join(root, name+".md")
	var targets []string
	if _, err := os.Lstat(dirPath); err == nil {
		targets = append(targets, dirPath)
	}
	if _, err := os.Lstat(flatPath); err == nil {
		targets = append(targets, flatPath)
	}
	if len(targets) == 0 {
		return false, nil
	}
	trash := trashPath(root, name)
	if err := os.MkdirAll(trash, 0o755); err != nil {
		return false, err
	}
	for _, target := range targets {
		if err := os.Rename(target, filepath.Join(trash, filepath.Base(target))); err != nil {
			return false, err
		}
	}
	return true, nil
}

// MoveAsideToTrash 是 moveAsideToTrash 的导出薄封装。
func MoveAsideToTrash(root, name string) (bool, error) { return moveAsideToTrash(root, name) }

// dirBytes 数一个目录里所有普通文件的字节之和。
// 平铺形态没有目录，entryPath 指向 <name>.md，这时数那个文件自己。
func dirBytes(dirPath string) int64 {
	var total int64
	_ = filepath.WalkDir(dirPath, func(path string, d os.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		if d.IsDir() {
			return nil
		}
		if info, err := d.Info(); err == nil && info.Mode().IsRegular() {
			total += info.Size()
		}
		return nil
	})
	return total
}

// DirBytes 是 dirBytes 的导出薄封装。
func DirBytes(dirPath string) int64 { return dirBytes(dirPath) }
