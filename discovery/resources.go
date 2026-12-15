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
	var installedV2 map[string]string
	if registry != nil {
		versions, err := registry.GetCurrentOfAll(ctx)
		if err != nil {
			return nil, fmt.Errorf("read installed V2 Dogu versions: %w", err)
		}
		installedV2 = make(map[string]string, len(versions))
		for _, version := range versions {
			name := version.Name.String()
			if _, exists := installedV2[name]; exists {
				return nil, fmt.Errorf("V2 Dogu %q has more than one installed version entry", name)
			}
			installedV2[name] = version.Version.String()
		}
	}

	resources := make([]Resource, 0, len(dogus.Items)+len(components.Items))
	v3Owners := map[string]string{}
	for _, dogu := range dogus.Items {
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
				return nil, fmt.Errorf("V3 Dogus %q and %q share workload label value %q: %w", other, resource.Name, resource.DoguName, ErrConflictingOwnership)
			}
			v3Owners[resource.DoguName] = resource.Name
			resource.Workloads = ptr.To([]ResourceWorkload{})
		default:
			return nil, fmt.Errorf("Dogu %q has unsupported dogu API version %q", dogu.Name, dogu.Spec.DoguApiVersion)
		}
		if strings.TrimSpace(resource.DoguName) == "" || (resource.Category == DoguV3 && strings.TrimSpace(resource.Version) == "") {
			return nil, fmt.Errorf("Dogu %q has incomplete resource data: name and V3 version are required", dogu.Name)
		}
		resources = append(resources, resource)
	}
	if missing := slices.Sorted(maps.Keys(installedV2)); len(missing) != 0 {
		return nil, fmt.Errorf("installed Dogus without a Dogu resource: %q", missing)
	}

	if len(v3Owners) != 0 {
		workloads, err := r.listWorkloads(ctx, namespace, doguNameLabel)
		if err != nil {
			return nil, fmt.Errorf("discover V3 Dogu workloads: %w", err)
		}
		byDogu := make(map[string]*[]ResourceWorkload, len(v3Owners))
		for i := range resources {
			if resources[i].Category == DoguV3 {
				byDogu[resources[i].DoguName] = resources[i].Workloads
			}
		}
		for _, work := range workloads {
			label := work.meta.Labels[doguNameLabel]
			if list := byDogu[label]; list != nil {
				if work.ref.Name == "" || work.replicas < 0 {
					return nil, fmt.Errorf("V3 Dogu %q has incomplete workload data for %s %q", v3Owners[label], work.ref.Kind, work.ref.Name)
				}
				*list = append(*list, ResourceWorkload{ResourceRef: work.ref, DesiredReplicas: ptr.To(work.replicas)})
			}
		}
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
