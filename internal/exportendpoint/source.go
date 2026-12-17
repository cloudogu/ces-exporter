package exportendpoint

import (
	"cmp"
	"slices"

	"github.com/cloudogu/ces-exporter/discovery"
	"k8s.io/utils/ptr"
)

// kindStatefulSet is the workload kind whose replicas own separate claims.
const kindStatefulSet = "StatefulSet"

// Source is the workload replica that exports a claim, with its endpoint ID.
type Source struct {
	// Workload is the Deployment or StatefulSet whose Pod exports the claim.
	Workload discovery.ResourceRef
	// Ordinal is the StatefulSet replica; nil for a Deployment.
	Ordinal *int32
	// ID is the endpoint ID of the source Pod.
	ID string
}

// SourceOf chooses the workload replica that exports claim. It reports false
// for a claim that no workload uses.
func SourceOf(claim discovery.Claim) (Source, bool) {
	if len(claim.Workloads) == 0 {
		return Source{}, false
	}

	workload := exportingWorkload(claim.Workloads)
	ordinal := sourceOrdinal(workload)
	return Source{Workload: workload.Workload, Ordinal: ordinal, ID: ID(workload.Workload, ordinal)}, true
}

// exportingWorkload chooses the workload that exports a claim used by several
// workloads. The first by kind and name keeps the choice stable across requests.
func exportingWorkload(workloads []discovery.ClaimWorkload) discovery.ClaimWorkload {
	return slices.MinFunc(workloads, func(a, b discovery.ClaimWorkload) int {
		return cmp.Or(
			cmp.Compare(a.Workload.Kind, b.Workload.Kind),
			cmp.Compare(a.Workload.Name, b.Workload.Name),
		)
	})
}

// sourceOrdinal names the StatefulSet replica that exports a claim. A claim
// mounted explicitly instead of from a claim template is exported by replica 0;
// StatefulSets whose ordinals start elsewhere are not supported for such
// claims. Deployment replicas share one endpoint and have no ordinal.
func sourceOrdinal(source discovery.ClaimWorkload) *int32 {
	if source.Workload.Kind != kindStatefulSet {
		return nil
	}

	if source.Ordinal != nil {
		return source.Ordinal
	}

	return ptr.To[int32](0)
}
