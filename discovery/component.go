package discovery

import (
	"context"
	"fmt"

	componentv1 "github.com/cloudogu/k8s-component-lib/api/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
)

// componentOwners selects Components marked stateful in the queried namespace
// and records their CR names and Helm release names.
func (r *reader) componentOwners(ctx context.Context, namespace string) ([]ownerCandidate, error) {
	list, err := r.ces.Resource(componentResource).Namespace(namespace).List(ctx, metav1.ListOptions{LabelSelector: statefulComponentLabel + "=true"})
	if err != nil {
		return nil, fmt.Errorf("list migration Components in namespace %q: %w", namespace, err)
	}
	var owners []ownerCandidate
	for _, component := range list.Items {
		if component.GetLabels()[statefulComponentLabel] != "true" {
			continue
		}
		deployNamespace, _, err := unstructured.NestedString(component.Object, "spec", "deployNamespace")
		if err != nil {
			return nil, fmt.Errorf("read Component %q deployment namespace: %w", component.GetName(), err)
		}
		if deployNamespace != "" && deployNamespace != namespace {
			continue
		}
		name, _, err := unstructured.NestedString(component.Object, "spec", "name")
		if err != nil {
			return nil, fmt.Errorf("read Component %q name: %w", component.GetName(), err)
		}
		if name == "" {
			return nil, fmt.Errorf("Component %q is missing spec.name", component.GetName())
		}
		owners = append(owners, ownerCandidate{
			Owner:       Owner{Type: OwnerComponent, Name: component.GetName(), Category: Component},
			aliases:     []string{component.GetName(), name},
			releaseName: name,
		})
	}
	return owners, nil
}

// ownsComponentWorkload matches the component label or proves ownership from
// the deployed Helm manifest. Contradictory release and label evidence fails.
func (q *query) ownsComponentWorkload(o ownerCandidate, w workload) (bool, error) {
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
	manifest, err := q.release(release)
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
