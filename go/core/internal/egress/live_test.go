package egress

import (
	"fmt"
	"slices"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/kagent-dev/kagent/go/core/pkg/egresspolicy"
)

func canonicalTestAccess(t *testing.T, destinations []string, credentials ...Credential) Access {
	t.Helper()
	access, err := CanonicalAccess(destinations, credentials, nil)
	require.NoError(t, err)
	return access
}

func cloneAccess(a Access) Access {
	return Access{Destinations: slices.Clone(a.Destinations), Credentials: slices.Clone(a.Credentials), TokenPassthroughTargets: slices.Clone(a.TokenPassthroughTargets)}
}

func TestIntersectAccess(t *testing.T) {
	binding := Credential{Origin: "https://a.example.com", Header: "authorization", URI: "ate-secret://k8s.io/default/team/key/token"}
	a := canonicalTestAccess(t, []string{"https://a.example.com:443", "https://removed.example.com"}, binding)
	changed := a.Credentials[0]
	changed.Prefix = "Bearer "
	b := Access{Destinations: []string{"https://a.example.com:443", "https://new.example.com:443"}, Credentials: []Credential{changed, a.Credentials[0]}}
	beforeA, beforeB := cloneAccess(a), cloneAccess(b)
	require.Equal(t, Access{Destinations: []string{a.Destinations[0]}, Credentials: a.Credentials}, IntersectAccess(a, b))
	b.Credentials = []Credential{changed}
	require.Empty(t, IntersectAccess(a, b).Credentials, "changed credential values are additions")
	b.Credentials = beforeB.Credentials
	require.Equal(t, beforeA, a)
	require.Equal(t, beforeB, b)
}

func TestFilterConflicts(t *testing.T) {
	binding := Credential{Origin: "https://model.example.com:443", Header: "authorization", URI: "ate-secret://k8s.io/default/team/model/token"}
	base := canonicalTestAccess(t, []string{binding.Origin}, binding)
	conflict := binding
	conflict.URI = "ate-secret://k8s.io/default/team/other/token"
	const extra = "https://tickets.example.com:443"
	tokenBase, err := CanonicalAccess([]string{binding.Origin}, nil, []egresspolicy.GatewayTarget{{Origin: binding.Origin, Header: "authorization", Prefix: "Bearer "}})
	require.NoError(t, err)
	_, err = MergeAccess(Access{}, tokenBase)
	require.ErrorContains(t, err, "grants cannot carry tokenPassthrough targets")
	for _, test := range []struct {
		name               string
		base, grants, want Access
		dropped            []string
	}{
		{name: "additive", base: base, grants: canonicalTestAccess(t, []string{extra}), want: canonicalTestAccess(t, []string{extra})},
		{name: "duplicate", base: base, grants: base, want: base},
		{name: "credential conflict keeps network access", base: base, grants: canonicalTestAccess(t, []string{binding.Origin, extra}, conflict),
			want: canonicalTestAccess(t, []string{binding.Origin, extra}), dropped: []string{binding.Origin}},
		{name: "protocol conflict keeps other grants", base: base, grants: canonicalTestAccess(t, []string{"http://model.example.com:443", extra}),
			want: canonicalTestAccess(t, []string{extra}), dropped: []string{"http://model.example.com:443"}},
		{name: "token passthrough", base: tokenBase,
			grants: canonicalTestAccess(t, []string{binding.Origin, extra}, binding), want: canonicalTestAccess(t, []string{binding.Origin, extra}), dropped: []string{binding.Origin}},
	} {
		t.Run(test.name, func(t *testing.T) {
			beforeBase, beforeGrants := cloneAccess(test.base), cloneAccess(test.grants)
			filtered, dropped := FilterConflicts(test.base, test.grants)
			require.Equal(t, test.want, filtered)
			require.Equal(t, test.dropped, dropped)
			effective, session, err := EffectiveAccess(test.base, test.grants, nil)
			require.NoError(t, err)
			want, err := MergeAccess(test.base, test.want)
			require.NoError(t, err)
			require.Equal(t, want, effective)
			require.Empty(t, session)
			require.Equal(t, beforeBase, test.base)
			require.Equal(t, beforeGrants, test.grants)
		})
	}
}

