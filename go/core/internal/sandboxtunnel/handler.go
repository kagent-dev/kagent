// Package sandboxtunnel tunnels authenticated HTTP/2 CONNECT streams to
// sandbox application ports.
//
// A resolver authorizes the caller and locates the sandbox's Actor, keeping the
// handler free of storage details; the Substrate router dialer opens the byte
// stream to that Actor.
package sandboxtunnel

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"strconv"
	"strings"

	"github.com/google/uuid"

	sandboxapi "github.com/kagent-dev/kagent/go/api/sandbox"
	"github.com/kagent-dev/kagent/go/core/internal/service/sandbox"
	"github.com/kagent-dev/kagent/go/core/internal/service/serviceerrors"
	"github.com/kagent-dev/kagent/go/core/internal/substrate"
	"github.com/kagent-dev/kagent/go/core/pkg/auth"
)

// Resolver authorizes tunnel access to a sandbox and locates its Actor.
type Resolver interface {
	ResolveTunnel(ctx context.Context, id string) (sandbox.TunnelTarget, error)
}

// reservedPorts are sandbox ports that application tunnels must not reach.
var reservedPorts = map[int]string{
	80: "guest control API",
}

var errMalformedTarget = errors.New("authority must be <sandbox-uuid>." + sandboxapi.TunnelDomain + ":<port>")

type handler struct {
	resolver Resolver
	dialer   *substrate.RouterConnectDialer
}

// NewHandler returns a handler for CONNECT requests whose authority is
// <sandbox-uuid>.sandboxes.kagent.dev:<port>. It authenticates each request with authn before
// resolving the sandbox.
func NewHandler(resolver Resolver, dialer *substrate.RouterConnectDialer, authn auth.AuthProvider) http.Handler {
	tunnel := auth.AuthnMiddleware(authn)(&handler{resolver: resolver, dialer: dialer})
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// Responses, including authentication failures, are per caller.
		w.Header().Set("Cache-Control", "private, no-store")
		if r.Method != http.MethodConnect {
			w.Header().Set("Allow", http.MethodConnect)
			reject(w, http.StatusMethodNotAllowed, "sandbox tunnels require CONNECT")
			return
		}
		if r.ProtoMajor != 2 {
			reject(w, http.StatusHTTPVersionNotSupported, "sandbox tunnels require HTTP/2 CONNECT")
			return
		}
		tunnel.ServeHTTP(w, r)
	})
}

func (h *handler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	id, port, err := parseTarget(r.Host)
	if err != nil {
		reject(w, http.StatusBadRequest, err.Error())
		return
	}
	if purpose, reserved := reservedPorts[port]; reserved {
		reject(w, http.StatusMisdirectedRequest, fmt.Sprintf("port %d is reserved for the %s", port, purpose))
		return
	}
	target, err := h.resolver.ResolveTunnel(r.Context(), id)
	if err != nil {
		status, message := resolveFailure(err)
		reject(w, status, message)
		return
	}
	ctx, cancel := context.WithDeadline(r.Context(), target.ExpiresAt)
	defer cancel()
	upstream, err := h.dialer.DialActor(ctx, target.Atespace, target.Actor, port)
	if err != nil {
		status, message := dialFailure(err)
		reject(w, status, message)
		return
	}
	defer upstream.Close()
	// Closing the upstream unblocks the copy below when the sandbox expires or
	// the client goes away.
	stop := context.AfterFunc(ctx, func() { _ = upstream.Close() })
	defer stop()

	controller := http.NewResponseController(w)
	w.WriteHeader(http.StatusOK)
	if err := controller.Flush(); err != nil {
		return
	}
	// Closing upstream does not unblock a write to a client that has stopped
	// reading, so bound response writes by the sandbox expiry too.
	_ = controller.SetWriteDeadline(target.ExpiresAt)

	// Uploaded ensures that the `copyToSandbox` gorouting exits before ServeHTTP returns.
	uploaded := make(chan struct{})
	go func() {
		defer close(uploaded)
		copyToSandbox(upstream, r.Body)
	}()
	// The response must not be written after ServeHTTP returns, so the
	// downstream copy stays on the handler goroutine.
	_, _ = io.Copy(flushWriter{w: w, controller: controller}, upstream)
	// Nor may the request body be read after ServeHTTP returns: closing both
	// ends unblocks the upload so it can be joined.
	_ = r.Body.Close()
	_ = upstream.Close()
	<-uploaded
}

