package discovery

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"strings"

	componentclient "github.com/cloudogu/k8s-component-lib/client"
	doguv3api "github.com/cloudogu/k8s-dogu-lib/v3/api/v3beta1"
	doguclient "github.com/cloudogu/k8s-dogu-lib/v3/client"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	apps "k8s.io/client-go/kubernetes/typed/apps/v1"
	batch "k8s.io/client-go/kubernetes/typed/batch/v1"
	core "k8s.io/client-go/kubernetes/typed/core/v1"
)

const (
	// doguNameLabel links modern CES workload and PVC metadata to a Dogu.
	doguNameLabel = doguv3api.DoguLabelName
	// backupScopeLabel marks persistent component data for backup and migration.
	backupScopeLabel = "k8s.cloudogu.com/backup-scope"
	// statefulComponentLabel marks a Component CR as eligible for migration.
	statefulComponentLabel = "k8s.cloudogu.com/stateful-component"
)

// Kubernetes supplies clients for the built-in resources Discovery reads.
type Kubernetes interface {
	AppsV1() apps.AppsV1Interface
	BatchV1() batch.BatchV1Interface
	CoreV1() core.CoreV1Interface
}

// New constructs a Discovery using the supplied Kubernetes, Dogu, and Component clients.
func New(kube Kubernetes, dogus doguclient.Interface, components componentclient.ComponentV1Alpha1Interface) Discovery {
	return &reader{kube: kube, dogus: dogus, components: components}
}

// reader runs read-only discovery against the supplied cluster clients.
type reader struct {
	kube       Kubernetes
	dogus      doguclient.Interface
	components componentclient.ComponentV1Alpha1Interface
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

// owners reads the Dogu and Component CRs for the requested categories and
// returns their eligible owners or a Kubernetes read error.
func (q *query) owners(selected selection) ([]ownerCandidate, error) {
	var owners []ownerCandidate
	if selected[DoguV2] || selected[DoguV3] {
		dogus, err := q.reader.listDogus(q.ctx, q.namespace)
		if err != nil {
			return nil, err
		}
		if selected[DoguV3] {
			owners = append(owners, q.ownersV3(dogus)...)
		}
		if selected[DoguV2] {
			owners = append(owners, q.ownersV2(dogus)...)
		}
	}
	if selected[Component] {
		components, err := q.ownersComponent(q.ctx, q.namespace)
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
	version   doguv3api.DoguApiVersion
}

// listDogus reads the fields needed to identify and classify Dogu CRs.
func (r *reader) listDogus(ctx context.Context, namespace string) ([]doguResource, error) {
	list, err := r.dogus.DoguV3beta1().Dogus(namespace).List(ctx, metav1.ListOptions{})
	// A missing V3 endpoint is expected on legacy installations. Errors such as
	// denied access are returned so they cannot hide V3 owners.
	if apierrors.IsNotFound(err) {
		legacy, err := r.dogus.DoguV2().Dogus(namespace).List(ctx, metav1.ListOptions{})
		if err != nil {
			return nil, fmt.Errorf("list Dogus using v2 in namespace %q: %w", namespace, err)
		}
		dogus := make([]doguResource, 0, len(legacy.Items))
		for _, dogu := range legacy.Items {
			dogus = append(dogus, doguResource{
				name:      dogu.Name,
				shortName: shortDoguName(dogu.Spec.Name),
				version:   doguv3api.DoguApiVersionV2,
			})
		}
		return dogus, nil
	}
	if err != nil {
		return nil, fmt.Errorf("list Dogus using v3beta1 in namespace %q: %w", namespace, err)
	}
	dogus := make([]doguResource, 0, len(list.Items))
	for _, dogu := range list.Items {
		dogus = append(dogus, doguResource{
			name:      dogu.Name,
			shortName: shortDoguName(dogu.Spec.Name),
			version:   dogu.Spec.DoguApiVersion,
		})
	}
	return dogus, nil
}

func shortDoguName(name string) string {
	if _, short, found := strings.Cut(name, "/"); found {
		return short
	}
	return name
}

// Inventory collects eligible owners and claims. It looks up each V2 Dogu's
// data PVC by the CR name. Other claims qualify through their workload and
// provenance. Read or validation errors discard the inventory.
func (r *reader) Inventory(ctx context.Context, namespace string, categories ...Category) (Inventory, error) {
	selected, err := selectCategories(categories)
	if err != nil {
		return Inventory{}, err
	}
	if namespace == "" {
		return Inventory{}, fmt.Errorf("discovery requires a namespace")
	}
	query := r.newQuery(ctx, namespace)
	owners, err := query.owners(selected)
	if err != nil {
		return Inventory{}, err
	}
	result := Inventory{Owners: make([]Owner, 0, len(owners)), Claims: []Claim{}}
	for _, owner := range owners {
		result.Owners = append(result.Owners, owner.Owner)
		if owner.Category == DoguV2 {
			if err := query.collectV2DataPVC(owner); err != nil {
				return Inventory{}, err
			}
		}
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
	// Pod references enriches the inventory after the claims have been selected.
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
// volume names for claims that qualify under the current workload. For V2 it
// matches the data PVC named by the Dogu CR. Errors discard the selection.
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
	owners, err := query.owners(selected)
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
