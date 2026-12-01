// Package discovery defines the read-only PVC discovery contract shared by
// the CES exporter and importer.
package discovery

import (
	"context"
	"errors"

	corev1 "k8s.io/api/core/v1"
)

// Query errors wrap one of these values when it describes the failure.
// They also include the affected resources where available. Kubernetes and
// registry read failures retain their underlying error.
var (
	// ErrMissingClaim indicates that discovery found evidence for an expected
	// PVC but the claim was absent.
	ErrMissingClaim = errors.New("expected PVC is missing")
	// ErrConflictingOwnership indicates incompatible evidence about an owner.
	ErrConflictingOwnership = errors.New("conflicting PVC ownership")
	// ErrUnsupportedBlockPVC indicates a selected PVC with volume mode Block.
	ErrUnsupportedBlockPVC = errors.New("block PVC is unsupported")
	// ErrUnsupportedWorkload indicates that a pod references a migration
	// candidate through a workload without a supported export endpoint.
	ErrUnsupportedWorkload = errors.New("workload kind is unsupported")
)

// Discovery inventories migration claims in one Kubernetes namespace per query.
// Each query returns a complete result, which may be empty, or a zero result
// and an error. Non-blocking findings are included in successful results.
type Discovery interface {
	// Inventory follows the selected owners through their current workload and
	// claim templates. It includes existing StatefulSet claims for inactive
	// replicas and works when there are no running pods. Migration candidates
	// used by known unsupported controllers are returned as findings.
	Inventory(ctx context.Context, namespace string, categories ...Category) (Inventory, error)

	// ResolvePod returns the selected claims that the pod actually references
	// and that belong to its current workload. The pod must have a namespace
	// and may come from an admission request before it has been stored. A
	// migration candidate on an unsupported controller returns ErrUnsupportedWorkload.
	ResolvePod(ctx context.Context, pod *corev1.Pod, categories ...Category) (PodSelection, error)
}

// Category selects an ownership path. Omitting categories selects all three.
// Multiple categories are combined. An unknown category is an error.
type Category string

const (
	// DoguV2 selects the local-registry path for legacy dogus.
	DoguV2 Category = "doguv2"
	// DoguV3 selects dogus with an explicit V3 declaration on their CRs.
	DoguV3 Category = "doguv3"
	// Component selects components explicitly enabled for migration.
	Component Category = "component"
)

// OwnerType is shared by the two dogu versions so that category selection
// does not change the format of a claim key.
type OwnerType string

const (
	// OwnerDogu identifies a V2 or V3 dogu in a claim key.
	OwnerDogu OwnerType = "dogu"
	// OwnerComponent identifies a platform component in a claim key.
	OwnerComponent OwnerType = "component"
)

// Owner identifies an eligible dogu or component in the queried namespace.
// Name is the CR's metadata.name. For a V2 dogu without a matching CR,
// it is the existing dogu label value for an independently identified dogu.
type Owner struct {
	Type     OwnerType `json:"ownerType"`
	Name     string    `json:"ownerName"`
	Category Category  `json:"category"`
}

// ClaimKey identifies a claim in a namespace inventory. Source and target
// inventories use the same key even when their namespaces differ.
type ClaimKey struct {
	OwnerType OwnerType `json:"ownerType"`
	OwnerName string    `json:"ownerName"`
	PVCName   string    `json:"pvcName"`
}

// Inventory contains the selected owners, claims, and non-blocking findings.
// Owners can be present without claims. A claim appears once per key and
// retains all of its workload references.
type Inventory struct {
	Owners   []Owner   `json:"owners"`
	Claims   []Claim   `json:"claims"`
	Findings []Finding `json:"findings,omitempty"`
}

// Claim connects a PVC to each workload that uses it.
type Claim struct {
	ClaimKey
	Workloads []ClaimWorkload `json:"workloads"`
}

// ClaimWorkload describes a workload and its references to a claim. Pod names
// refer to observed pods in the queried namespace. Ordinal is set for a claim
// from a StatefulSet claim template, including ordinal zero.
type ClaimWorkload struct {
	Workload        ResourceRef `json:"workload"`
	DesiredReplicas int32       `json:"desiredReplicas"`
	Ordinal         *int32      `json:"ordinal,omitempty"`
	PodNames        []string    `json:"podNames,omitempty"`
}

// PodSelection contains the selected mounts and non-blocking findings for a pod.
type PodSelection struct {
	Volumes  []PodVolume `json:"volumes"`
	Findings []Finding   `json:"findings,omitempty"`
}

// PodVolume connects an entry from pod.spec.volumes to an inventory claim.
type PodVolume struct {
	ClaimKey
	VolumeName string `json:"volumeName"`
}

// ResourceRef identifies an object in the queried namespace by kind and name.
type ResourceRef struct {
	Kind string `json:"kind"`
	Name string `json:"name"`
}

// Finding explains an observation that did not prevent a complete result.
type Finding struct {
	Resources []ResourceRef `json:"resources,omitempty"`
	Message   string        `json:"message"`
}
