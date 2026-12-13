package memoryhost

import "context"

import "yk-tako-eino/internal/runengine"

// lockMemoryFile 取记忆文件的写锁。迁移工具与 MemoryLock 共用。
func lockMemoryFile(ctx context.Context, root, key string) (func(), error) {
	if locker := runengine.FileLockerFrom(ctx); locker != nil {
		return locker.Lock(ctx, []string{key})
	}
	return runengine.LockPathsCtx(ctx, runengine.LockDirFor(ctx, root), []string{key})
}
