package discovery

import (
	"fmt"
	"maps"
	"slices"

	doguv2 "github.com/cloudogu/k8s-dogu-lib/v3/api/v2"
	doguv3api "github.com/cloudogu/k8s-dogu-lib/v3/api/v3beta1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// v2Owners identifies V2 owners from CRs and legacy-labeled PVCs. A namespace
// query also records those claims before looking for workload references.
func (q *query) ownersV2(dogus []doguResource, pod *corev1.Pod, work *workload) ([]ownerCandidate, error) {
	pvcs, err := q.legacyPVCs(pod, work)
	if err != nil {
		return nil, err
	}
	owners := make(map[string]ownerCandidate)
	for _, dogu := range dogus {
		if dogu.version == "" || dogu.version == doguv3api.DoguApiVersionV2 {
			owners[dogu.name] = ownerCandidate{
				Owner:   Owner{Type: OwnerDogu, Name: dogu.name, Category: DoguV2},
				aliases: []string{dogu.name, dogu.shortName},
			}
		}
	}
	for _, pvc := range pvcs {
		name := pvc.Labels[doguv2.DoguLabelName]
		if name == "" {
			return nil, fmt.Errorf("PVC %q in namespace %q has an empty %s label", pvc.Name, q.namespace, doguv2.DoguLabelName)
		}
		var matches []doguResource
		for _, dogu := range dogus {
			if dogu.name == name || dogu.shortName == name {
				matches = append(matches, dogu)
			}
		}
		if len(matches) > 1 {
			return nil, fmt.Errorf("%w: PVC %q dogu label %q matches multiple Dogu CRs: %v", ErrConflictingOwnership, pvc.Name, name, matches)
		}
		if len(matches) == 1 {
			// A V3 Dogu can still carry the legacy label. The CR takes
			// precedence so the mixed inventory keeps one owner per claim.
			name = matches[0].name
			if _, v2 := owners[name]; !v2 {
				continue
			}
		}
		owner, known := owners[name]
		if !known {
			owner = ownerCandidate{
				Owner:   Owner{Type: OwnerDogu, Name: name, Category: DoguV2},
				aliases: []string{name},
			}
			owners[name] = owner
		}
		if pod == nil {
			// A legacy claim remains in scope even without a workload. Only
			// the pod query requires a current workload before selecting it.
			if err := owner.validateClaimLabels(pvc); err != nil {
				return nil, err
			}
			key := ClaimKey{OwnerType: owner.Type, OwnerName: owner.Name, PVCName: pvc.Name}
			if err := q.recordClaimOwner(key); err != nil {
				return nil, err
			}
			if _, err := q.inventoryClaim(key, pvc); err != nil {
				return nil, err
			}
		}
	}
	result := make([]ownerCandidate, 0, len(owners))
	for _, name := range slices.Sorted(maps.Keys(owners)) {
		result = append(result, owners[name])
	}
	return result, nil
}

// legacyPVCs uses the previous importer's label-existence selection. For a
// pod query it applies the same test to claims still used by its workload.
func (q *query) legacyPVCs(pod *corev1.Pod, work *workload) ([]*corev1.PersistentVolumeClaim, error) {
	if pod == nil {
		// In Kubernetes selectors a bare label key means the label exists.
		list, err := q.reader.kube.CoreV1().PersistentVolumeClaims(q.namespace).List(q.ctx, metav1.ListOptions{
			LabelSelector: doguv2.DoguLabelName,
		})
		if err != nil {
			return nil, fmt.Errorf("list V2 Dogu PVCs in namespace %q: %w", q.namespace, err)
		}
		pvcs := make([]*corev1.PersistentVolumeClaim, 0, len(list.Items))
		for i := range list.Items {
			pvc := &list.Items[i]
			q.pvcs[pvc.Name] = pvc
			pvcs = append(pvcs, pvc)
		}
		return pvcs, nil
	}

	// A pod from an old ReplicaSet can reference claims the current template
	// has dropped. Keep those claims out of owner discovery for this query.
	current := make(map[string]bool)
	for _, volume := range work.template.Spec.Volumes {
		if ref := volume.PersistentVolumeClaim; ref != nil {
			current[ref.ClaimName] = true
		}
	}
	for _, template := range work.claimTemplates {
		if name, _, ok := work.podTemplateClaim(template.Name, pod.Name); ok {
			current[name] = true
		}
	}
	var pvcs []*corev1.PersistentVolumeClaim
	seen := make(map[string]bool)
	for _, volume := range pod.Spec.Volumes {
		ref := volume.PersistentVolumeClaim
		if ref == nil || !current[ref.ClaimName] || seen[ref.ClaimName] {
			continue
		}
		seen[ref.ClaimName] = true
		pvc, err := q.getPVC(ref.ClaimName)
		if err != nil {
			return nil, fmt.Errorf("read PVC %q for Pod %q: %w", ref.ClaimName, pod.Name, err)
		}
		if pvc != nil {
			if _, labeled := pvc.Labels[doguv2.DoguLabelName]; labeled {
				pvcs = append(pvcs, pvc)
			}
		}
	}
	return pvcs, nil
}

// ownsV2Workload checks legacy dogu labels and references to a V2 Dogu CR.
func (o ownerCandidate) ownsV2Workload(w workload) bool {
	if o.matches(w.meta.Labels[doguv2.DoguLabelName]) || o.matches(w.template.Labels[doguv2.DoguLabelName]) {
		return true
	}
	for _, ref := range w.meta.OwnerReferences {
		if ref.Kind == "Dogu" && ref.APIVersion == doguv2.GroupVersion.String() && o.matches(ref.Name) {
			return true
		}
	}
	return false
}

// selectV2Claim requires the legacy dogu label on the referenced PVC.
func (o ownerCandidate) selectV2Claim(pvc *corev1.PersistentVolumeClaim) bool {
	return o.matches(pvc.Labels[doguv2.DoguLabelName])
}
