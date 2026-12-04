// Package postgres builds kagent's PostgreSQL connection pool configuration.
package postgres

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"net"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
)

var errInvalidURL = errors.New("invalid PostgreSQL connection string")

// dialTimeout bounds the TCP dial when the URL sets no connect_timeout. It does
// not bound the login, which a resuming database can hold for tens of seconds.
const dialTimeout = 10 * time.Second

// PoolConfig parses url into a pool configuration. Every connection assumes
// role after authentication, so the login only needs membership in role.
// Errors never include url, which can carry a password.
func PoolConfig(url, role string) (*pgxpool.Config, error) {
	if role == "" {
		return nil, errors.New("PostgreSQL role must not be empty")
	}
	config, err := parse(url)
	if err != nil {
		return nil, err
	}
	if config.ConnConfig.ConnectTimeout == 0 {
		config.ConnConfig.DialFunc = (&net.Dialer{Timeout: dialTimeout}).DialContext
	}
	if usesTLS(config.ConnConfig) {
		// pgx reloads sslcert and sslkey for every handshake, but reads sslrootcert
		// once at parse time. Reparse before each new physical connection so a
		// rotated CA bundle takes effect without a restart.
		config.BeforeConnect = func(_ context.Context, connConfig *pgx.ConnConfig) error {
			fresh, err := parse(url)
			if err != nil {
				return err
			}
			refreshServerTrust(&connConfig.Config, &fresh.ConnConfig.Config)
			return nil
		}
	}
	config.AfterConnect = func(ctx context.Context, conn *pgx.Conn) error {
		if _, err := conn.Exec(ctx, "SELECT set_config('role', $1, false)", role); err != nil {
			return fmt.Errorf("assuming PostgreSQL role %q: %w", role, err)
		}
		return nil
	}
	return config, nil
}

func parse(url string) (*pgxpool.Config, error) {
	config, err := pgxpool.ParseConfig(url)
	if err != nil {
		// pgx parse errors retain the input string, so wrapping err here could
		// disclose the password read from a Secret.
		return nil, fmt.Errorf("parse database connection source: %w", errInvalidURL)
	}
	return config, nil
}

// refreshServerTrust copies the server verification settings of src into dst.
// It updates dst's TLS configurations in place because pgx keys its client
// certificate loader by *tls.Config: replacing the pointer would stop the
// connection from presenting a client certificate. dst is the private copy pgx
// makes for one connection attempt, so no handshake is using it yet.
func refreshServerTrust(dst, src *pgconn.Config) {
	copyServerTrust(dst.TLSConfig, src.TLSConfig)
	for i := range min(len(dst.Fallbacks), len(src.Fallbacks)) {
		copyServerTrust(dst.Fallbacks[i].TLSConfig, src.Fallbacks[i].TLSConfig)
	}
}

func copyServerTrust(dst, src *tls.Config) {
	if dst == nil || src == nil {
		return
	}
	dst.RootCAs = src.RootCAs
	// verify-ca checks the chain in this callback rather than through RootCAs.
	dst.VerifyPeerCertificate = src.VerifyPeerCertificate
}

func usesTLS(config *pgx.ConnConfig) bool {
	if config.TLSConfig != nil {
		return true
	}
	return slices.ContainsFunc(config.Fallbacks, func(fallback *pgconn.FallbackConfig) bool {
		return fallback.TLSConfig != nil
	})
}
