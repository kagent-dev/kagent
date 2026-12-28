package grpcserver

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"math/big"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/credentials/insecure"

	apiv1 "github.com/kagent-dev/kagent/go/api/gen/kagent/api/v1"
)

func TestServerTLSListener(t *testing.T) {
	t.Run("Given a controller with a TLS listener, when a caller sends an RPC over TLS, assert that the API answers", func(t *testing.T) {
		newTLSServerFixture(t).
			GivenServingController().
			WhenCallerRequestsVersionOverTLS().
			AssertThatRPCSucceeds()
	})

	t.Run("Given a controller with a TLS listener, when a caller sends a plaintext RPC to the original listener, assert that the API still answers", func(t *testing.T) {
		newTLSServerFixture(t).
			GivenServingController().
			WhenCallerRequestsVersionOverPlaintext().
			AssertThatRPCSucceeds()
	})

	t.Run("Given a serving TLS listener, when the key pair on disk is rotated, assert that new connections receive the rotated certificate", func(t *testing.T) {
		fixture := newTLSServerFixture(t).GivenServingController()
		before := fixture.presentedSerial()

		fixture.WhenKeyPairIsRotated()

		after := fixture.presentedSerial()
		if before.Cmp(after) == 0 {
			t.Fatalf("presented certificate serial stayed %v after rotation", before)
		}
		if after.Cmp(fixture.serial) != 0 {
			t.Fatalf("presented certificate serial = %v, want rotated serial %v", after, fixture.serial)
		}
	})

	t.Run("Given a serving TLS listener, when the key pair on disk is replaced with unusable content, assert that new connections still receive the last good certificate", func(t *testing.T) {
		fixture := newTLSServerFixture(t).GivenServingController()
		before := fixture.presentedSerial()

		fixture.WhenKeyPairIsCorrupted()

		if after := fixture.presentedSerial(); before.Cmp(after) != 0 {
			t.Fatalf("presented certificate serial = %v, want last good serial %v", after, before)
		}
	})

	t.Run("Given a TLS listener that kept its key pair through an unusable replacement, when a usable key pair is written, assert that new connections receive it", func(t *testing.T) {
		fixture := newTLSServerFixture(t).GivenServingController()
		fixture.WhenKeyPairIsCorrupted()
		fixture.presentedSerial()

		fixture.WhenKeyPairIsRotated()

		if after := fixture.presentedSerial(); after.Cmp(fixture.serial) != 0 {
			t.Fatalf("presented certificate serial = %v, want recovered serial %v", after, fixture.serial)
		}
	})
}

func TestSandboxTunnelListeners(t *testing.T) {
	t.Run("Given separate API and tunnel listeners, when callers connect over plaintext and TLS, assert that each reaches only its own handler", func(t *testing.T) {
		fixture := newTLSServerFixture(t)
		apiHandler := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusAccepted) })
		tunnelHandler := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusNoContent) })
		server, err := New(Config{
			BindAddress: "127.0.0.1:0", TLSBindAddress: "127.0.0.1:0",
			TLSCertFile: fixture.bundlePath, TLSKeyFile: fixture.bundlePath,
			TunnelBindAddress: "127.0.0.1:0", TunnelTLSBindAddress: "127.0.0.1:0",
			HTTPHandler: apiHandler, TunnelHandler: tunnelHandler, SystemService: testSystemService(),
		})
		require.NoError(t, err)
		listeners, err := server.listen()
		require.NoError(t, err)
		require.Len(t, listeners, 4)
		for _, listener := range listeners {
			go func() { _ = listener.server.Serve(listener.listener) }()
			t.Cleanup(func() { _ = listener.server.Close() })
		}
		for i, listener := range listeners {
			protocols := new(http.Protocols)
			scheme := "http"
			transport := &http.Transport{Protocols: protocols}
			if i == 0 || i == 2 {
				protocols.SetUnencryptedHTTP2(true)
			} else {
				scheme = "https"
				protocols.SetHTTP2(true)
				transport.TLSClientConfig = &tls.Config{RootCAs: fixture.roots, ServerName: "kagent-controller.kagent.svc", MinVersion: tls.VersionTLS12}
			}
			t.Cleanup(transport.CloseIdleConnections)
			request, err := http.NewRequestWithContext(t.Context(), http.MethodConnect, scheme+"://"+listener.listener.Addr().String(), nil)
			require.NoError(t, err)
			request.Host = "tunnel.example:8080"
			response, err := transport.RoundTrip(request)
			require.NoError(t, err, "listener %d", i)
			require.NoError(t, response.Body.Close())
			want := http.StatusAccepted
			if i >= 2 {
				want = http.StatusNoContent
			}
			require.Equal(t, want, response.StatusCode)
			require.Equal(t, 2, response.ProtoMajor)
		}
	})
}

