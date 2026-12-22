package auth

import "context"

// ShareContext grants read-only access from a validated X-Share-Token header,
// to the conversation as it was when its owner shared it.
type ShareContext struct {
	Token  string // the raw share token
	UserID string // owner's user ID — used for DB lookups

	// SessionID is the shared session ID.
	SessionID string

	// ShareID identifies the share the token belongs to.
	ShareID string
	// HistoryID is the share's copy of the conversation, the only history its
	// holder reads.
	HistoryID string
	// ForkCheckpointID is the checkpoint the holder may fork the session from.
	// Empty means the share is read-only.
	ForkCheckpointID string
}

// AllowsFork reports whether the share lets its holder fork the conversation.
func (s *ShareContext) AllowsFork() bool {
	return s != nil && s.ForkCheckpointID != ""
}

// IsForSession reports whether this share grants access to the named session.
func (s *ShareContext) IsForSession(sessionID string) bool {
	return s != nil && s.SessionID != "" && s.SessionID == sessionID
}

// InvalidShareTokenMessage is what a caller is told about a token that names
// no share, whether it was never issued, was revoked, or has expired.
const InvalidShareTokenMessage = "invalid or expired share token"

type shareContextKeyType struct{}

var shareContextKey = shareContextKeyType{}

// ShareContextFrom returns the ShareContext stored in ctx, if any.
func ShareContextFrom(ctx context.Context) (*ShareContext, bool) {
	v, ok := ctx.Value(shareContextKey).(*ShareContext)
	return v, ok && v != nil
}

// ShareContextTo returns a copy of ctx carrying sc.
func ShareContextTo(ctx context.Context, sc *ShareContext) context.Context {
	return context.WithValue(ctx, shareContextKey, sc)
}
