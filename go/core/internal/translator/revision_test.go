package translator

import (
	"strings"
	"testing"

	a2apb "github.com/a2aproject/a2a-go/v2/a2apb/v1"
	"github.com/stretchr/testify/require"
	atev1 "go.ate.dev/substrate/api/infra/k8s/ate/v1"
	"google.golang.org/protobuf/encoding/protowire"
	"google.golang.org/protobuf/proto"
)

func TestRevisionDigestIncludesSandboxClass(t *testing.T) {
	revision := &Revision{Namespace: "agents", AgentName: "helper"}
	original, err := revision.Digest()
	require.NoError(t, err)
	require.NotEqual(t, "563beefdd1b191baae375aa92e70bcab812a3c4fd2a189cdf74668f1ad45456d", original.String(),
		"the default class must participate in the digest instead of preserving the legacy digest")

	revision.SandboxClass = atev1.SandboxClassGvisor
	gvisor, err := revision.Digest()
	require.NoError(t, err)
	require.Equal(t, original, gvisor, "empty and explicit gVisor select the same runtime")
	require.Equal(t, atev1.SandboxClassGvisor, revision.SandboxClass, "hashing must not mutate the revision")

	revision.SandboxClass = atev1.SandboxClassMicroVM
	microvm, err := revision.Digest()
	require.NoError(t, err)
	require.NotEqual(t, gvisor, microvm, "changing sandbox class must create a new immutable revision")
	repeated, err := revision.Digest()
	require.NoError(t, err)
	require.Equal(t, microvm, repeated)

	revision.SandboxClass = "unsupported"
	invalid, err := revision.Digest()
	require.EqualError(t, err, `unsupported sandbox class "unsupported"`)
	require.True(t, invalid.IsZero())
}

func TestRevisionDigestReplacesNameOnlyWorkerPoolTemplate(t *testing.T) {
	revision := &Revision{Namespace: "tenant-a", AgentName: "helper", WorkerPoolName: "kagent-default", WorkerPoolNamespace: "tenant-a"}
	id, err := revision.Digest()
	require.NoError(t, err)
	require.NotEqual(t, "01d0e398a0a585b884d12b7d9ae7924437ca21d6c44c7461ac869e396980a75e", id.String(),
		"namespace-scoped placement must create a fresh immutable ActorTemplate")
	repeated, err := revision.Digest()
	require.NoError(t, err)
	require.Equal(t, id, repeated)
}

func TestRevisionDigestExcludesProvenance(t *testing.T) {
	revision := &Revision{Namespace: "agents", AgentName: "helper", Provenance: []byte(`[{"kind":"ConfigMap","hash":"first"}]`)}
	first, err := revision.Digest()
	if err != nil {
		t.Fatal(err)
	}
	revision.Provenance = []byte(`[{"kind":"ConfigMap","hash":"second"}]`)
	second, err := revision.Digest()
	if err != nil {
		t.Fatal(err)
	}
	if first != second {
		t.Fatal("source-only change altered runtime revision")
	}
	if len(first.Short()) != 12 || !strings.HasPrefix(first.String(), first.Short()) {
		t.Fatalf("short revision %q is not a prefix of %q", first.Short(), first.String())
	}
}

// Recording the harness must not rename the revisions existing Sessions run on.
func TestRevisionDigestExcludesHarnessType(t *testing.T) {
	t.Run("Given a compiled revision, when its harness type is set, assert that its identity is unchanged", func(t *testing.T) {
		revision := &Revision{Namespace: "agents", AgentName: "helper"}
		without, err := revision.Digest()
		if err != nil {
			t.Fatal(err)
		}

		revision.HarnessType = HarnessTypeCodex
		with, err := revision.Digest()

		if err != nil {
			t.Fatal(err)
		}
		if without != with {
			t.Fatal("harness type altered runtime revision identity")
		}
	})
}

func TestRevisionDigestIncludesConfig(t *testing.T) {
	revision := &Revision{Namespace: "agents", AgentName: "helper", ConfigJSON: []byte(`{"version":5,"runtime_telemetry":{"capture_content":false}}`)}
	first, err := revision.Digest()
	if err != nil {
		t.Fatal(err)
	}
	revision.ConfigJSON = []byte(`{"version":5,"runtime_telemetry":{"capture_content":true}}`)
	second, err := revision.Digest()
	if err != nil {
		t.Fatal(err)
	}
	if first == second {
		t.Fatal("compiled configuration change did not change runtime revision")
	}
}

func TestCompilationWarningsDoNotAffectRevisionDigest(t *testing.T) {
	compilation := &CompileResult{Revision: Revision{Namespace: "agents", AgentName: "helper"}}
	first, err := compilation.Digest()
	if err != nil {
		t.Fatal(err)
	}
	compilation.Warnings = []string{"partial MCP selection is not enforced"}
	if len(compilation.Warnings) != 1 {
		t.Fatalf("warnings = %v, want one warning", compilation.Warnings)
	}
	second, err := compilation.Digest()
	if err != nil {
		t.Fatal(err)
	}
	if first != second {
		t.Fatal("non-behavioral warning changed runtime revision")
	}
}

