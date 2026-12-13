package app

// media.go — 组合根接线：把媒体域（internal/media）指到内核的五个注入点上。
// 内核不 import 媒体域（nil = 未装配），所以装配只发生在这里；内核自己的包内测试
// 在 runengine/media_link_test.go 里按同款接线。

import (
	"yk-tako-eino/internal/media"
	"yk-tako-eino/internal/runengine"
)

func init() {
	runengine.IngestImagesAt = media.IngestImagesAt
	runengine.ParseSessionMediaPath = media.ParseSessionMediaPath
	runengine.MediaReceiptPlaceholder = media.MediaReceiptPlaceholder
	runengine.AnnotateMediaTokens = media.AnnotateMediaTokens
	runengine.NewMediaRestoreHandler = media.NewRestoreHandler
}

// ClearSessionMedia 删掉租户会话目录下的旧 .media（入口只经组合根，不直接碰域包）。
func ClearSessionMedia(root string) (int, error) { return media.ClearSessionMedia(root) }
