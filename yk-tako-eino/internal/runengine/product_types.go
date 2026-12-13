package runengine

import (
	"log"
	"os"
	"path/filepath"
	"time"
)

type workspaceBody struct {
	ID   string `json:"id"`
	Name string `json:"name"`
	// Icon：用户挑的 emoji 标记（icons.go 白名单）；空串 = 没设图标，展示方不占位。
	Icon       string    `json:"icon"`
	CreatedAt  time.Time `json:"createdAt"`
	Visibility string    `json:"visibility"`
	Owner      bool      `json:"owner"`
	// IsDefault 标记这是「当前租户 × 这个用户」的默认项目。默认项目不可删
	//（doc/37 的 114005）——页面据此把「删除 / 重命名」藏起来，别让用户点一个必然失败的按钮。
	IsDefault bool `json:"isDefault"`
	// UpdatedAt 是 touched_at（建/改名/换图标刷新，见 pgstore.go 的 Workspace）：前端拿它把
	// 最近动过的项目排前面。加在字段序最后，不动既有字段序。
	UpdatedAt time.Time `json:"updatedAt"`
}
type workspaceData struct {
	Workspace workspaceBody `json:"workspace"`
}
type workspaceListData struct {
	Workspaces []workspaceBody `json:"workspaces"`
}

// fileEntry 是列目录的一行：目录只给名字与种类，文件额外给字节数与修改时间。
// size / modifiedAt 用指针 + omitempty：目录没有这两个字段（不是 0），空文件要有 size:0。
type fileEntry struct {
	Name       string     `json:"name"`
	Kind       string     `json:"kind"`
	Size       *int64     `json:"size,omitempty"`
	ModifiedAt *time.Time `json:"modifiedAt,omitempty"`
}
type workspaceFilesData struct {
	Path    string      `json:"path"`
	Entries []fileEntry `json:"entries"`
}

var workspaceInternalDirs = map[string]bool{".media": true, ".tako": true}

func removeSessionSystemArchives(root, tenantID string, id SessionID) {
	dir, err := SessionDir(root, tenantID, id)
	if err != nil {
		log.Printf("DELETE session %s: %v", id, err)
		return
	}
	for _, name := range []string{".tako", ".media"} {
		if err := os.RemoveAll(filepath.Join(dir, name)); err != nil {
			log.Printf("DELETE session %s %s: %v", id, name, err)
		}
	}
}

// RemoveSessionSystemArchives 是 removeSessionSystemArchives 的导出名（控制面删会话用）。
func RemoveSessionSystemArchives(root, tenantID string, id SessionID) {
	removeSessionSystemArchives(root, tenantID, id)
}
