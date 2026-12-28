package app

import (
	"context"
	"fmt"

	"github.com/huu-quyet/onemem/internal/adapter/auth"
	"github.com/huu-quyet/onemem/internal/adapter/postgres"
	"github.com/huu-quyet/onemem/internal/platform/config"
	"github.com/huu-quyet/onemem/internal/platform/crypto"
)

// openBackend opens PostgreSQL and the authenticator of the configured mode.
func openBackend(ctx context.Context, cfg config.Config) (*postgres.Store, auth.Authenticator, error) {
	st, err := postgres.Open(ctx, cfg.DBURL)
	if err != nil {
		return nil, nil, fmt.Errorf("open postgres: %w", err)
	}
	authn, err := newAuthenticator(ctx, cfg, st)
	if err == nil && cfg.EncryptionEnabled {
		err = enableEncryption(st, cfg.EncryptionKey)
	}
	if err != nil {
		st.Close()
		return nil, nil, err
	}
	return st, authn, nil
}

func newAuthenticator(ctx context.Context, cfg config.Config, st *postgres.Store) (auth.Authenticator, error) {
	switch cfg.AuthMode {
	case config.ModeEmbedded:
		if cfg.EmbeddedToken != "" {
			return auth.EmbeddedService(ctx, st, cfg.TenantSlug, cfg.EmbeddedToken)
		}
		return auth.Embedded(ctx, st, cfg.TenantSlug, cfg.UserExternalRef)
	case config.ModeFederated:
		jwks, err := auth.NewJWKS(cfg.JWKSURL)
		if err != nil {
			return nil, err
		}
		return auth.NewFederated(auth.FederatedConfig{
			Issuer:      cfg.JWTIssuer,
			Audience:    cfg.JWTAudience,
			JIT:         cfg.JITEnabled,
			TenantRegex: cfg.JITTenantPattern,
			GroupsClaim: cfg.JWTGroupsClaim,
		}, st, jwks)
	case config.ModeHubManaged:
		return auth.NewAPIKey(st)
	default:
		return nil, fmt.Errorf("unsupported auth mode %q", cfg.AuthMode)
	}
}

func enableEncryption(st *postgres.Store, key string) error {
	raw, err := crypto.ParseKey(key)
	if err != nil {
		return fmt.Errorf("parse encryption key: %w", err)
	}
	keyring, err := crypto.NewKeyring(raw)
	if err != nil {
		return err
	}
	st.EnableEncryption(keyring)
	return nil
}