func TestFilterConflictsLimits(t *testing.T) {
	var destinations []string
	for i := range 255 {
		destinations = append(destinations, fmt.Sprintf("https://host%03d.example.com:443", i))
	}
	base := canonicalTestAccess(t, destinations)
	for _, input := range [][]string{
		{"https://z.example.com", "https://a.example.com"},
		{"https://a.example.com", "https://z.example.com"},
	} {
		filtered, dropped := FilterConflicts(base, canonicalTestAccess(t, input))
		require.Equal(t, []string{"https://a.example.com:443"}, filtered.Destinations)
		require.Equal(t, []string{"https://z.example.com:443"}, dropped)
	}
	var credentials []Credential
	for i := range 16 {
		credentials = append(credentials, Credential{Origin: "https://model.example.com:443", Header: fmt.Sprintf("x-header-%02d", i), URI: "ate-secret://k8s.io/default/team/auth/token"})
	}
	base = canonicalTestAccess(t, []string{credentials[0].Origin}, credentials...)
	extra := credentials[0]
	extra.Header = "x-new"
	grants := canonicalTestAccess(t, base.Destinations, extra)
	filtered, dropped := FilterConflicts(base, grants)
	require.Empty(t, filtered.Credentials)
	require.Equal(t, base.Destinations, filtered.Destinations)
	require.Equal(t, base.Destinations, dropped)
}

func TestEffectiveAccessSessionGrants(t *testing.T) {
	token := Credential{Origin: "https://api.github.com:443", Header: "authorization", URI: "ate-secret://k8s.io/default/team/github/token"}
	base := canonicalTestAccess(t, []string{"https://model.example.com:443"})
	scenarios := []struct {
		name         string
		grants       Access
		session      []string
		destinations []string
		credentials  []Credential
		states       []SessionGrantStatus
	}{
		{
			name:         "an uncovered origin",
			session:      []string{"https://api.github.com"},
			destinations: []string{"https://api.github.com:443", "https://model.example.com:443"},
			states:       []SessionGrantStatus{{Origin: "https://api.github.com:443"}},
		},
		{
			name:         "an origin that a wildcard grant with a credential covers",
			grants:       canonicalTestAccess(t, []string{"https://*.github.com"}),
			session:      []string{"https://api.github.com:443"},
			destinations: []string{"https://*.github.com:443", "https://model.example.com:443"},
			states:       []SessionGrantStatus{{Origin: "https://api.github.com:443", DroppedReason: DroppedCovered}},
		},
		{
			name:         "an origin that an exact grant with a credential covers",
			grants:       canonicalTestAccess(t, []string{token.Origin}, token),
			session:      []string{token.Origin},
			destinations: []string{token.Origin, "https://model.example.com:443"},
			credentials:  []Credential{token},
			states:       []SessionGrantStatus{{Origin: token.Origin, DroppedReason: DroppedCovered}},
		},
		{
			name:         "an origin on the base's port with another protocol",
			session:      []string{"http://model.example.com:443", "https://api.github.com"},
			destinations: []string{"https://api.github.com:443", "https://model.example.com:443"},
			states: []SessionGrantStatus{
				{Origin: "http://model.example.com:443", DroppedReason: DroppedConflict},
				{Origin: "https://api.github.com:443"},
			},
		},
	}
	for _, s := range scenarios {
		t.Run("Given session grants, when merging "+s.name+", assert that only covered or conflicting origins are dropped", func(t *testing.T) {
			access, states, err := EffectiveAccess(base, s.grants, s.session)
			require.NoError(t, err)
			require.Equal(t, s.destinations, access.Destinations)
			require.Equal(t, s.credentials, access.Credentials)
			require.Equal(t, s.states, states)
		})
	}
	t.Run("Given a malformed session grant, when merging, assert that the merge fails closed", func(t *testing.T) {
		_, _, err := EffectiveAccess(base, Access{}, []string{"https://api.github.com/path"})
		require.Error(t, err)
	})
}
