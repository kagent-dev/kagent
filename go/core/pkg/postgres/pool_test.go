package postgres

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"io"
	"math/big"
	"net"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestPoolConfigHidesInvalidURL(t *testing.T) {
	_, err := PoolConfig("postgres://user:password@localhost:5432/database?sslmode=disable", "kagent_owner")
	require.NoError(t, err)

	_, err = PoolConfig("postgres://user:do-not-disclose@[invalid", "kagent_owner")
	require.Error(t, err)
	assert.ErrorIs(t, err, errInvalidURL)
	assert.NotContains(t, err.Error(), "do-not-disclose")
}

func TestPoolConfigRefreshesTLSForLiteralURL(t *testing.T) {
	config, err := PoolConfig("postgres://user:static-password@database:5432/app?sslmode=require", "kagent_owner")
	require.NoError(t, err)
	require.NotNil(t, config.BeforeConnect)

	connConfig := config.ConnConfig.Copy()
	initialTLS := connConfig.TLSConfig
	connConfig.Password = "unchanged-password"
	require.NoError(t, config.BeforeConnect(context.Background(), connConfig))

	assert.Equal(t, "unchanged-password", connConfig.Password)
	assert.Same(t, initialTLS, connConfig.TLSConfig)
}

func TestPoolConfigHooks(t *testing.T) {
	config, err := PoolConfig("postgres://user:password@database:5432/app?sslmode=disable", "kagent_owner")
	require.NoError(t, err)
	assert.Nil(t, config.BeforeConnect)
	assert.NotNil(t, config.AfterConnect)
}

func TestPoolConfigRequiresRole(t *testing.T) {
	_, err := PoolConfig("postgres://user:password@database:5432/app?sslmode=disable", "")
	require.ErrorContains(t, err, "PostgreSQL role must not be empty")
}

// Pod Certificates and their roots rotate in place, so each new connection must
// present the current client certificate and trust the current roots.
func TestPoolConfigReloadsRotatedCertificates(t *testing.T) {
	for _, sslmode := range []string{"verify-ca", "verify-full"} {
		t.Run(sslmode, func(t *testing.T) {
			bundle := filepath.Join(t.TempDir(), "credential-bundle.pem")
			first := writeBundle(t, bundle, "first")
			config, err := PoolConfig("postgres://user@127.0.0.1:5432/app?sslmode="+sslmode+"&sslrootcert="+bundle+"&sslcert="+bundle+"&sslkey="+bundle, "kagent_owner")
			require.NoError(t, err)
			require.Equal(t, first.Certificate[0], clientCertificate(t, config, first))

			second := writeBundle(t, bundle, "second")
			require.Equal(t, second.Certificate[0], clientCertificate(t, config, second))

			require.NoError(t, os.Remove(bundle))
			require.ErrorIs(t, config.BeforeConnect(context.Background(), config.ConnConfig.Copy()), errInvalidURL)
		})
	}
}

func TestPoolConfigRefreshesFallbackRoots(t *testing.T) {
	bundle := filepath.Join(t.TempDir(), "credential-bundle.pem")
	writeBundle(t, bundle, "first")
	config, err := PoolConfig("postgres://user@127.0.0.1:5432,127.0.0.2:5432/app?sslmode=verify-full&sslrootcert="+bundle+"&sslcert="+bundle+"&sslkey="+bundle, "kagent_owner")
	require.NoError(t, err)

	writeBundle(t, bundle, "second")
	connConfig := config.ConnConfig.Copy()
	require.Len(t, connConfig.Fallbacks, 1)
	initialTLS := connConfig.Fallbacks[0].TLSConfig
	require.NoError(t, config.BeforeConnect(context.Background(), connConfig))

	assert.Same(t, initialTLS, connConfig.Fallbacks[0].TLSConfig)
	assert.True(t, connConfig.Fallbacks[0].TLSConfig.RootCAs.Equal(connConfig.TLSConfig.RootCAs))
}

// clientCertificate opens one connection the way the pool does, to a server that
// presents serverCert, and returns the client certificate the server received.
// It returns nil if the TLS handshake failed or had no client certificate.
func clientCertificate(t *testing.T, config *pgxpool.Config, serverCert tls.Certificate) []byte {
	t.Helper()
	connConfig := config.ConnConfig.Copy()
	require.NoError(t, config.BeforeConnect(context.Background(), connConfig))
	received := make(chan []byte, 1)
	connConfig.DialFunc = func(context.Context, string, string) (net.Conn, error) {
		client, server := net.Pipe()
		// Pipe writes are unbuffered, so a rejected handshake can block both ends.
		if err := server.SetDeadline(time.Now().Add(5 * time.Second)); err != nil {
			return nil, err
		}
		go func() {
			defer server.Close()
			select {
			case received <- acceptTLS(server, serverCert):
			default: // The driver retried; keep the first result.
			}
		}()
		return client, nil
	}
	// The server hangs up after the handshake, so connecting always fails.
	_, err := pgx.ConnectConfig(context.Background(), connConfig)
	require.Error(t, err)
	return <-received
}

func acceptTLS(conn net.Conn, certificate tls.Certificate) []byte {
	// An SSLRequest is 8 bytes; "S" accepts it.
	if _, err := io.ReadFull(conn, make([]byte, 8)); err != nil {
		return nil
	}
	if _, err := conn.Write([]byte("S")); err != nil {
		return nil
	}
	server := tls.Server(conn, &tls.Config{Certificates: []tls.Certificate{certificate}, ClientAuth: tls.RequestClientCert})
	// Reading the startup message proves that the client accepted the server certificate.
	if _, err := server.Read(make([]byte, 1)); err != nil {
		return nil
	}
	if certificates := server.ConnectionState().PeerCertificates; len(certificates) == 1 {
		return certificates[0].Raw
	}
	return nil
}

// writeBundle writes a key followed by its self-signed certificate, the layout
// of a Pod Certificate credential bundle. The certificate serves as the client
// certificate, the server certificate and the root.
func writeBundle(t *testing.T, path, commonName string) tls.Certificate {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	require.NoError(t, err)
	template := &x509.Certificate{
		SerialNumber:          big.NewInt(1),
		Subject:               pkix.Name{CommonName: commonName},
		IPAddresses:           []net.IP{net.IPv4(127, 0, 0, 1)},
		NotBefore:             time.Now().Add(-time.Minute),
		NotAfter:              time.Now().Add(time.Hour),
		IsCA:                  true,
		BasicConstraintsValid: true,
		KeyUsage:              x509.KeyUsageDigitalSignature | x509.KeyUsageCertSign,
		ExtKeyUsage:           []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth, x509.ExtKeyUsageServerAuth},
	}
	cert, err := x509.CreateCertificate(rand.Reader, template, template, &key.PublicKey, key)
	require.NoError(t, err)
	keyDER, err := x509.MarshalPKCS8PrivateKey(key)
	require.NoError(t, err)
	data := append(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: keyDER}), pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: cert})...)
	require.NoError(t, os.WriteFile(path, data, 0o600))
	return tls.Certificate{Certificate: [][]byte{cert}, PrivateKey: key}
}
