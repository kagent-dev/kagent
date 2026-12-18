package grpcserver

import (
	"fmt"
	"strings"
	"testing"

	"buf.build/go/protovalidate"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"

	apiv1 "github.com/kagent-dev/kagent/go/api/gen/kagent/api/v1"
	pkgauth "github.com/kagent-dev/kagent/go/core/pkg/auth"
)

const testAccessRequestID = "01938a5e-0000-7000-8000-00000000000a"

func TestAccessRequestMethodPolicies(t *testing.T) {
	policies := DefaultMethodPolicies()
	require.Equal(t, pkgauth.AccessRead, policies[apiv1.AccessRequestService_GetAccessRequest_FullMethodName])
	require.Equal(t, pkgauth.AccessUpdate, policies[apiv1.AccessRequestService_GrantForSession_FullMethodName])
	require.Equal(t, pkgauth.AccessRead, policies[apiv1.AccessRequestService_ListSessionGrants_FullMethodName])
	require.Equal(t, pkgauth.AccessDelete, policies[apiv1.AccessRequestService_RevokeSessionGrant_FullMethodName])
}

func TestReadOnlyShareCannotChangeSessionGrants(t *testing.T) {
	for _, test := range []struct {
		name   string
		method string
		want   codes.Code
	}{
		{"Given a read-only share, when it gets an access request, assert that the interceptor passes it to the service", apiv1.AccessRequestService_GetAccessRequest_FullMethodName, codes.OK},
		{"Given a read-only share, when it lists session grants, assert that the interceptor passes it to the service", apiv1.AccessRequestService_ListSessionGrants_FullMethodName, codes.OK},
		{"Given a read-only share, when it grants for a session, assert that the interceptor refuses it", apiv1.AccessRequestService_GrantForSession_FullMethodName, codes.PermissionDenied},
		{"Given a read-only share, when it revokes a session grant, assert that the interceptor refuses it", apiv1.AccessRequestService_RevokeSessionGrant_FullMethodName, codes.PermissionDenied},
	} {
		t.Run(test.name, func(t *testing.T) {
			shares := &testShareStore{sessionShare: &apiv1.SessionShare{SessionId: testSessionID.String()}, ownerUserID: "owner"}
			ctx := metadata.NewIncomingContext(t.Context(), metadata.Pairs("x-share-token", "token"))
			_, err := authenticate(ctx, test.method, &testAuthenticator{session: &testSession{principal: pkgauth.Principal{ID: "visitor"}}}, shares, DefaultMethodPolicies(), nil, nil)
			require.Equal(t, test.want, status.Code(err), "%v", err)
		})
	}
}

func TestAccessRequestValidation(t *testing.T) {
	validator, err := protovalidate.New()
	require.NoError(t, err)
	for _, test := range []struct {
		name    string
		request proto.Message
		valid   bool
	}{
		{"a get with a UUID", &apiv1.GetAccessRequestRequest{AccessRequestId: testAccessRequestID}, true},
		{"a get without a UUID", &apiv1.GetAccessRequestRequest{AccessRequestId: "rem-a"}, false},
		{"a session grant with a request and a session", &apiv1.GrantForSessionRequest{AccessRequestId: testAccessRequestID, SessionId: testAccessRequestID}, true},
		{"a session grant without a session", &apiv1.GrantForSessionRequest{AccessRequestId: testAccessRequestID}, false},
		{"a session grant with a malformed session", &apiv1.GrantForSessionRequest{AccessRequestId: testAccessRequestID, SessionId: "session-1"}, false},
		{"a grant list with a session", &apiv1.ListSessionGrantsRequest{SessionId: testAccessRequestID}, true},
		{"a grant list without a session", &apiv1.ListSessionGrantsRequest{}, false},
		{"a revoke with a key", &apiv1.RevokeSessionGrantRequest{SessionId: testAccessRequestID, Key: "https://api.github.com:443"}, true},
		{"a revoke without a key", &apiv1.RevokeSessionGrantRequest{SessionId: testAccessRequestID}, false},
		{"a revoke with a key over 2 KiB", &apiv1.RevokeSessionGrantRequest{SessionId: testAccessRequestID, Key: strings.Repeat("k", 2049)}, false},
	} {
		t.Run("Given "+test.name+", when it is validated, assert that it is accepted is "+fmt.Sprint(test.valid), func(t *testing.T) {
			err := validator.Validate(test.request)
			require.Equal(t, test.valid, err == nil, "%v", err)
		})
	}
}
