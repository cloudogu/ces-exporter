package discovery

import (
	"context"
	"fmt"

	doguv2 "github.com/cloudogu/k8s-dogu-lib/v3/api/v2"
	doguv3api "github.com/cloudogu/k8s-dogu-lib/v3/api/v3beta1"
)

// ownersV2 returns the owners of Dogu CRs that explicitly declare V2 or use
// the default V2 semantics.
func (*query) ownersV2(dogus []doguResource) []ownerCandidate {
	var owners []ownerCandidate
	for _, dogu := range dogus {
		if dogu.version == "" || dogu.version == doguv3api.DoguApiVersionV2 {
			owners = append(owners, ownerCandidate{
				Owner:   Owner{Type: OwnerDogu, Name: dogu.name, Category: DoguV2},
				aliases: []string{dogu.name, dogu.shortName},
			})
		}
	}
	return owners
}

// collectV2DataPVC adds the legacy data PVC named by the V2 Dogu CR, as in
// Dogu.GetDataPVC. It uses ctx to read the PVC. A Dogu can have no persistent
// data. A current workload reference to an absent data PVC is checked
// separately during collection.
// Read errors, conflicting ownership, and block mode abort the inventory.
func (q *query) collectV2DataPVC(ctx context.Context, owner ownerCandidate) error {
	pvc, err := q.getPVC(ctx, owner.Name)
	if err != nil {
		return fmt.Errorf("read data PVC for V2 Dogu %q: %w", owner.Name, err)
	}
	if pvc == nil {
		return nil
	}
	if err := owner.validateClaimLabels(pvc); err != nil {
		return err
	}
	key := ClaimKey{OwnerType: owner.Type, OwnerName: owner.Name, PVCName: pvc.Name}
	_, err = q.inventoryClaim(key, pvc)
	return err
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
