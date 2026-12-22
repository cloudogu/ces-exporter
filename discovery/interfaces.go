// Package discovery defines the read-only PVC discovery contract shared by
// the CES exporter and importer.
package discovery

import (
	"context"
	"errors"

	corev1 "k8s.io/api/core/v1"
)

// Query errors wrap one of these values when it describes the failure.
// They also include the affected resources where available. Kubernetes read
// failures retain their underlying error.
var (
	// ErrMissingClaim indicates that discovery found evidence for an expected
	// PVC but the claim was absent.
	ErrMissingClaim = errors.New("expected PVC is missing")
	// ErrConflictingOwnership indicates incompatible evidence about an owner.
	ErrConflictingOwnership = errors.New("conflicting PVC ownership")
	// ErrUnsupportedBlockPVC indicates a selected PVC with volume mode Block.
	ErrUnsupportedBlockPVC = errors.New("block PVC is unsupported")
)

// Discovery inventories migration claims in one Kubernetes namespace per query.
// Each query returns a complete result, which may be empty, or a zero result
// and an error.
type Discovery interface {
	// Inventory selects V2 data PVCs by Dogu CR name and associates available workloads.
	// It reads V3 claims and workloads from Dogu volume status and follows labeled
	// Component workloads, including claims from inactive StatefulSet replicas.
	// Options restrict the categories and Dogus it considers.
	Inventory(ctx context.Context, namespace string, opts ...QueryOption) (Inventory, error)

	// InventoryForOwner selects an eligible Dogu or Component by its CR name.
	// An absent or ineligible owner yields an empty inventory. An eligible
	// owner is included even if it has no claims.
	InventoryForOwner(ctx context.Context, namespace string, ownerType OwnerType, ownerName string) (Inventory, error)

	// ResolvePod returns the selected claims that the pod actually references
	// and that belong to its current workload. For V2 it selects the data
	// PVC named by the Dogu CR. The pod must have a namespace and may come
	// from an admission request before it has been stored. A pod outside a
	// Deployment or StatefulSet yields an empty selection.
	ResolvePod(ctx context.Context, pod *corev1.Pod, categories ...Category) (PodSelection, error)
}