func TestRevisionDigestIncludesCommand(t *testing.T) {
	revision := &Revision{Namespace: "agents", AgentName: "helper", Command: []string{"/agent"}}
	first, err := revision.Digest()
	if err != nil {
		t.Fatal(err)
	}
	revision.Command = []string{"/other-agent"}
	second, err := revision.Digest()
	if err != nil {
		t.Fatal(err)
	}
	if first == second {
		t.Fatal("command change did not change runtime revision")
	}
}

func TestRevisionDigestIncludesCapabilities(t *testing.T) {
	without, err := (&Revision{CPU: "1", Memory: "1Gi"}).Digest()
	require.NoError(t, err)

	for _, scenario := range []struct {
		name     string
		revision Revision
	}{
		{name: "adds a capability", revision: Revision{CPU: "1", Memory: "1Gi", AddCapabilities: []string{"SETUID"}}},
		{name: "drops a capability", revision: Revision{CPU: "1", Memory: "1Gi", DropCapabilities: []string{"SETUID"}}},
	} {
		t.Run("Given a revision without capabilities, when it "+scenario.name+", assert that its digest changes", func(t *testing.T) {
			digest, err := scenario.revision.Digest()

			require.NoError(t, err)
			require.NotEqual(t, without, digest)
		})
	}

	t.Run("Given a revision that adds a capability, when another drops the same one, assert that their digests differ", func(t *testing.T) {
		added, err := (&Revision{CPU: "1", Memory: "1Gi", AddCapabilities: []string{"SETUID"}}).Digest()
		require.NoError(t, err)

		dropped, err := (&Revision{CPU: "1", Memory: "1Gi", DropCapabilities: []string{"SETUID"}}).Digest()

		require.NoError(t, err)
		require.NotEqual(t, added, dropped)
	})

	t.Run("Given a revision without capabilities, when its capability lists are empty, assert that its digest is unchanged", func(t *testing.T) {
		digest, err := (&Revision{CPU: "1", Memory: "1Gi", AddCapabilities: []string{}, DropCapabilities: []string{}}).Digest()

		require.NoError(t, err)
		require.Equal(t, without, digest, "revisions made before the field existed must keep their digest")
	})
}

func TestRevisionDigestIncludesBinaryAgentCard(t *testing.T) {
	card := &a2apb.AgentCard{Name: "assistant"}
	revision := &Revision{AgentCard: card}
	first, err := revision.Digest()
	require.NoError(t, err)
	card.Name = "changed"
	second, err := revision.Digest()
	require.NoError(t, err)
	require.NotEqual(t, first, second)
	card.ProtoReflect().SetUnknown(protowire.AppendString(protowire.AppendTag(nil, 1000, protowire.BytesType), "future"))
	third, err := revision.Digest()
	require.NoError(t, err)
	require.NotEqual(t, second, third)
	data, err := proto.Marshal(card)
	require.NoError(t, err)
	revision.AgentCard = &a2apb.AgentCard{}
	require.NoError(t, proto.Unmarshal(data, revision.AgentCard))
	roundTrip, err := revision.Digest()
	require.NoError(t, err)
	require.Equal(t, third, roundTrip)
	revision.AgentCard.Name = string([]byte{0xff})
	_, err = revision.Digest()
	require.Error(t, err)
}

func TestRevisionDigestIncludesResources(t *testing.T) {
	revision := Revision{CPU: "1", Memory: "1Gi"}
	before, err := revision.Digest()
	require.NoError(t, err)
	for _, changed := range []Revision{{CPU: "2", Memory: "1Gi"}, {CPU: "1", Memory: "2Gi"}} {
		after, err := changed.Digest()
		require.NoError(t, err)
		require.NotEqual(t, before, after)
	}
}

func TestRevisionDigestIncludesToolImages(t *testing.T) {
	revision := &Revision{Namespace: "agents", AgentName: "helper"}
	withoutTools, err := revision.Digest()
	require.NoError(t, err)
	revision.ToolImages = []ToolImage{}
	empty, err := revision.Digest()
	require.NoError(t, err)
	require.Equal(t, withoutTools, empty, "an empty list must keep existing revision identities")

	reference := "example.com/kubectl@sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	revision.ToolImages = []ToolImage{{Name: "kubectl", Reference: reference}, {Name: "helm", Reference: reference}}
	first, err := revision.Digest()
	require.NoError(t, err)
	require.NotEqual(t, withoutTools, first)

	revision.ToolImages = []ToolImage{{Name: "helm", Reference: reference}, {Name: "kubectl", Reference: reference}}
	reordered, err := revision.Digest()
	require.NoError(t, err)
	require.NotEqual(t, first, reordered, "PATH order is part of the revision")

	revision.ToolImages[0].Reference = "example.com/helm@sha256:bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
	changed, err := revision.Digest()
	require.NoError(t, err)
	require.NotEqual(t, reordered, changed)
}
