package session

import (
	"context"
	"crypto/sha256"
	"errors"

	"github.com/kagent-dev/kagent/go/core/internal/database"
	"github.com/kagent-dev/kagent/go/core/internal/service/serviceerrors"
	"github.com/kagent-dev/kagent/go/core/pkg/auth"
)

// ShareStore resolves the digest of a Session share token.
type ShareStore interface {
	GetSessionShareByTokenHash(context.Context, []byte) (*database.ResolvedSessionShare, error)
}

// ErrInvalidShareToken marks a token that names no usable share, as distinct
// from a caller who may not use shares at all.
var ErrInvalidShareToken = errors.New("share token names no share")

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
	digest := sha256.Sum256([]byte(token))
	resolved, err := store.GetSessionShareByTokenHash(ctx, digest[:])
	if errors.Is(err, database.ErrNotFound) {
		return nil, serviceerrors.NewPermissionDenied(auth.InvalidShareTokenMessage, ErrInvalidShareToken)
	}
	if err != nil {
		return nil, serviceerrors.NewInternal("failed to validate share token", err)
	}
	share := &auth.ShareContext{
		Token: token, UserID: resolved.OwnerUserID, SessionID: resolved.Share.GetSessionId(),
		ShareID: resolved.Share.GetId(),
	}
	if checkpoint := resolved.ForkCheckpoint; checkpoint != nil {
		share.ForkCheckpointID = checkpoint.GetId()
		share.ForkHeadTaskID = checkpoint.GetHeadTaskId()
		share.ForkCheckpointName = checkpoint.GetName()
	}
	return share, nil
}
