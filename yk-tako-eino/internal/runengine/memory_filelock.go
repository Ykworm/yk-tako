package runengine

import "context"

// lockMemoryFile 取记忆文件的写锁。迁移工具直接调它。
// 运行中的写入走记忆内核的 FileOps.Lock，宿主实现与这里同一套：
// ctx 上有写锁提供者就用它，否则本机 flock。
func lockMemoryFile(ctx context.Context, root, key string) (func(), error) {
	if locker := fileLockerFrom(ctx); locker != nil {
		return locker.Lock(ctx, []string{key})
	}
	return lockPathsCtx(ctx, lockDirFor(ctx, root), []string{key})
}
