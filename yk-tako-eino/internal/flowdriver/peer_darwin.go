//go:build darwin

package flowdriver

import (
	"context"
	"fmt"
	"net"
	"syscall"

	"golang.org/x/sys/unix"
)

type unixPeerKey struct{}

func WithUnixPeer(ctx context.Context, conn net.Conn) context.Context {
	return context.WithValue(ctx, unixPeerKey{}, conn)
}

// LOCAL_PEERPID 由 Darwin 内核返回连接创建者的宿主命名空间 PID。
func UnixPeerPID(ctx context.Context) (int, error) {
	conn, ok := ctx.Value(unixPeerKey{}).(*net.UnixConn)
	if !ok {
		return 0, fmt.Errorf("not a unix connection")
	}
	raw, err := conn.SyscallConn()
	if err != nil {
		return 0, err
	}
	var pid int
	var sockErr error
	if err := raw.Control(func(fd uintptr) {
		pid, sockErr = unix.GetsockoptInt(int(fd), unix.SOL_LOCAL, unix.LOCAL_PEERPID)
	}); err != nil {
		return 0, err
	}
	if sockErr != nil {
		return 0, sockErr
	}
	if pid <= 0 {
		return 0, fmt.Errorf("missing peer pid")
	}
	return pid, nil
}

func ProcessGroupID(pid int) (int, error) {
	pgid, err := syscall.Getpgid(pid)
	if err != nil {
		return 0, err
	}
	return pgid, nil
}
