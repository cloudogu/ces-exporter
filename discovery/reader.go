package discovery

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"strings"

	componentv1 "github.com/cloudogu/k8s-component-lib/api/v1"
	doguv2 "github.com/cloudogu/k8s-dogu-lib/v2/api/v2"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/client-go/dynamic"
	apps "k8s.io/client-go/kubernetes/typed/apps/v1"
	core "k8s.io/client-go/kubernetes/typed/core/v1"
)

const (
	// doguNameLabel links modern CES workload and PVC metadata to a Dogu.
	doguNameLabel = "k8s.cloudogu.com/dogu.name"
	// backupScopeLabel marks persistent component data for backup and migration.
	backupScopeLabel = "k8s.cloudogu.com/backup-scope"
	// statefulComponentLabel marks a Component CR as eligible for migration.
	statefulComponentLabel = "k8s.cloudogu.com/stateful-component"
)

var (
	// doguV2Resource addresses the Dogu API on older CES clusters.
	doguV2Resource = doguv2.GroupVersion.WithResource("dogus")
	// doguV3Resource addresses the Dogu API that exposes spec.doguApiVersion.
	doguV3Resource = doguV2Resource.GroupResource().WithVersion("v3beta1")
	// componentResource addresses CES Component CRs.
	componentResource = componentv1.GroupVersion.WithResource("components")
)

// Kubernetes supplies clients for the built-in resources Discovery reads.
type Kubernetes interface {
	// AppsV1 supplies access to Deployments, ReplicaSets, and StatefulSets.
	AppsV1() apps.AppsV1Interface
	// CoreV1 supplies access to Pods, PVCs, and Helm Secrets.
	CoreV1() core.CoreV1Interface
}

// New constructs a Discovery using the supplied Kubernetes and CES clients.
// The dynamic client reads CES resources and inspects unsupported built-in
// workloads. It preserves the Dogu API version field on V3 clusters.
func New(kube Kubernetes, ces dynamic.Interface) Discovery {
	return &reader{kube: kube, ces: ces}
}

// reader runs read-only discovery against the supplied cluster clients.
type reader struct {
	kube Kubernetes
	ces  dynamic.Interface
}

// selection records which ownership paths a query should evaluate.
type selection map[Category]bool

// selectCategories validates the requested categories and defaults to all paths.
func selectCategories(categories []Category) (selection, error) {
	if len(categories) == 0 {
		return selection{DoguV2: true, DoguV3: true, Component: true}, nil
	}
	selected := make(selection, len(categories))
	for _, category := range categories {
		switch category {
		case DoguV2, DoguV3, Component:
			selected[category] = true
		default:
			return nil, fmt.Errorf("unknown discovery category %q", category)
		}
	}
	return selected, nil
}

// ownerCandidate retains the canonical owner identity and the names that may
// appear on associated resources. For a Component, releaseName is spec.name.
type ownerCandidate struct {
	Owner
	aliases     []string
	releaseName string
}

// matches reports whether a nonempty resource name identifies this owner.
func (o ownerCandidate) matches(name string) bool {
	return name != "" && slices.Contains(o.aliases, name)
}

// owners discovers eligible owners and records V2 claims for a namespace query.
func (q *query) owners(selected selection, pod *corev1.Pod, work *workload) ([]ownerCandidate, error) {
	var owners []ownerCandidate
	if selected[DoguV2] || selected[DoguV3] {
		// V2 also needs the Dogu CRs to exclude PVCs assigned to V3.
		dogus, err := q.reader.listDogus(q.ctx, q.namespace)
		if err != nil {
			return nil, err
		}
		if selected[DoguV3] {
			owners = append(owners, v3Owners(dogus)...)
		}
		if selected[DoguV2] {
			legacy, err := q.v2Owners(dogus, pod, work)
			if err != nil {
				return nil, err
			}
			owners = append(owners, legacy...)
		}
	}
	if selected[Component] {
		components, err := q.reader.componentOwners(q.ctx, q.namespace)
		if err != nil {
			return nil, err
		}
		owners = append(owners, components...)
	}
	return owners, nil
}

// doguResource holds the CR identity, short dogu name, and spec.doguApiVersion.
type doguResource struct {
	name      string
	shortName string
	version   string
}

