package substrate

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"k8s.io/apimachinery/pkg/util/validation"

	configv1 "github.com/kagent-dev/kagent/go/api/gen/kagent/config/v1"
)

// targetActorHeader mirrors Substrate's internal atenet.TargetActorHeader.
const targetActorHeader = "ate-target-actor"

const (
	routerConnectDialTimeout  = 10 * time.Second
	routerConnectIdleTimeout  = 90 * time.Second
	routerConnectErrorBodyMax = 4 << 10
)

// RouterConnectError reports a non-2xx CONNECT response from the router.
type RouterConnectError struct {
	StatusCode int
	Message    string
}

func (e *RouterConnectError) Error() string {
	return fmt.Sprintf("substrate router refused CONNECT with status %d: %s", e.StatusCode, e.Message)
}

// RouterConnectDialer opens tunnels to Actor ports through the Substrate
// router's CONNECT listener. All tunnels multiplex over shared HTTP/2
// connections.
type RouterConnectDialer struct {
	addr      string
	tlsConfig *tls.Config // nil for plaintext h2c
	transport *http.Transport

	// dialSem serializes connection setup without blocking callers that give up.
	dialSem chan struct{}
	mu      sync.Mutex
	conns   []*http.ClientConn
	closed  bool
}

// NewRouterConnectDialer builds a dialer for cfg.router_connect_url. https uses
// the same CA bundle and rotating client certificate as RouterTransport.
func NewRouterConnectDialer(cfg *configv1.SubstrateConfig) (*RouterConnectDialer, error) {
	raw := cfg.GetRouterConnectUrl()
	router, err := url.Parse(raw)
	if err != nil || router.Host == "" {
		return nil, fmt.Errorf("invalid Substrate router CONNECT URL %q", raw)
	}
	d := &RouterConnectDialer{dialSem: make(chan struct{}, 1)}
	// The router's CONNECT listener does not negotiate ALPN, so the transport
	// always speaks HTTP/2 with prior knowledge. dialRouter adds TLS itself:
	// net/http only inspects TLS state for https dials, so a TLS conn returned
	// for an http dial is still treated as prior-knowledge HTTP/2.
	protocols := new(http.Protocols)
	protocols.SetUnencryptedHTTP2(true)
	d.transport = &http.Transport{
		Protocols:   protocols,
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) { return d.dialRouter(ctx) },
		// Keepalive pings detect a dead router connection so new tunnels redial.
		HTTP2: &http.HTTP2Config{SendPingTimeout: 30 * time.Second, PingTimeout: 15 * time.Second},
		// Connections with no open or reserved streams close themselves, which
		// retires the surplus dialed during a burst; reusableConn prunes them.
		IdleConnTimeout: routerConnectIdleTimeout,
	}
	switch router.Scheme {
	case "http":
		d.addr = hostPortWithDefault(router, "80")
	case "https":
		d.addr = hostPortWithDefault(router, "443")
		d.tlsConfig, err = clientTLSConfig(cfg.GetCaFile(), cfg.GetClientCertFile())
		if err != nil {
			return nil, err
		}
		d.tlsConfig.ServerName = router.Hostname()
	default:
		return nil, fmt.Errorf("substrate router CONNECT URL must use http or https")
	}
	return d, nil
}

func hostPortWithDefault(u *url.URL, port string) string {
	if u.Port() != "" {
		return u.Host
	}
	return net.JoinHostPort(u.Hostname(), port)
}

