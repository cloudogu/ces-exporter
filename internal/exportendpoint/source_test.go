package exportendpoint

import (
	"testing"

	"github.com/cloudogu/ces-exporter/discovery"
	"github.com/stretchr/testify/assert"
	"k8s.io/utils/ptr"
)

// claimUsedBy is a claim that the given workloads use.
func claimUsedBy(workloads ...discovery.ClaimWorkload) discovery.Claim {
	return discovery.Claim{Workloads: workloads}
}

// workload is a workload that uses a claim, with the replica ordinal of a
// claim template or nil.
func workload(kind, name string, ordinal *int32) discovery.ClaimWorkload {
	return discovery.ClaimWorkload{Workload: discovery.ResourceRef{Kind: kind, Name: name}, Ordinal: ordinal}
}

func TestSourceOf(t *testing.T) {
	t.Run("deployment exports through all replicas without ordinal", func(t *testing.T) {
		source, ok := SourceOf(claimUsedBy(workload("Deployment", "redmine", nil)))

		assert.True(t, ok)
		assert.Equal(t, Source{
			Workload: discovery.ResourceRef{Kind: "Deployment", Name: "redmine"},
			ID:       "deployment.redmine",
		}, source)
	})

	t.Run("statefulset replica of a claim template keeps its ordinal", func(t *testing.T) {
		source, ok := SourceOf(claimUsedBy(workload("StatefulSet", "nexus", ptr.To[int32](2))))

		assert.True(t, ok)
		assert.Equal(t, Source{
			Workload: discovery.ResourceRef{Kind: "StatefulSet", Name: "nexus"},
			Ordinal:  ptr.To[int32](2),
			ID:       "statefulset.nexus.2",
		}, source)
	})

	t.Run("explicitly mounted claim of a statefulset is exported by replica 0", func(t *testing.T) {
		source, ok := SourceOf(claimUsedBy(workload("StatefulSet", "postgresql", nil)))

		assert.True(t, ok)
		assert.Equal(t, ptr.To[int32](0), source.Ordinal)
		assert.Equal(t, "statefulset.postgresql.0", source.ID)
	})

	t.Run("claim of several workloads is exported by the first by kind and name", func(t *testing.T) {
		claim := claimUsedBy(
			workload("StatefulSet", "alpha", nil),
			workload("Deployment", "zeta", nil),
			workload("Deployment", "beta", nil),
		)

		source, ok := SourceOf(claim)

		assert.True(t, ok)
		assert.Equal(t, "deployment.beta", source.ID)
	})

	t.Run("choice does not depend on the order of the workloads", func(t *testing.T) {
		first, _ := SourceOf(claimUsedBy(workload("Deployment", "b", nil), workload("Deployment", "a", nil)))
		second, _ := SourceOf(claimUsedBy(workload("Deployment", "a", nil), workload("Deployment", "b", nil)))

		assert.Equal(t, "deployment.a", first.ID)
		assert.Equal(t, first, second)
	})

	t.Run("claim that no workload uses has no source", func(t *testing.T) {
		source, ok := SourceOf(claimUsedBy())

		assert.False(t, ok)
		assert.Equal(t, Source{}, source)
	})
}
