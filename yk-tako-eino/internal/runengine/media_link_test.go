package runengine_test

// media_link_test.go — 媒体域迁出后，内核包内测试（package runengine）要经注入点用到媒体域。
// 内核测试不能 import 媒体域（媒体域 import 内核 → 导入环），所以接线放在同目录的外部测试包里：
// go test 会把两个包编进同一个测试二进制，外部包的 init 先于任何测试函数跑完，
// 包内测试看到的注入点与生产（app 的 init）装配的是同一组。
// 样板同 memory_link_test.go。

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
