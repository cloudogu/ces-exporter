package discovery

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"strings"

	doguv3api "github.com/cloudogu/k8s-dogu-lib/v3/api/v3beta1"
	corev1 "k8s.io/api/core/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

const (
	// doguNameLabel identifies the Dogu on a PVC.
	doguNameLabel = doguv3api.DoguLabelName
	// backupScopeLabel marks persistent component data for backup and migration.
	backupScopeLabel = "k8s.cloudogu.com/backup-scope"
	// statefulComponentLabel marks a Component CR as eligible for migration.
	statefulComponentLabel = "k8s.cloudogu.com/stateful-component"
)

// New constructs a Discovery using the supplied resource reader.
// The resource reader's scheme must register Dogu v3beta1, Component v1, apps/v1,
// and core/v1.
func New(resources client.Reader) *Reader {
	return &Reader{resources: resources}
}

// Reader runs read-only discovery against the supplied resource reader.
type Reader struct {
	resources client.Reader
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
// appear on associated resources.
type ownerCandidate struct {
	Owner
	aliases      []string
	volumeStatus []doguv3api.VolumeStatus
}

// matches reports whether a nonempty resource name identifies this owner.
func (o ownerCandidate) matches(name string) bool {
	return name != "" && slices.Contains(o.aliases, name)
}

// owners reads Dogu and Component CRs with ctx for the selected categories.
// It returns their eligible owners or a read or validation error.
func (q *query) owners(ctx context.Context, selected selection) ([]ownerCandidate, error) {
	var owners []ownerCandidate
	if selected[DoguV2] || selected[DoguV3] {
		dogus, err := q.reader.listDogus(ctx, q.namespace)
		if err != nil {
			return nil, err
		}
		dogus = q.filterDogus(ctx, dogus)
		if selected[DoguV3] {
			owners = append(owners, q.ownersV3(dogus)...)
		}
		if selected[DoguV2] {
			q.v2Owners = q.ownersV2(dogus)
			owners = append(owners, q.v2Owners...)
		}
	}
	if selected[Component] {
		components, err := q.ownersComponent(ctx, "")
		if err != nil {
			return nil, err
		}
		owners = append(owners, components...)
	}
	return owners, nil
}

// doguResource holds the fields needed to identify a Dogu and find its PVCs.
type doguResource struct {
	name         string
	shortName    string
	version      doguv3api.DoguApiVersion
	volumeStatus []doguv3api.VolumeStatus
}

type excludedDogusKey struct{}

// WithExcludedDogus restricts claim discovery for one migration request.
func WithExcludedDogus(ctx context.Context, names []string) context.Context {
	if len(names) == 0 {
		return ctx
	}

	excluded := make(map[string]bool, len(names))
	for _, name := range names {
		if short := shortDoguName(name); short != "" {
			excluded[short] = true
		}
	}

	return context.WithValue(ctx, excludedDogusKey{}, excluded)
}

// Keep ownership evidence for shared claims without reading or validating
// the PVCs belonging only to excluded dogus.
func (q *query) filterDogus(ctx context.Context, dogus []doguResource) []doguResource {
	excluded, _ := ctx.Value(excludedDogusKey{}).(map[string]bool)
	if len(excluded) == 0 {
		return dogus
	}

	q.excludedClaims = make(map[string]string)

	return slices.DeleteFunc(dogus, func(dogu doguResource) bool {
		if !excluded[dogu.name] && !excluded[dogu.shortName] {
			return false
		}

		if dogu.version == doguv3api.DoguApiVersionV3 {
			for _, volume := range dogu.volumeStatus {
				q.excludedClaims[volume.ClaimName] = dogu.name
			}
		} else {
			q.excludedClaims[dogu.name] = dogu.name
		}

		return true
	})
}

// listDogus reads the fields needed to identify and classify Dogu CRs.
func (r *Reader) listDogus(ctx context.Context, namespace string) ([]doguResource, error) {
	var list doguv3api.DoguList
	if err := r.resources.List(ctx, &list, client.InNamespace(namespace)); err != nil {
		return nil, fmt.Errorf("list Dogus using v3beta1 in namespace %q: %w", namespace, err)
	}
	dogus := make([]doguResource, 0, len(list.Items))
	for _, dogu := range list.Items {
		dogus = append(dogus, doguResource{
			name:         dogu.Name,
			shortName:    shortDoguName(dogu.Spec.Name),
			version:      dogu.Spec.DoguApiVersion,
			volumeStatus: dogu.Status.VolumeStatus,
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
// data PVC by the CR name, uses volumeStatus for V3, and follows labeled
// workloads for Components. Read or validation errors discard the inventory.
func (r *Reader) Inventory(ctx context.Context, namespace string, categories ...Category) (Inventory, error) {
	selected, err := selectCategories(categories)
	if err != nil {
		return Inventory{}, err
	}
	if namespace == "" {
		return Inventory{}, fmt.Errorf("discovery requires a namespace")
	}
	query := r.newQuery(namespace)
	owners, err := query.owners(ctx, selected)
	if err != nil {
		return Inventory{}, err
	}
	return query.inventory(ctx, owners)
}

func (r *Reader) InventoryForOwner(ctx context.Context, namespace string, ownerType OwnerType, ownerName string) (Inventory, error) {
	if namespace == "" {
		return Inventory{}, fmt.Errorf("discovery requires a namespace")
	}
	if ownerName == "" {
		return Inventory{}, fmt.Errorf("discovery requires an owner name")
	}
	query := r.newQuery(namespace)
	switch ownerType {
	case OwnerDogu:
		dogus, err := r.listDogus(ctx, namespace)
		if err != nil {
			return Inventory{}, err
		}
		for _, owner := range query.ownersV3(dogus) {
			if owner.Name == ownerName {
				return query.inventory(ctx, []ownerCandidate{owner})
			}
		}
		// Keep V2 candidates to detect ambiguous ownership of the requested
		// Dogu's workloads, even when the ambiguity involves another Dogu.
		query.v2Owners = query.ownersV2(dogus)
		for _, owner := range query.v2Owners {
			if owner.Name == ownerName {
				query.v2Target = &owner
				return query.inventory(ctx, []ownerCandidate{owner})
			}
		}
	case OwnerComponent:
		owners, err := query.ownersComponent(ctx, ownerName)
		if err != nil {
			return Inventory{}, err
		}
		return query.inventory(ctx, owners)
	default:
		return Inventory{}, fmt.Errorf("unknown discovery owner type %q", ownerType)
	}
	return query.inventory(ctx, nil)
}

func (q *query) inventory(ctx context.Context, owners []ownerCandidate) (Inventory, error) {
	result := Inventory{Owners: make([]Owner, 0, len(owners)), Claims: []Claim{}}
	for _, owner := range owners {
		result.Owners = append(result.Owners, owner.Owner)
		var err error
		switch owner.Category {
		case DoguV2:
			err = q.collectV2Claims(ctx, owner)
		case DoguV3:
			err = q.collectV3Claims(ctx, owner, nil, nil)
		case Component:
			err = q.collectComponent(ctx, owner)
		}
		if err != nil {
			return Inventory{}, err
		}
	}
	slices.SortFunc(result.Owners, func(a, b Owner) int {
		if cmp := strings.Compare(string(a.Category), string(b.Category)); cmp != 0 {
			return cmp
		}
		return strings.Compare(a.Name, b.Name)
	})
	if err := q.reader.attachPods(ctx, q.namespace, q.claims, q.workloads); err != nil {
		return Inventory{}, err
	}
	for _, name := range slices.Sorted(maps.Keys(q.claims)) {
		claim := q.claims[name]
		slices.SortFunc(claim.Workloads, func(a, b ClaimWorkload) int {
			return compareWorkloadRefs(a.Workload, b.Workload)
		})
		result.Claims = append(result.Claims, *claim)
	}
	return result, nil
}

// ResolvePod reports the pod's volume names for claims that qualify under
// its current Deployment or StatefulSet. Other pods yield an empty selection.
// For V2 it matches the data PVC named by the Dogu CR. Read or validation
// errors discard the selection.
func (r *Reader) ResolvePod(ctx context.Context, pod *corev1.Pod, categories ...Category) (PodSelection, error) {
	selected, err := selectCategories(categories)
	if err != nil {
		return PodSelection{}, err
	}
	if pod == nil || pod.Namespace == "" {
		return PodSelection{}, fmt.Errorf("discovery requires a pod with a namespace")
	}
	empty := PodSelection{Volumes: []PodVolume{}}
	if !hasClaimVolumes(pod.Spec.Volumes) {
		return empty, nil
	}
	work, err := r.podWorkload(ctx, pod)
	if err != nil {
		return PodSelection{}, err
	}
	if work == nil {
		return empty, nil
	}
	query := r.newQuery(pod.Namespace)
	if err := query.collectPodClaims(ctx, pod, work, selected); err != nil {
		return PodSelection{}, err
	}
	return query.podSelection(pod, work)
}

func (q *query) collectPodClaims(ctx context.Context, pod *corev1.Pod, work *workload, selected selection) error {
	owners, err := q.owners(ctx, selected)
	if err != nil {
		return err
	}
	podClaims := map[string]bool{}
	for _, volume := range pod.Spec.Volumes {
		if claim := volume.PersistentVolumeClaim; claim != nil {
			podClaims[claim.ClaimName] = true
		}
	}
	for _, owner := range owners {
		var err error
		switch {
		case owner.Category == DoguV3:
			err = q.collectV3Claims(ctx, owner, work, podClaims)
		case owner.Category == DoguV2 && owner.ownsV2Workload(*work),
			owner.Category == Component && owner.ownsComponentWorkload(*work):
			err = q.collectWorkloadClaims(ctx, owner, *work, pod, podClaims)
		}
		if err != nil {
			return err
		}
	}
	return nil
}

func (q *query) podSelection(pod *corev1.Pod, work *workload) (PodSelection, error) {
	result := PodSelection{Volumes: []PodVolume{}}
	for _, volume := range pod.Spec.Volumes {
		if ref := volume.PersistentVolumeClaim; ref != nil && q.claims[ref.ClaimName] != nil {
			result.Volumes = append(result.Volumes, PodVolume{
				ClaimKey:   q.claims[ref.ClaimName].ClaimKey,
				VolumeName: volume.Name,
			})
		}
	}
	if len(result.Volumes) == 0 {
		return result, nil
	}
	result.Workload = &work.ref
	if work.ref.Kind == statefulSetKind {
		ordinal, ok := claimOrdinal(pod.Name, work.ref.Name+"-")
		if !ok {
			return PodSelection{}, fmt.Errorf("failed to resolve oridinal for pod %q of StatefulSet %q", pod.Name, work.ref.Name)
		}
		result.Ordinal = &ordinal
	}
	return result, nil
}
