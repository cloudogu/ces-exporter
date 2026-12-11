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

// collectV2Claims reads one Dogu's data PVC and associates its workloads.
func (q *query) collectV2Claims(ctx context.Context, owner ownerCandidate) error {
	pvc, err := q.getPVC(ctx, owner.Name)
	if err != nil {
		return fmt.Errorf("read data PVC for V2 Dogu %q: %w", owner.Name, err)
	}
	// A Dogu can have no data PVC. A current workload mount makes it required.
	if pvc != nil {
		if err := owner.validateClaimLabels(pvc); err != nil {
			return err
		}
		key := ClaimKey{OwnerType: owner.Type, OwnerName: owner.Name, PVCName: pvc.Name}
		if _, err := q.inventoryClaim(key, pvc); err != nil {
			return err
		}
	}
	if q.v2Workloads == nil {
		if err := q.loadV2Workloads(ctx); err != nil {
			return err
		}
	}
	for _, work := range q.v2Workloads[owner.Owner] {
		if err := q.collectWorkloadClaims(ctx, owner, work, nil, nil); err != nil {
			return err
		}
	}
	return nil
}

// loadV2Workloads indexes the shared workload list and checks for ambiguous owners.
func (q *query) loadV2Workloads(ctx context.Context) error {
	workloads, err := q.reader.listWorkloads(ctx, q.namespace, "")
	if err != nil {
		return err
	}
	byOwner := make(map[Owner][]workload, len(q.v2Owners))
	for _, work := range workloads {
		if !hasClaimVolumes(work.template.Spec.Volumes) || (q.v2Target != nil && !q.v2Target.ownsV2Workload(work)) {
			continue
		}
		for _, owner := range q.v2Owners {
			if owner.ownsV2Workload(work) {
				if err := q.recordWorkload(owner.Owner, work); err != nil {
					return err
				}
				byOwner[owner.Owner] = append(byOwner[owner.Owner], work)
			}
		}
	}
	q.v2Workloads = byOwner
	return nil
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
