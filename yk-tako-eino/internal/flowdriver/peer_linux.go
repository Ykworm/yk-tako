//go:build linux

package flowdriver

import (
	"context"
	"fmt"
	"net"
	"syscall"

	"golang.org/x/sys/unix"
)

type unixPeerKey struct{}

// WithUnixPeer 把内核连接放进请求上下文；net/http.RemoteAddr 不足以取得 SO_PEERCRED。
func WithUnixPeer(ctx context.Context, conn net.Conn) context.Context {
	return context.WithValue(ctx, unixPeerKey{}, conn)
}

// UnixPeerPID 只接受内核提供的 SO_PEERCRED，不读取 env/argv 自称的 PID。
func UnixPeerPID(ctx context.Context) (int, error) {
	conn, ok := ctx.Value(unixPeerKey{}).(*net.UnixConn)
	if !ok {
		return 0, fmt.Errorf("not a unix connection")
	}
	raw, err := conn.SyscallConn()
	if err != nil {
		return 0, err
	}
	var credential *unix.Ucred
	var sockErr error
	if err := raw.Control(func(fd uintptr) {
		credential, sockErr = unix.GetsockoptUcred(int(fd), unix.SOL_SOCKET, unix.SO_PEERCRED)
	}); err != nil {
		return 0, err
	}
	if sockErr != nil {
		return 0, sockErr
	}
	if credential == nil || credential.Pid <= 0 {
		return 0, fmt.Errorf("missing peer pid")
	}
	return int(credential.Pid), nil
}

func ProcessGroupID(pid int) (int, error) {
	pgid, err := syscall.Getpgid(pid)
	if err != nil {
		return 0, err
	}
	return pgid, nil
}