func TestNewRejectsIncompleteTLSListenerConfiguration(t *testing.T) {
	bundle := writeKeyPair(t, filepath.Join(t.TempDir(), "credential-bundle.pem"), big.NewInt(1), time.Now())
	scenarios := map[string]Config{
		"Given a TLS bind address without a key pair, when the server is built, assert that it is rejected": {
			TLSBindAddress: "127.0.0.1:0",
		},
		"Given a key pair without a TLS bind address, when the server is built, assert that it is rejected": {
			TLSCertFile: bundle, TLSKeyFile: bundle,
		},
		"Given a key pair file that does not exist, when the server is built, assert that it is rejected": {
			TLSBindAddress: "127.0.0.1:0", TLSCertFile: "missing.pem", TLSKeyFile: "missing.pem",
		},
		"Given a tunnel TLS address without a key pair, when the server is built, assert that it is rejected": {
			TunnelTLSBindAddress: "127.0.0.1:0",
		},
		"Given a tunnel handler without a bind address, when the server is built, assert that it is rejected": {
			TunnelHandler: http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}),
		},
	}
	for name, config := range scenarios {
		t.Run(name, func(t *testing.T) {
			config.SystemService = testSystemService()
			if _, err := New(config); err == nil {
				t.Fatal("New() error = nil, want a TLS configuration error")
			}
		})
	}

	t.Run("Given a key pair and a TLS bind address, when the server is built, assert that it is accepted", func(t *testing.T) {
		_, err := New(Config{
			TLSBindAddress: "127.0.0.1:0", TLSCertFile: bundle, TLSKeyFile: bundle,
			SystemService: testSystemService(),
		})
		if err != nil {
			t.Fatalf("New() error = %v", err)
		}
	})
}

// tlsServerFixture runs a controller API server on loopback with both its
// plaintext and TLS listeners. The key pair is one PEM bundle holding the key
// and chain, the shape Substrate pod certificates are projected in.
type tlsServerFixture struct {
	t          *testing.T
	bundlePath string
	serial     *big.Int
	modified   time.Time
	plaintext  net.Listener
	secure     net.Listener
	roots      *x509.CertPool
	rpcErr     error
}

func newTLSServerFixture(t *testing.T) *tlsServerFixture {
	t.Helper()
	fixture := &tlsServerFixture{
		t:          t,
		bundlePath: filepath.Join(t.TempDir(), "credential-bundle.pem"),
		serial:     big.NewInt(1),
		modified:   time.Now().Add(-time.Hour).Truncate(time.Second),
		roots:      x509.NewCertPool(),
	}
	fixture.writeBundle()
	return fixture
}

