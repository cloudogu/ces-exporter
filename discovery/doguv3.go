package discovery

import (
	doguv3api "github.com/cloudogu/k8s-dogu-lib/v3/api/v3beta1"
	corev1 "k8s.io/api/core/v1"
)

// v3Owners selects Dogu CRs that explicitly declare V3 and records their names
// for matching workload labels.
func (_ *query) ownersV3(dogus []doguResource) []ownerCandidate {
	var owners []ownerCandidate
	for _, dogu := range dogus {
		if dogu.version == doguv3api.DoguApiVersionV3 {
			owners = append(owners, ownerCandidate{
				Owner:   Owner{Type: OwnerDogu, Name: dogu.name, Category: DoguV3},
				aliases: []string{dogu.name, dogu.shortName},
			})
		}
	}
	return owners
}

// ownsV3Workload matches the modern dogu label on the workload itself.
func (o ownerCandidate) ownsV3Workload(w workload) bool {
	return o.matches(w.meta.Labels[doguNameLabel])
}

// selectV3Claim validates labels on a PVC whose Helm or template provenance has
// already been established.
func (o ownerCandidate) selectV3Claim(pvc *corev1.PersistentVolumeClaim) (bool, error) {
	return true, o.validateClaimLabels(pvc)
}
