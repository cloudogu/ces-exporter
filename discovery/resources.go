package discovery

import (
	"cmp"
	"context"
	"fmt"
	"maps"
	"slices"
	"strings"

	cesdogu "github.com/cloudogu/ces-commons-lib/dogu"
	componentv1 "github.com/cloudogu/k8s-component-lib/api/v1"
	doguv3 "github.com/cloudogu/k8s-dogu-lib/v3/api/v3beta1"
	"k8s.io/utils/ptr"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

// Resource is an entry in the system equality inventory served by GET /v2/resources.
type Resource struct {
	Owner
	Version   string              `json:"version"`
	DoguName  string              `json:"doguName,omitempty"`
	Workloads *[]ResourceWorkload `json:"workloads,omitempty"`
	PVCs      []ResourcePVC       `json:"pvcs"`
}

// ResourcePVC describes a migration claim within its owning resource.
type ResourcePVC struct {
	PVCName       string `json:"pvcName"`
	CapacityBytes int64  `json:"capacityBytes,omitempty"`
}

// ResourceWorkload describes a controller and its configured replica count.
// The pointer allows consumers to distinguish a missing count from zero.
type ResourceWorkload struct {
	ResourceRef
	DesiredReplicas *int32 `json:"desiredReplicas"`
}

// V2VersionRegistry reads the installed V2 dogu versions on the export side.
type V2VersionRegistry interface {
	GetCurrentOfAll(context.Context) ([]cesdogu.SimpleNameVersion, error)
}

// Resources reads the configuration needed for system equality. It uses live
// controller specifications independently of PVC membership and observed Pods.
// The exporter passes its existing V2 registry. The importer uses the target CR status.
func (r *Reader) Resources(ctx context.Context, namespace string, registry V2VersionRegistry) ([]Resource, error) {
	if namespace == "" {
		return nil, fmt.Errorf("resource discovery requires a namespace")
	}

	var dogus doguv3.DoguList
	if err := r.resources.List(ctx, &dogus, client.InNamespace(namespace)); err != nil {
		return nil, fmt.Errorf("list Dogus using v3beta1 in namespace %q: %w", namespace, err)
	}

	var components componentv1.ComponentList
	if err := r.resources.List(ctx, &components, client.InNamespace(namespace)); err != nil {
		return nil, fmt.Errorf("list Components in namespace %q: %w", namespace, err)
	}
	installedV2, err := installedV2Versions(ctx, registry)
	if err != nil {
		return nil, err
	}
	resources, v3Owners, err := doguResources(dogus.Items, installedV2)
	if err != nil {
		return nil, err
	}
	if err := r.attachResourceWorkloads(ctx, namespace, resources, v3Owners); err != nil {
		return nil, err
	}
	for _, component := range components.Items {
		if component.Status.InstalledVersion != "" {
			resources = append(resources, Resource{
				Owner:   Owner{Type: OwnerComponent, Name: component.Name, Category: Component},
				Version: component.Status.InstalledVersion,
			})
		}
	}
	slices.SortFunc(resources, func(a, b Resource) int {
		return cmp.Or(strings.Compare(string(a.Category), string(b.Category)), strings.Compare(a.Name, b.Name))
	})
	return resources, nil
}

func installedV2Versions(ctx context.Context, registry V2VersionRegistry) (map[string]string, error) {
	if registry == nil {
		return nil, nil
	}
	versions, err := registry.GetCurrentOfAll(ctx)
	if err != nil {
		return nil, fmt.Errorf("read installed V2 Dogu versions: %w", err)
	}
	installed := make(map[string]string, len(versions))
	for _, version := range versions {
		name := version.Name.String()
		if _, exists := installed[name]; exists {
			return nil, fmt.Errorf("duplicate installed version entry for V2 Dogu %q", name)
		}
		installed[name] = version.Version.String()
	}
	return installed, nil
}

// doguResources indexes V3 owners by the label used on their workloads.
func doguResources(dogus []doguv3.Dogu, installedV2 map[string]string) ([]Resource, map[string]int, error) {
	resources := make([]Resource, 0, len(dogus))
	v3Owners := map[string]int{}
	for _, dogu := range dogus {
		resource := Resource{Owner: Owner{Type: OwnerDogu, Name: dogu.Name}, DoguName: dogu.Spec.Name}
		shortName := shortDoguName(dogu.Spec.Name)
		registeredVersion := installedV2[shortName]
		delete(installedV2, shortName)
		switch dogu.Spec.DoguApiVersion {
		case "", doguv3.DoguApiVersionV2:
			resource.Category = DoguV2
			resource.Version = dogu.Status.InstalledVersion
			if installedV2 != nil {
				resource.Version = registeredVersion
				if resource.Version == "" {
					continue // A V2 CR can exist before installation in the source registry.
				}
			}
			if dogu.Spec.DoguNamespace != "" {
				resource.DoguName = dogu.Spec.DoguNamespace + "/" + dogu.Spec.Name
			}
		case doguv3.DoguApiVersionV3:
			resource.Category = DoguV3
			resource.Version = dogu.Spec.Version
			if other, exists := v3Owners[resource.DoguName]; exists {
				return nil, nil, fmt.Errorf("ambiguous workload label %q for V3 Dogus %q and %q: %w", resource.DoguName, resources[other].Name, resource.Name, ErrConflictingOwnership)
			}
			v3Owners[resource.DoguName] = len(resources)
			resource.Workloads = ptr.To([]ResourceWorkload{})
		default:
			return nil, nil, fmt.Errorf("unsupported Dogu API version %q for Dogu %q", dogu.Spec.DoguApiVersion, dogu.Name)
		}
		if strings.TrimSpace(resource.DoguName) == "" || (resource.Category == DoguV3 && strings.TrimSpace(resource.Version) == "") {
			return nil, nil, fmt.Errorf("incomplete resource data for Dogu %q: name and V3 version are required", dogu.Name)
		}
		resources = append(resources, resource)
	}
	if missing := slices.Sorted(maps.Keys(installedV2)); len(missing) != 0 {
		return nil, nil, fmt.Errorf("installed Dogus without a Dogu resource: %q", missing)
	}
	return resources, v3Owners, nil
}

func (r *Reader) attachResourceWorkloads(ctx context.Context, namespace string, resources []Resource, v3Owners map[string]int) error {
	if len(v3Owners) == 0 {
		return nil
	}
	workloads, err := r.listWorkloads(ctx, namespace, doguNameLabel)
	if err != nil {
		return fmt.Errorf("discover V3 Dogu workloads: %w", err)
	}
	for _, work := range workloads {
		i, exists := v3Owners[work.meta.Labels[doguNameLabel]]
		if !exists {
			continue
		}
		owner := resources[i]
		if work.ref.Name == "" || work.replicas < 0 {
			return fmt.Errorf("incomplete workload data for %s %q of V3 Dogu %q", work.ref.Kind, work.ref.Name, owner.Name)
		}
		*owner.Workloads = append(*owner.Workloads, ResourceWorkload{ResourceRef: work.ref, DesiredReplicas: ptr.To(work.replicas)})
	}
	return nil
}
