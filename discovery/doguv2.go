package discovery

import (
	"context"
	"fmt"

	doguv2 "github.com/cloudogu/k8s-dogu-lib/v2/api/v2"
	registry "github.com/cloudogu/k8s-registry-lib/dogu"
	corev1 "k8s.io/api/core/v1"
)

// v2Owners starts from installed registry entries and uses matching Dogu CRs
// to choose the canonical owner name or classify the entry under V3.
func (r *reader) v2Owners(ctx context.Context, namespace string, dogus []doguResource) ([]ownerCandidate, error) {
	installed, err := registry.NewDoguVersionRegistry(r.kube.CoreV1().ConfigMaps(namespace)).GetCurrentOfAll(ctx)
	if err != nil {
		return nil, fmt.Errorf("read installed Dogus from local registry in namespace %q: %w", namespace, err)
	}
	var owners []ownerCandidate
	for _, entry := range installed {
		name := entry.Name.String()
		var matches []doguResource
		for _, dogu := range dogus {
			if dogu.name == name || dogu.shortName == name {
				matches = append(matches, dogu)
			}
		}
		if len(matches) > 1 {
			return nil, fmt.Errorf("%w: registry Dogu %q matches multiple Dogu CRs: %v", ErrConflictingOwnership, name, matches)
		}
		owner := ownerCandidate{
			Owner:   Owner{Type: OwnerDogu, Name: name, Category: DoguV2},
			aliases: []string{name},
		}
		if len(matches) == 1 {
			dogu := matches[0]
			// A registry entry is shared by both generations. The CR determines
			// whether it belongs on the V2 path.
			if dogu.version != "" && dogu.version != "v2" {
				continue
			}
			owner.Name = dogu.name
			owner.aliases = append(owner.aliases, dogu.name, dogu.shortName)
		}
		owners = append(owners, owner)
	}
	return owners, nil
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
