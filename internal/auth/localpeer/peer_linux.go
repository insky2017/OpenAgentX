//go:build linux

package localpeer

import (
	"context"
	"net"
	"os"
	"syscall"
)

func Supported() bool { return true }

// ConnContext must be installed only on the private control-plane UDS server.
// A missing, closed, foreign-UID or non-Unix connection never grants identity.
func ConnContext(ctx context.Context, connection net.Conn) context.Context {
	trusted := false
	if conn, ok := connection.(*net.UnixConn); ok && conn != nil {
		if raw, err := conn.SyscallConn(); err == nil {
			var credential *syscall.Ucred
			var peerErr error
			controlErr := raw.Control(func(fd uintptr) {
				credential, peerErr = syscall.GetsockoptUcred(int(fd), syscall.SOL_SOCKET, syscall.SO_PEERCRED)
			})
			trusted = controlErr == nil && peerErr == nil && credential != nil &&
				credential.Pid > 0 && credential.Uid != ^uint32(0) && credential.Uid == uint32(os.Geteuid())
		}
	}
	return context.WithValue(ctx, contextKey{}, trusted)
}
