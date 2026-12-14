package auth

import "context"

// ShareContext grants read-only access from a validated X-Share-Token header,
// and with ForkCheckpointID lets its holder fork from that one checkpoint.
type ShareContext struct {
	Token  string // the raw share token
	UserID string // owner's user ID — used for DB lookups

	// SessionID is the conversation this token grants access to.
	SessionID string

	// ShareID identifies the share, so a fork can re-check it is still valid.
	ShareID string
	// ForkCheckpointID is the checkpoint the holder may fork from. Empty means
	// the share is read-only. The fields below describe that checkpoint.
	ForkCheckpointID   string
	ForkHeadTaskID     string
	ForkCheckpointName string
}

// AllowsFork reports whether this share lets its holder fork from the checkpoint.
func (s *ShareContext) AllowsFork(checkpointID string) bool {
	return s != nil && s.ForkCheckpointID != "" && s.ForkCheckpointID == checkpointID
}

// IsForSession reports whether this share grants access to the named session.
func (s *ShareContext) IsForSession(sessionID string) bool {
	return s != nil && s.SessionID != "" && s.SessionID == sessionID
}

// InvalidShareTokenMessage is what a caller is told about a token that names
// no usable share: revoked, expired, or never issued.
const InvalidShareTokenMessage = "invalid or expired share token"

type shareContextKeyType struct{}

var shareContextKey = shareContextKeyType{}

// ShareContextFrom returns the ShareContext stored in ctx, if any.
func ShareContextFrom(ctx context.Context) (*ShareContext, bool) {
	v, ok := ctx.Value(shareContextKey).(*ShareContext)
	return v, ok && v != nil
}

// ShareContextTo returns a copy of ctx with sc stored as the share context.
func ShareContextTo(ctx context.Context, sc *ShareContext) context.Context {
	return context.WithValue(ctx, shareContextKey, sc)
}

type rejectedShareTokenKeyType struct{}

var rejectedShareTokenKey = rejectedShareTokenKeyType{}

// RejectedShareTokenTo returns a copy of ctx that records a share token the
// caller sent and that named no usable share. It grants nothing. It exists so
// an operation the caller may finish on their own, such as a fork they already
// began, can still say why a new one is refused.
func RejectedShareTokenTo(ctx context.Context) context.Context {
	return context.WithValue(ctx, rejectedShareTokenKey, true)
}

// ShareTokenRejected reports whether the caller sent a share token that named
// no usable share.
func ShareTokenRejected(ctx context.Context) bool {
	rejected, _ := ctx.Value(rejectedShareTokenKey).(bool)
	return rejected
}
