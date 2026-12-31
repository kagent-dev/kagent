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
		// pgx rereads client certificates for each connection, but reads root
		// certificates once at parse time. Reparse before each new physical
		// connection so rotated roots take effect without a restart.
		config.BeforeConnect = func(_ context.Context, connConfig *pgx.ConnConfig) error {
			fresh, err := parse(url)
			if err != nil {
				return err
			}
			refreshRoots(connConfig.TLSConfig, fresh.ConnConfig.TLSConfig)
			for i, fallback := range connConfig.Fallbacks {
				refreshRoots(fallback.TLSConfig, fresh.ConnConfig.Fallbacks[i].TLSConfig)
			}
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

// refreshRoots updates current in place. pgx finds the client certificate by the
// identity of the TLS config, so a replacement config would connect without one.
// VerifyPeerCertificate holds the roots that sslmode=verify-ca checks.
func refreshRoots(current, fresh *tls.Config) {
	if current == nil {
		return
	}
	current.RootCAs = fresh.RootCAs
	current.VerifyPeerCertificate = fresh.VerifyPeerCertificate
}

func usesTLS(config *pgx.ConnConfig) bool {
	if config.TLSConfig != nil {
		return true
	}
	return slices.ContainsFunc(config.Fallbacks, func(fallback *pgconn.FallbackConfig) bool {
		return fallback.TLSConfig != nil
	})
}
