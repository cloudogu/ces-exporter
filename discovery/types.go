package discovery

// Category selects an ownership path. Omitting categories selects all three.
// Multiple categories are combined. An unknown category is an error.
type Category string

const (
	// DoguV2 selects the data PVC named by each V2 Dogu CR.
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

// Valid reports whether the owner type is one of the defined types.
func (t OwnerType) Valid() bool {
	return t == OwnerDogu || t == OwnerComponent
}

// Owner identifies an eligible dogu or component in the queried namespace.
// Name is the CR's metadata.name.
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

// Inventory contains the selected owners and claims.
// Owners can be present without claims. A claim appears once per key and
// retains all of its workload references.
type Inventory struct {
	Owners []Owner `json:"owners"`
	Claims []Claim `json:"claims"`
}

// Claim describes a PVC and any discovered workloads that use it.
type Claim struct {
	ClaimKey
	// CapacityBytes is the confirmed storage capacity. Zero means unavailable.
	CapacityBytes int64           `json:"capacityBytes,omitempty"`
	Workloads     []ClaimWorkload `json:"workloads"`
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

// PodSelection contains the workload and selected mounts in pod volume order.
type PodSelection struct {
	Workload *ResourceRef `json:"workload,omitempty"`
	Ordinal  *int32       `json:"ordinal,omitempty"`
	Volumes  []PodVolume  `json:"volumes"`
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