func (f *tlsServerFixture) GivenServingController() *tlsServerFixture {
	f.t.Helper()
	var err error
	if f.plaintext, err = net.Listen("tcp", "127.0.0.1:0"); err != nil {
		f.t.Fatalf("listen plaintext: %v", err)
	}
	if f.secure, err = net.Listen("tcp", "127.0.0.1:0"); err != nil {
		f.t.Fatalf("listen TLS: %v", err)
	}
	server, err := New(Config{
		Listener:      f.plaintext,
		TLSListener:   f.secure,
		TLSCertFile:   f.bundlePath,
		TLSKeyFile:    f.bundlePath,
		SystemService: testSystemService(),
	})
	if err != nil {
		f.t.Fatalf("New() error = %v", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- server.Start(ctx) }()
	f.t.Cleanup(func() {
		cancel()
		select {
		case err := <-done:
			if err != nil {
				f.t.Errorf("Start() error = %v", err)
			}
		case <-time.After(10 * time.Second):
			f.t.Error("server did not stop after context cancellation")
		}
	})
	return f
}

func (f *tlsServerFixture) WhenCallerRequestsVersionOverTLS() *tlsServerFixture {
	f.t.Helper()
	f.requestVersion(f.secure.Addr().String(), credentials.NewTLS(&tls.Config{
		RootCAs: f.roots, ServerName: "kagent-controller.kagent.svc", MinVersion: tls.VersionTLS12,
	}))
	return f
}

func (f *tlsServerFixture) WhenCallerRequestsVersionOverPlaintext() *tlsServerFixture {
	f.t.Helper()
	f.requestVersion(f.plaintext.Addr().String(), insecure.NewCredentials())
	return f
}

func (f *tlsServerFixture) WhenKeyPairIsRotated() {
	f.t.Helper()
	f.serial = new(big.Int).Add(f.serial, big.NewInt(1))
	f.modified = f.modified.Add(time.Minute)
	f.writeBundle()
}

func (f *tlsServerFixture) WhenKeyPairIsCorrupted() {
	f.t.Helper()
	f.modified = f.modified.Add(time.Minute)
	if err := os.WriteFile(f.bundlePath, []byte("not a key pair"), 0o600); err != nil {
		f.t.Fatalf("corrupt key pair: %v", err)
	}
	if err := os.Chtimes(f.bundlePath, f.modified, f.modified); err != nil {
		f.t.Fatalf("set key pair time: %v", err)
	}
}

func (f *tlsServerFixture) AssertThatRPCSucceeds() {
	f.t.Helper()
	if f.rpcErr != nil {
		f.t.Fatalf("GetVersion() error = %v", f.rpcErr)
	}
}

func (f *tlsServerFixture) requestVersion(address string, transport credentials.TransportCredentials) {
	f.t.Helper()
	connection, err := grpc.NewClient(address, grpc.WithTransportCredentials(transport))
	if err != nil {
		f.t.Fatalf("grpc.NewClient() error = %v", err)
	}
	f.t.Cleanup(func() { _ = connection.Close() })
	ctx, cancel := context.WithTimeout(f.t.Context(), 10*time.Second)
	defer cancel()
	_, f.rpcErr = apiv1.NewSystemServiceClient(connection).GetVersion(ctx, &apiv1.GetVersionRequest{})
}

// presentedSerial completes a fresh handshake and returns the serial of the
// certificate the server presented.
func (f *tlsServerFixture) presentedSerial() *big.Int {
	f.t.Helper()
	dialer := &tls.Dialer{Config: &tls.Config{
		RootCAs: f.roots, ServerName: "kagent-controller.kagent.svc", MinVersion: tls.VersionTLS12,
	}}
	ctx, cancel := context.WithTimeout(f.t.Context(), 10*time.Second)
	defer cancel()
	connection, err := dialer.DialContext(ctx, "tcp", f.secure.Addr().String())
	if err != nil {
		f.t.Fatalf("TLS dial error = %v", err)
	}
	defer func() { _ = connection.Close() }()
	return connection.(*tls.Conn).ConnectionState().PeerCertificates[0].SerialNumber
}

func (f *tlsServerFixture) writeBundle() {
	f.t.Helper()
	writeKeyPair(f.t, f.bundlePath, f.serial, f.modified)
	contents, err := os.ReadFile(f.bundlePath)
	if err != nil {
		f.t.Fatalf("read key pair: %v", err)
	}
	if !f.roots.AppendCertsFromPEM(contents) {
		f.t.Fatal("trust key pair: no certificate found")
	}
}

// writeKeyPair writes a self-signed key and certificate as one PEM bundle and
// stamps it with modified, so a rewrite is visible whatever the filesystem's
// timestamp resolution.
func writeKeyPair(t *testing.T, path string, serial *big.Int, modified time.Time) string {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatalf("generate key: %v", err)
	}
	template := &x509.Certificate{
		SerialNumber:          serial,
		Subject:               pkix.Name{CommonName: "kagent-controller"},
		DNSNames:              []string{"kagent-controller.kagent.svc"},
		NotBefore:             time.Now().Add(-time.Hour),
		NotAfter:              time.Now().Add(time.Hour),
		KeyUsage:              x509.KeyUsageDigitalSignature,
		ExtKeyUsage:           []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		BasicConstraintsValid: true,
	}
	der, err := x509.CreateCertificate(rand.Reader, template, template, &key.PublicKey, key)
	if err != nil {
		t.Fatalf("create certificate: %v", err)
	}
	keyDER, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		t.Fatalf("marshal key: %v", err)
	}
	bundle := append(
		pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: keyDER}),
		pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})...,
	)
	if err := os.WriteFile(path, bundle, 0o600); err != nil {
		t.Fatalf("write key pair: %v", err)
	}
	if err := os.Chtimes(path, modified, modified); err != nil {
		t.Fatalf("set key pair time: %v", err)
	}
	return path
}
