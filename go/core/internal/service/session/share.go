package session

import (
	"context"
	"crypto/sha256"
	"errors"

	"github.com/kagent-dev/kagent/go/core/internal/database"
	"github.com/kagent-dev/kagent/go/core/internal/service/serviceerrors"
	"github.com/kagent-dev/kagent/go/core/pkg/auth"
)

// shareTokenDigestDomain is hashed with a share token. A release that served a
// share as the live conversation hashed the token alone; with the domain its
// lookup finds none of the shares made since, during an upgrade or a rollback.
const shareTokenDigestDomain = "kagent-share-v2:"

// ShareTokenDigest is what a share stores to recognize its token.
func ShareTokenDigest(token string) []byte {
	digest := sha256.Sum256([]byte(shareTokenDigestDomain + token))
	return digest[:]
}

// ShareStore resolves the digest of a Session share token.
type ShareStore interface {
	GetSessionShareByTokenHash(context.Context, []byte) (*database.ResolvedSessionShare, error)
}

// ResolveShare validates an optional share token after the caller authenticates.
// The returned authority supplements the caller's identity; it never replaces it.
func ResolveShare(ctx context.Context, store ShareStore, token string) (*auth.ShareContext, error) {
	if token == "" {
		return nil, nil
	}
	if session, ok := auth.AuthSessionFrom(ctx); ok && session.Principal().RuntimeBinding != nil {
		return nil, serviceerrors.NewPermissionDenied("Actors cannot use share credentials", nil)
	}
	if store == nil {
		return nil, serviceerrors.NewInternal("share-token validation is unavailable", nil)
	}
	resolved, err := store.GetSessionShareByTokenHash(ctx, ShareTokenDigest(token))
	if errors.Is(err, database.ErrNotFound) {
		return nil, serviceerrors.NewPermissionDenied(auth.InvalidShareTokenMessage, nil)
	}
	if err != nil {
		return nil, serviceerrors.NewInternal("failed to validate share token", err)
	}
	return &auth.ShareContext{
		Token: token, UserID: resolved.OwnerUserID, SessionID: resolved.Share.GetSessionId(),
		ShareID: resolved.Share.GetId(), HistoryID: resolved.HistoryID,
		ForkCheckpointID: resolved.ForkCheckpointID,
	}, nil
}
