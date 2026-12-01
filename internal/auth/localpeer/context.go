// Package localpeer carries kernel-authenticated connection identity, never
// identity supplied by an HTTP request. Only the private Unix listener uses it.
package localpeer

import "context"

type contextKey struct{}

// Authenticated reports a successful same-effective-UID Unix peer check.
func Authenticated(ctx context.Context) bool {
	trusted, _ := ctx.Value(contextKey{}).(bool)
	return trusted
}