// DialActor opens an HTTP/2 CONNECT stream to port on the Actor. ctx bounds the
// whole tunnel lifetime, not just establishment. Close the returned stream to end it.
func (d *RouterConnectDialer) DialActor(ctx context.Context, atespace, actor string, port int) (io.ReadWriteCloser, error) {
	if errs := validation.IsDNS1123Label(atespace); len(errs) > 0 {
		return nil, fmt.Errorf("invalid atespace %q: %s", atespace, strings.Join(errs, "; "))
	}
	if errs := validation.IsDNS1123Label(actor); len(errs) > 0 {
		return nil, fmt.Errorf("invalid actor name %q: %s", actor, strings.Join(errs, "; "))
	}
	if port < 1 || port > 65535 {
		return nil, fmt.Errorf("invalid actor port %d", port)
	}

	ctx, cancel := context.WithCancel(ctx)
	cc, err := d.clientConn(ctx)
	if err != nil {
		cancel()
		return nil, err
	}

	authority := net.JoinHostPort(actor, strconv.Itoa(port))
	pr, pw := io.Pipe()
	req := (&http.Request{
		Method: http.MethodConnect,
		URL:    &url.URL{Host: authority},
		Host:   authority,
		Header: http.Header{},
		Body:   pr,
	}).WithContext(ctx)
	req.Header.Set(targetActorHeader, atespace+"/"+actor)
	resp, err := cc.RoundTrip(req)
	if err != nil {
		_ = pw.Close()
		cancel()
		return nil, fmt.Errorf("substrate router CONNECT to %s: %w", authority, err)
	}
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, routerConnectErrorBodyMax))
		_ = resp.Body.Close()
		_ = pw.Close()
		cancel()
		message := strings.TrimSpace(string(body))
		if message == "" {
			message = http.StatusText(resp.StatusCode)
		}
		return nil, &RouterConnectError{StatusCode: resp.StatusCode, Message: message}
	}
	stream := &routerConnectStream{body: resp.Body, pw: pw, cancel: cancel}
	// The transport does not abort an established response body on context
	// cancellation, so enforce the tunnel lifetime here.
	context.AfterFunc(ctx, func() { _ = stream.Close() })
	return stream, nil
}

// clientConn returns a shared connection with a stream slot reserved for the
// caller's next RoundTrip, dialing one if none has capacity.
func (d *RouterConnectDialer) clientConn(ctx context.Context) (*http.ClientConn, error) {
	select {
	case d.dialSem <- struct{}{}:
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	defer func() { <-d.dialSem }()

	if cc, err := d.reusableConn(); cc != nil || err != nil {
		return cc, err
	}
	dialCtx, cancel := context.WithTimeout(ctx, routerConnectDialTimeout)
	defer cancel()
	cc, err := d.transport.NewClientConn(dialCtx, "http", d.addr)
	if err != nil {
		return nil, fmt.Errorf("connect to substrate router CONNECT listener %s: %w", d.addr, err)
	}
	if err := cc.Reserve(); err != nil {
		_ = cc.Close()
		return nil, fmt.Errorf("reserve stream on substrate router connection: %w", err)
	}

	d.mu.Lock()
	defer d.mu.Unlock()
	if d.closed {
		_ = cc.Close()
		return nil, errors.New("substrate router CONNECT dialer is closed")
	}
	d.conns = append(d.conns, cc)
	return cc, nil
}

func (d *RouterConnectDialer) reusableConn() (*http.ClientConn, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.closed {
		return nil, errors.New("substrate router CONNECT dialer is closed")
	}
	d.conns = slices.DeleteFunc(d.conns, func(cc *http.ClientConn) bool { return cc.Err() != nil })
	for _, cc := range d.conns {
		if cc.Reserve() == nil {
			return cc, nil
		}
	}
	return nil, nil
}

// dialRouter offers no ALPN protocols and accepts whatever the router negotiates.
func (d *RouterConnectDialer) dialRouter(ctx context.Context) (net.Conn, error) {
	if d.tlsConfig == nil {
		var dialer net.Dialer
		return dialer.DialContext(ctx, "tcp", d.addr)
	}
	dialer := tls.Dialer{Config: d.tlsConfig}
	return dialer.DialContext(ctx, "tcp", d.addr)
}

// Close closes every router connection, ending all open tunnels.
func (d *RouterConnectDialer) Close() error {
	d.mu.Lock()
	conns := d.conns
	d.conns = nil
	d.closed = true
	d.mu.Unlock()
	var errs []error
	for _, cc := range conns {
		errs = append(errs, cc.Close())
	}
	return errors.Join(errs...)
}

type routerConnectStream struct {
	body      io.ReadCloser
	pw        *io.PipeWriter
	cancel    context.CancelFunc
	closeOnce sync.Once
	closeErr  error
}

func (s *routerConnectStream) Read(p []byte) (int, error) { return s.body.Read(p) }

func (s *routerConnectStream) Write(p []byte) (int, error) { return s.pw.Write(p) }

// CloseWrite ends the request stream so the Actor sees EOF while the response
// side stays readable.
func (s *routerConnectStream) CloseWrite() error { return s.pw.Close() }

// Close runs once: closing an HTTP/2 response body again would return its
// unread bytes to the shared connection's flow-control window a second time.
func (s *routerConnectStream) Close() error {
	s.closeOnce.Do(func() {
		_ = s.pw.Close()
		s.closeErr = s.body.Close()
		s.cancel()
	})
	return s.closeErr
}
