package orchestration

// mediaMimeByExtLocal 与内核 mediaMimeByExt 同值（域不碰未导出 map）。
var mediaMimeByExtLocal = map[string]string{
	".png": "image/png", ".jpg": "image/jpeg", ".jpeg": "image/jpeg",
	".gif": "image/gif", ".webp": "image/webp", ".pdf": "application/pdf",
	".txt": "text/plain", ".md": "text/markdown", ".json": "application/json",
}
