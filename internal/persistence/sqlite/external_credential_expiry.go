package sqlite

import (
	"openagentx/internal/domain"
	"time"
)

// v6 has a NOT NULL expiry column. Unix epoch is reserved only for newly
// issued managed until-revoked credentials. Older binaries fail closed on it.
// Real legacy dates always remain absolute, even for managed bindings.
func decodeExternalCredentialExpiry(b *domain.ExternalSessionBinding, stored string) error {
	expiry, err := parseTime(stored)
	if err != nil {
		return err
	}
	b.ExpiryPolicy = domain.ExternalCredentialAbsolute
	b.TokenExpiresAt = &expiry
	if b.Mode == "managed" && expiry.Equal(time.Unix(0, 0)) {
		b.ExpiryPolicy = domain.ExternalCredentialUntilRevoked
		b.TokenExpiresAt = nil
	}
	return nil
}

func encodeExternalCredentialExpiry(b domain.ExternalSessionBinding) (string, error) {
	if b.Mode == "managed" && b.ExpiryPolicy == domain.ExternalCredentialUntilRevoked && b.TokenExpiresAt == nil {
		return formatTime(time.Unix(0, 0)), nil
	}
	if (b.ExpiryPolicy == "" || b.ExpiryPolicy == domain.ExternalCredentialAbsolute) && b.TokenExpiresAt != nil && b.TokenExpiresAt.After(time.Unix(0, 0)) {
		return formatTime(*b.TokenExpiresAt), nil
	}
	return "", domain.ErrInvalidInput("invalid external credential expiry policy")
}
