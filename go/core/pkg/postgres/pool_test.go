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

// A rotated CA bundle must be trusted by the next connection, without
// replacing settings the caller changed on the connection configuration.
func TestPoolConfigReloadsRotatedServerTrust(t *testing.T) {
	bundle := filepath.Join(t.TempDir(), "ca.pem")
	writeCertificate(t, bundle, "first")
	config, err := PoolConfig("postgres://user:static-password@database:5432/app?sslmode=verify-full&sslrootcert="+bundle, "kagent_owner")
	require.NoError(t, err)
	require.NotNil(t, config.BeforeConnect)

	second := writeCertificate(t, bundle, "second")
	connConfig := config.ConnConfig.Copy()
	connConfig.Password = "unchanged-password"
	require.NoError(t, config.BeforeConnect(context.Background(), connConfig))

	trusted := x509.NewCertPool()
	trusted.AddCert(second)
	assert.True(t, trusted.Equal(connConfig.TLSConfig.RootCAs))
	assert.Equal(t, "unchanged-password", connConfig.Password)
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

// Pod Certificates rotate in place, so each new connection must present the
// bundle as it is on disk, not as it was when the pool was configured.
func TestPoolConfigReloadsRotatedClientCertificate(t *testing.T) {
	server := newCertificateRecordingServer(t)
	bundle := filepath.Join(t.TempDir(), "credential-bundle.pem")
	first := writeCertificate(t, bundle, "first")
	config, err := PoolConfig("postgres://user@"+server.address+"/app?sslmode=require&sslcert="+bundle+"&sslkey="+bundle, "kagent_owner")
	require.NoError(t, err)
	require.Equal(t, first.Raw, server.presentedCertificate(t, config))

	second := writeCertificate(t, bundle, "second")
	require.Equal(t, second.Raw, server.presentedCertificate(t, config))

	require.NoError(t, os.Remove(bundle))
	require.ErrorIs(t, config.BeforeConnect(context.Background(), config.ConnConfig.Copy()), errInvalidURL)
}

// writeCertificate writes a key followed by its self-signed certificate, the
// layout of a Pod Certificate credential bundle, and returns the certificate.
func writeCertificate(t *testing.T, path, commonName string) *x509.Certificate {
	t.Helper()
	certificate, keyPEM, certPEM := selfSignedCertificate(t, commonName)
	require.NoError(t, os.WriteFile(path, append(keyPEM, certPEM...), 0o600))
	return certificate
}

func selfSignedCertificate(t *testing.T, commonName string) (certificate *x509.Certificate, keyPEM, certPEM []byte) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	require.NoError(t, err)
	template := &x509.Certificate{
		SerialNumber:          big.NewInt(1),
		Subject:               pkix.Name{CommonName: commonName},
		NotBefore:             time.Now().Add(-time.Minute),
		NotAfter:              time.Now().Add(time.Hour),
		ExtKeyUsage:           []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth, x509.ExtKeyUsageServerAuth},
		IsCA:                  true,
		BasicConstraintsValid: true,
	}
	der, err := x509.CreateCertificate(rand.Reader, template, template, &key.PublicKey, key)
	require.NoError(t, err)
	certificate, err = x509.ParseCertificate(der)
	require.NoError(t, err)
	keyDER, err := x509.MarshalPKCS8PrivateKey(key)
	require.NoError(t, err)
	return certificate, pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: keyDER}), pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
}

// certificateRecordingServer accepts PostgreSQL TLS connections and reports the
// client certificate of each handshake, or nil when the client presented none.
type certificateRecordingServer struct {
	address   string
	presented chan []byte
}

func newCertificateRecordingServer(t *testing.T) *certificateRecordingServer {
	t.Helper()
	_, keyPEM, certPEM := selfSignedCertificate(t, "server")
	serverCertificate, err := tls.X509KeyPair(certPEM, keyPEM)
	require.NoError(t, err)
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	t.Cleanup(func() { _ = listener.Close() })
	server := &certificateRecordingServer{address: listener.Addr().String(), presented: make(chan []byte, 1)}
	tlsConfig := &tls.Config{Certificates: []tls.Certificate{serverCertificate}, ClientAuth: tls.RequestClientCert, MinVersion: tls.VersionTLS12}
	go func() {
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			server.presented <- handshake(conn, tlsConfig)
			_ = conn.Close()
		}
	}()
	return server
}

// handshake answers the PostgreSQL SSLRequest, completes TLS, and returns the
// client's certificate.
func handshake(conn net.Conn, tlsConfig *tls.Config) []byte {
	sslRequest := make([]byte, 8)
	if _, err := io.ReadFull(conn, sslRequest); err != nil {
		return nil
	}
	if _, err := conn.Write([]byte{'S'}); err != nil {
		return nil
	}
	secured := tls.Server(conn, tlsConfig)
	if err := secured.Handshake(); err != nil {
		return nil
	}
	peers := secured.ConnectionState().PeerCertificates
	if len(peers) == 0 {
		return nil
	}
	return peers[0].Raw
}

// presentedCertificate opens one connection through a pool built from config
// and returns the client certificate the server received.
func (s *certificateRecordingServer) presentedCertificate(t *testing.T, config *pgxpool.Config) []byte {
	t.Helper()
	pool, err := pgxpool.NewWithConfig(t.Context(), config)
	require.NoError(t, err)
	defer pool.Close()
	// The server speaks no PostgreSQL after TLS, so the login itself fails.
	_, err = pool.Acquire(t.Context())
	require.Error(t, err)
	select {
	case certificate := <-s.presented:
		return certificate
	case <-time.After(10 * time.Second):
		require.FailNow(t, "server saw no TLS handshake")
		return nil
	}
}
