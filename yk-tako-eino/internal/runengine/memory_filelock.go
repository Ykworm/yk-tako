package runengine

import "context"

// lockMemoryFile 取记忆文件的写锁（内核回退路径；域装配后走 MemoryLockAt）。
func lockMemoryFile(ctx context.Context, root, key string) (func(), error) {
	if locker := fileLockerFrom(ctx); locker != nil {
		return locker.Lock(ctx, []string{key})
	}
	return lockPathsCtx(ctx, lockDirFor(ctx, root), []string{key})
}
