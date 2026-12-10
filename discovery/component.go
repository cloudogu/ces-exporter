package discovery

import (
	"context"
	"fmt"

	componentv1 "github.com/cloudogu/k8s-component-lib/api/v1"
	corev1 "k8s.io/api/core/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

// componentOwners selects Components marked stateful in the queried namespace
// and records their CR names and Helm release names.
func (q *query) ownersComponent(ctx context.Context, namespace string) ([]ownerCandidate, error) {
	var list componentv1.ComponentList
	if err := q.reader.resources.List(ctx, &list, client.InNamespace(namespace),
		client.MatchingLabels{statefulComponentLabel: "true"}); err != nil {
		return nil, fmt.Errorf("list migration Components in namespace %q: %w", namespace, err)
	}
	var owners []ownerCandidate
	for _, component := range list.Items {
		if component.Labels[statefulComponentLabel] != "true" {
			continue
		}
		if component.Spec.DeployNamespace != "" && component.Spec.DeployNamespace != namespace {
			continue
		}
		name := component.Spec.Name
		if name == "" {
			return nil, fmt.Errorf("component %q is missing spec.name", component.Name)
		}
		owners = append(owners, ownerCandidate{
			Owner:       Owner{Type: OwnerComponent, Name: component.Name, Category: Component},
			aliases:     []string{component.Name, name},
			releaseName: name,
		})
	}
	return owners, nil
}

// ownsComponentWorkload matches the component label or proves ownership from
// the deployed Helm manifest, which it reads with ctx. It returns errors for
// failed reads or contradictory release and label evidence.
func (q *query) ownsComponentWorkload(ctx context.Context, o ownerCandidate, w workload) (bool, error) {
	label := w.meta.Labels[componentv1.ComponentNameLabelKey]
	if o.matches(label) {
		return true, nil
	}
	// The Component operator uses spec.name for the release. Match the live
	// annotations and the deployed manifest before accepting this fallback.
	release := w.meta.Annotations[helmReleaseName]
	if release != o.releaseName || w.meta.Annotations[helmReleaseNamespace] != q.namespace {
		return false, nil
	}
	manifest, err := q.release(ctx, release)
	if err != nil {
		return false, err
	}
	if !manifest.contains(w.ref) {
		return false, nil
	}
	if label != "" {
		return false, fmt.Errorf("%w: %s %q belongs to Component %q by release and Component %q by label",
			ErrConflictingOwnership, w.ref.Kind, w.ref.Name, o.Name, label)
	}
	return true, nil
}

// selectComponentClaim requires backup-scope on the live PVC and validates any
// ownership labels against the previously established owner.
func (o ownerCandidate) selectComponentClaim(pvc *corev1.PersistentVolumeClaim) (bool, error) {
	if _, marked := pvc.Labels[backupScopeLabel]; !marked {
		return false, nil
	}
	return true, o.validateClaimLabels(pvc)
}
