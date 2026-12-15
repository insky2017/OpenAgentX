// Package diagnostics carries a server-generated correlation ID through the
// request's context without retaining headers, payloads or credentials.
package diagnostics

import (
	"context"
	"regexp"
)

type requestIDKey struct{}

var requestIDPattern = regexp.MustCompile(`(?i)^(?:[0-9a-f]{16,64}|[0-9a-f]{8}-(?:[0-9a-f]{4}-){3}[0-9a-f]{12})$`)

// WithRequestID accepts a server-generated UUID or hex ID. Never pass a raw
// client header here, even if it happens to look like a valid ID.
func WithRequestID(ctx context.Context, id string) context.Context {
	if !requestIDPattern.MatchString(id) {
		id = ""
	}
	return context.WithValue(ctx, requestIDKey{}, id)
}

func RequestID(ctx context.Context) string {
	id, _ := ctx.Value(requestIDKey{}).(string)
	return id
}
