package discovery

import (
	"context"
	"fmt"
	"slices"

	doguv3api "github.com/cloudogu/k8s-dogu-lib/v3/api/v3beta1"
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

// ownersV3 selects Dogu CRs that explicitly declare V3 and retains their volume status.
func (*query) ownersV3(dogus []doguResource) []ownerCandidate {
	var owners []ownerCandidate
	for _, dogu := range dogus {
		if dogu.version == doguv3api.DoguApiVersionV3 {
			owners = append(owners, ownerCandidate{
				Owner:        Owner{Type: OwnerDogu, Name: dogu.name, Category: DoguV3},
				aliases:      []string{dogu.name, dogu.shortName},
				volumeStatus: dogu.volumeStatus,
			})
		}
	}
	return owners
}

// collectV3Claims uses volume status as the source for claims and workloads.
// A pod query only evaluates the status entries mounted by its current workload.
func (q *query) collectV3Claims(ctx context.Context, owner ownerCandidate, current *workload, podClaims map[string]bool) error {
	for _, status := range owner.volumeStatus {
		if current != nil && (!podClaims[status.ClaimName] || !slices.ContainsFunc(status.MountedBy, func(ref corev1.TypedLocalObjectReference) bool {
			return isAppWorkload(ref) && current.ref == (ResourceRef{Kind: ref.Kind, Name: ref.Name})
		})) {
			continue
		}
		pvc, err := q.getPVC(ctx, status.ClaimName)
		if err != nil {
			return fmt.Errorf("read volumeStatus PVC for V3 Dogu %q: %w", owner.Name, err)
		}
		if pvc == nil {
			return fmt.Errorf("%w: V3 Dogu %q declares PVC %q in volumeStatus", ErrMissingClaim, owner.Name, status.ClaimName)
		}
		if err := owner.validateClaimLabels(pvc); err != nil {
			return err
		}
		key := ClaimKey{OwnerType: owner.Type, OwnerName: owner.Name, PVCName: pvc.Name}
		claim, err := q.inventoryClaim(key, pvc)
		if err != nil {
			return err
		}
		if current != nil {
			if err := q.recordWorkload(owner.Owner, *current); err != nil {
				return err
			}
			continue
		}
		for _, mountedBy := range status.MountedBy {
			if !isAppWorkload(mountedBy) {
				continue
			}
			ref := ResourceRef{Kind: mountedBy.Kind, Name: mountedBy.Name}
			work, err := q.v3Workload(ctx, ref)
			if err != nil {
				return fmt.Errorf("read volumeStatus workload for V3 Dogu %q: %w", owner.Name, err)
			}
			if err := q.recordWorkload(owner.Owner, work); err != nil {
				return err
			}
			var ordinal *int32
			for _, template := range work.claimTemplates {
				if value, ok := claimOrdinal(pvc.Name, template.Name+"-"+work.ref.Name+"-"); ok {
					ordinal = &value
					break
				}
			}
			if err := claim.addWorkload(work, pvc, ordinal); err != nil {
				return fmt.Errorf("V3 Dogu %q: %w", owner.Name, err)
			}
		}
	}
	return nil
}

func isAppWorkload(ref corev1.TypedLocalObjectReference) bool {
	return (ref.APIGroup == nil || *ref.APIGroup == appsv1.GroupName) &&
		(ref.Kind == deploymentKind || ref.Kind == statefulSetKind)
}

func (q *query) v3Workload(ctx context.Context, ref ResourceRef) (workload, error) {
	if work, ok := q.workloads[ref]; ok {
		return work, nil
	}

	key := client.ObjectKey{Namespace: q.namespace, Name: ref.Name}
	if ref.Kind == deploymentKind {
		var deploy appsv1.Deployment
		if err := q.reader.resources.Get(ctx, key, &deploy); err != nil {
			return workload{}, fmt.Errorf("get Deployment %q: %w", ref.Name, err)
		}
		return deployment(&deploy), nil
	}
	var set appsv1.StatefulSet
	if err := q.reader.resources.Get(ctx, key, &set); err != nil {
		return workload{}, fmt.Errorf("get StatefulSet %q: %w", ref.Name, err)
	}
	return statefulSet(&set), nil
}