// listDogus reads the fields needed to identify and classify Dogu CRs.
func (r *reader) listDogus(ctx context.Context, namespace string) ([]doguResource, error) {
	list, err := r.ces.Resource(doguV3Resource).Namespace(namespace).List(ctx, metav1.ListOptions{})
	// A missing V3 endpoint is expected on legacy installations. Errors such as
	// denied access are returned so they cannot hide V3 owners.
	if apierrors.IsNotFound(err) {
		list, err = r.ces.Resource(doguV2Resource).Namespace(namespace).List(ctx, metav1.ListOptions{})
	}
	if err != nil {
		return nil, fmt.Errorf("list Dogus in namespace %q: %w", namespace, err)
	}
	dogus := make([]doguResource, 0, len(list.Items))
	for _, item := range list.Items {
		name, _, err := unstructured.NestedString(item.Object, "spec", "name")
		if err != nil {
			return nil, fmt.Errorf("read Dogu %q spec.name: %w", item.GetName(), err)
		}
		version, _, err := unstructured.NestedString(item.Object, "spec", "doguApiVersion")
		if err != nil {
			return nil, fmt.Errorf("read Dogu %q spec.doguApiVersion: %w", item.GetName(), err)
		}
		if _, short, found := strings.Cut(name, "/"); found {
			name = short
		}
		dogus = append(dogus, doguResource{name: item.GetName(), shortName: name, version: version})
	}
	return dogus, nil
}

// Inventory collects eligible owners and claims. V2 claims qualify by their
// legacy label. Other claims qualify through their workload and provenance.
func (r *reader) Inventory(ctx context.Context, namespace string, categories ...Category) (Inventory, error) {
	selected, err := selectCategories(categories)
	if err != nil {
		return Inventory{}, err
	}
	if namespace == "" {
		return Inventory{}, fmt.Errorf("discovery requires a namespace")
	}
	query := r.newQuery(ctx, namespace)
	owners, err := query.owners(selected, nil, nil)
	if err != nil {
		return Inventory{}, err
	}
	result := Inventory{Owners: make([]Owner, 0, len(owners)), Claims: []Claim{}}
	for _, owner := range owners {
		result.Owners = append(result.Owners, owner.Owner)
	}
	slices.SortFunc(result.Owners, func(a, b Owner) int {
		if cmp := strings.Compare(string(a.Category), string(b.Category)); cmp != 0 {
			return cmp
		}
		return strings.Compare(a.Name, b.Name)
	})
	if len(owners) == 0 {
		return result, nil
	}
	workloads, err := r.listWorkloads(ctx, namespace)
	if err != nil {
		return Inventory{}, err
	}
	for _, workload := range workloads {
		if err := query.collect(workload, owners, nil); err != nil {
			return Inventory{}, err
		}
	}
	if err := query.collectUnsupported(owners); err != nil {
		return Inventory{}, err
	}
	result.Findings = query.findings
	// Pod references enrich the inventory after the claims have been selected.
	for _, claim := range query.claims {
		if len(claim.Workloads) == 0 {
			continue
		}
		if err := r.attachPods(ctx, namespace, query.claims, workloads); err != nil {
			return Inventory{}, err
		}
		break
	}
	for _, name := range slices.Sorted(maps.Keys(query.claims)) {
		result.Claims = append(result.Claims, *query.claims[name])
	}
	return result, nil
}

// ResolvePod resolves the controller of the supplied pod and reports the pod's
// volume names for claims that qualify under the current workload.
func (r *reader) ResolvePod(ctx context.Context, pod *corev1.Pod, categories ...Category) (PodSelection, error) {
	selected, err := selectCategories(categories)
	if err != nil {
		return PodSelection{}, err
	}
	if pod == nil || pod.Namespace == "" {
		return PodSelection{}, fmt.Errorf("discovery requires a pod with a namespace")
	}
	result := PodSelection{Volumes: []PodVolume{}}
	if !hasClaimVolumes(pod.Spec.Volumes) {
		return result, nil
	}
	work, err := r.podWorkload(ctx, pod)
	if err != nil {
		return PodSelection{}, err
	}
	if work == nil {
		return result, nil
	}
	query := r.newQuery(ctx, pod.Namespace)
	owners, err := query.owners(selected, pod, work)
	if err != nil {
		return PodSelection{}, err
	}
	if err := query.collect(*work, owners, pod); err != nil {
		return PodSelection{}, err
	}
	// A diagnostic from a namespace inventory becomes a blocking error when
	// asking for concrete mounts on that pod, since it cannot be exported.
	if len(query.findings) > 0 {
		messages := make([]string, 0, len(query.findings))
		for _, finding := range query.findings {
			messages = append(messages, finding.Message)
		}
		return PodSelection{}, fmt.Errorf("%w: Pod %q: %s", ErrUnsupportedWorkload, pod.Name, strings.Join(messages, ", "))
	}
	for _, volume := range pod.Spec.Volumes {
		claim := volume.PersistentVolumeClaim
		if claim != nil && query.claims[claim.ClaimName] != nil {
			result.Volumes = append(result.Volumes, PodVolume{
				ClaimKey:   query.claims[claim.ClaimName].ClaimKey,
				VolumeName: volume.Name,
			})
		}
	}
	return result, nil
}
