package e2efixture

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/golang-jwt/jwt/v5"
	"github.com/stretchr/testify/require"
	ateapipb "go.ate.dev/substrate/api/ateapi/v1"

	apiv1 "github.com/kagent-dev/kagent/go/api/gen/kagent/api/v1"
	"github.com/kagent-dev/kagent/go/core/internal/substrate"
)

// FindSubstrateActor returns the Actor named name in atespace, or nil when
// there is none. An empty atespace searches every atespace.
func FindSubstrateActor(ctx context.Context, system apiv1.SystemServiceClient, atespace, name string) (*ateapipb.Actor, error) {
	for token := ""; ; {
		page, err := system.ListSubstrateActors(ctx, &apiv1.ListSubstrateActorsRequest{
			Atespace: atespace,
			Page:     &apiv1.PageRequest{Limit: 100, PageToken: token},
		})
		if err != nil {
			return nil, err
		}
		if page.GetAteApiError() != "" {
			return nil, fmt.Errorf("list Substrate actors: %s", page.GetAteApiError())
		}
		for _, actor := range page.GetActors() {
			if actor.GetMetadata().GetName() == name {
				return actor, nil
			}
		}
		token = page.GetPage().GetNextPageToken()
		if token == "" {
			return nil, nil
		}
	}
}

// AssertInjectedActorJWT checks that the gateway replaced a credential
// placeholder with a JWT for the executing Actor. It does not verify the
// signature or issuer.
func AssertInjectedActorJWT(t *testing.T, token, audience, actorUID string) {
	t.Helper()
	claims := struct {
		jwt.RegisteredClaims
		Actor substrate.ActorIdentity `json:"actor.ate.dev"`
	}{}
	_, _, err := jwt.NewParser().ParseUnverified(token, &claims)
	require.NoError(t, err)
	require.Equal(t, actorUID, claims.Actor.ActorUID)
	require.Equal(t, jwt.ClaimStrings{audience}, claims.Audience)
	require.NotNil(t, claims.IssuedAt)
	require.NotNil(t, claims.ExpiresAt)
	require.Equal(t, 600*time.Second, claims.ExpiresAt.Sub(claims.IssuedAt.Time))
}