// IsTunnelAuthority reports whether authority names a host in the sandbox
// tunnel domain. It does not validate the sandbox ID or port.
func IsTunnelAuthority(authority string) bool {
	host, _, err := net.SplitHostPort(authority)
	return err == nil && strings.HasSuffix(strings.ToLower(host), "."+sandboxapi.TunnelDomain)
}

// parseTarget extracts the sandbox ID and port from a CONNECT authority.
func parseTarget(authority string) (string, int, error) {
	host, portText, err := net.SplitHostPort(authority)
	if err != nil {
		return "", 0, errMalformedTarget
	}
	label, ok := strings.CutSuffix(strings.ToLower(host), "."+sandboxapi.TunnelDomain)
	// Accept only the hyphenated form so one sandbox has one authority.
	if !ok || len(label) != 36 {
		return "", 0, errMalformedTarget
	}
	id, err := uuid.Parse(label)
	if err != nil {
		return "", 0, errMalformedTarget
	}
	port, err := strconv.ParseUint(portText, 10, 16)
	if err != nil || port == 0 {
		return "", 0, errors.New("port must be between 1 and 65535")
	}
	return id.String(), int(port), nil
}

func resolveFailure(err error) (int, string) {
	switch {
	case errors.Is(err, sandbox.ErrSandboxGone):
		return http.StatusGone, "sandbox has expired or was deleted"
	case errors.Is(err, sandbox.ErrSandboxNotReady):
		return http.StatusConflict, "sandbox is not ready"
	}
	switch serviceerrors.CodeOf(err) {
	case serviceerrors.CodeInvalidArgument:
		return http.StatusBadRequest, "invalid sandbox ID"
	case serviceerrors.CodeUnauthenticated:
		return http.StatusUnauthorized, "authentication required"
	case serviceerrors.CodePermissionDenied:
		return http.StatusForbidden, "sandbox access denied"
	case serviceerrors.CodeNotFound:
		return http.StatusNotFound, "sandbox not found"
	case serviceerrors.CodeFailedPrecondition:
		return http.StatusConflict, "sandbox is not available"
	case serviceerrors.CodeUnavailable:
		return http.StatusServiceUnavailable, "sandbox lookup unavailable"
	default:
		return http.StatusInternalServerError, "sandbox lookup failed"
	}
}

func dialFailure(err error) (int, string) {
	var refused *substrate.RouterConnectError
	if errors.As(err, &refused) {
		return http.StatusBadGateway, fmt.Sprintf("sandbox port refused the tunnel (router status %d)", refused.StatusCode)
	}
	return http.StatusServiceUnavailable, "sandbox router unavailable"
}

func reject(w http.ResponseWriter, status int, message string) {
	http.Error(w, message, status)
}

// copyToSandbox copies the client's tunnel bytes to the sandbox. A client
// half-close is passed on when the upstream supports it; otherwise the tunnel
// closes.
func copyToSandbox(upstream io.ReadWriteCloser, body io.Reader) {
	_, err := io.Copy(upstream, body)
	if closer, ok := upstream.(interface{ CloseWrite() error }); ok && err == nil {
		_ = closer.CloseWrite()
		return
	}
	_ = upstream.Close()
}

type flushWriter struct {
	w          io.Writer
	controller *http.ResponseController
}

func (f flushWriter) Write(p []byte) (int, error) {
	n, err := f.w.Write(p)
	if err != nil {
		return n, err
	}
	return n, f.controller.Flush()
}
