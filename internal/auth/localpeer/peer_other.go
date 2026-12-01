//go:build !linux

package localpeer

import (
	"context"
	"net"
)

func Supported() bool { return false }

// Unsupported kernels never imply a trusted peer.
func ConnContext(ctx context.Context, _ net.Conn) context.Context {
	return context.WithValue(ctx, contextKey{}, false)
}
