package auth

import (
	"net"
	"net/http"
	"net/netip"
	"strings"
	"sync"
	"time"
)

const (
	DefaultLoginSourceLimit   = 20
	DefaultLoginUsernameLimit = 10
	DefaultLoginWindow        = time.Minute
	DefaultLoginMaxKeys       = 1024
)

type HandlerOptions struct {
	Now               func() time.Time
	TrustProxyHeaders bool
	SourceLimit       int
	UsernameLimit     int
	Window            time.Duration
	MaxTrackedKeys    int
}

type loginRateLimiter struct {
	mu            sync.Mutex
	window        time.Duration
	sourceLimit   int
	usernameLimit int
	maxKeys       int
	sources       map[string][]time.Time
	usernames     map[string][]time.Time
}

func newLoginRateLimiter(options HandlerOptions) *loginRateLimiter {
	window := options.Window
	if window <= 0 {
		window = DefaultLoginWindow
	}
	sourceLimit := options.SourceLimit
	if sourceLimit <= 0 {
		sourceLimit = DefaultLoginSourceLimit
	}
	usernameLimit := options.UsernameLimit
	if usernameLimit <= 0 {
		usernameLimit = DefaultLoginUsernameLimit
	}
	maxKeys := options.MaxTrackedKeys
	if maxKeys <= 0 {
		maxKeys = DefaultLoginMaxKeys
	}
	return &loginRateLimiter{
		window:        window,
		sourceLimit:   sourceLimit,
		usernameLimit: usernameLimit,
		maxKeys:       maxKeys,
		sources:       make(map[string][]time.Time),
		usernames:     make(map[string][]time.Time),
	}
}

func (l *loginRateLimiter) Allow(sourceKey, usernameKey string, now time.Time) (bool, time.Duration) {
	if sourceKey == "" {
		sourceKey = "unknown"
	}
	usernameKey = strings.TrimSpace(usernameKey)
	cutoff := now.Add(-l.window)

	l.mu.Lock()
	defer l.mu.Unlock()

	sourceEvents := pruneBucket(l.sources, sourceKey, cutoff)
	if len(sourceEvents) >= l.sourceLimit {
		return false, retryAfterDuration(sourceEvents[0], l.window, now)
	}
	var userEvents []time.Time
	if usernameKey != "" {
		userEvents = pruneBucket(l.usernames, usernameKey, cutoff)
		if len(userEvents) >= l.usernameLimit {
			return false, retryAfterDuration(userEvents[0], l.window, now)
		}
	}

	ensureBucketCapacity(l.sources, sourceKey, l.maxKeys, cutoff)
	l.sources[sourceKey] = append(sourceEvents, now)

	if usernameKey != "" {
		ensureBucketCapacity(l.usernames, usernameKey, l.maxKeys, cutoff)
		l.usernames[usernameKey] = append(userEvents, now)
	}
	return true, 0
}

func pruneBucket(buckets map[string][]time.Time, key string, cutoff time.Time) []time.Time {
	existing, ok := buckets[key]
	if !ok {
		return nil
	}
	kept := existing[:0]
	for _, ts := range existing {
		if ts.After(cutoff) {
			kept = append(kept, ts)
		}
	}
	if len(kept) == 0 {
		delete(buckets, key)
		return nil
	}
	buckets[key] = kept
	return kept
}

func ensureBucketCapacity(buckets map[string][]time.Time, incomingKey string, maxKeys int, cutoff time.Time) {
	if _, exists := buckets[incomingKey]; exists || len(buckets) < maxKeys {
		return
	}
	for key := range buckets {
		pruneBucket(buckets, key, cutoff)
	}
	for len(buckets) >= maxKeys {
		var oldestKey string
		var oldestSeen time.Time
		first := true
		for key, events := range buckets {
			if len(events) == 0 {
				delete(buckets, key)
				continue
			}
			lastSeen := events[len(events)-1]
			if first || lastSeen.Before(oldestSeen) {
				oldestKey = key
				oldestSeen = lastSeen
				first = false
			}
		}
		if first {
			break
		}
		delete(buckets, oldestKey)
	}
}

func retryAfterDuration(oldest time.Time, window time.Duration, now time.Time) time.Duration {
	remaining := oldest.Add(window).Sub(now)
	if remaining < time.Second {
		return time.Second
	}
	return remaining
}

func retryAfterSeconds(d time.Duration) int {
	seconds := int((d + time.Second - 1) / time.Second)
	if seconds < 1 {
		return 1
	}
	return seconds
}

// clientSourceKey extracts the rate-limit source key. Proxy headers are ignored
// unless explicitly trusted AND the immediate peer is loopback.
func clientSourceKey(r *http.Request, trustProxyHeaders bool) string {
	remote := strings.TrimSpace(r.RemoteAddr)
	if host, _, err := net.SplitHostPort(remote); err == nil {
		remote = host
	}
	remoteIP, err := netip.ParseAddr(strings.TrimSpace(remote))
	if err == nil {
		remoteIP = remoteIP.Unmap()
	}

	if trustProxyHeaders && remoteIP.IsValid() && remoteIP.IsLoopback() {
		if cfIP, ok := parseAddr(r.Header.Get("CF-Connecting-IP")); ok {
			return cfIP.String()
		}
		if xff := r.Header.Get("X-Forwarded-For"); xff != "" {
			if forwarded, ok := rightmostClientIP(xff); ok {
				return forwarded.String()
			}
		}
	}

	if remoteIP.IsValid() {
		return remoteIP.String()
	}
	if remote != "" {
		return remote
	}
	return "unknown"
}

func parseAddr(raw string) (netip.Addr, bool) {
	addr, err := netip.ParseAddr(strings.TrimSpace(raw))
	if err != nil {
		return netip.Addr{}, false
	}
	return addr.Unmap(), true
}

func rightmostClientIP(xff string) (netip.Addr, bool) {
	parts := strings.Split(xff, ",")
	var fallback netip.Addr
	for i := len(parts) - 1; i >= 0; i-- {
		addr, ok := parseAddr(parts[i])
		if !ok {
			continue
		}
		if !fallback.IsValid() {
			fallback = addr
		}
		if !addr.IsLoopback() {
			return addr, true
		}
	}
	return fallback, fallback.IsValid()
}
