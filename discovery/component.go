package discovery

import (
	"context"
	"fmt"

	componentv1 "github.com/cloudogu/k8s-component-lib/api/v1"
	"k8s.io/apimachinery/pkg/labels"
	labelselection "k8s.io/apimachinery/pkg/selection"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

// ownersComponent selects Components marked stateful in the queried namespace.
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
			Owner:   Owner{Type: OwnerComponent, Name: component.Name, Category: Component},
			aliases: []string{component.Name, name},
		})
	}
	return owners, nil
}

func (q *query) collectComponent(ctx context.Context, owner ownerCandidate) error {
	requirement, err := labels.NewRequirement(componentv1.ComponentNameLabelKey, labelselection.In, owner.aliases)
	if err != nil {
		return fmt.Errorf("build workload selector for Component %q: %w", owner.Name, err)
	}
	workloads, err := q.reader.listWorkloads(ctx, q.namespace, labels.NewSelector().Add(*requirement).String())
	if err != nil {
		return err
	}
	for _, work := range workloads {
		if owner.ownsComponentWorkload(work) {
			if err := q.collectWorkloadClaims(ctx, owner, work, nil, nil); err != nil {
				return err
			}
		}
	}
	return nil
}

func (o ownerCandidate) ownsComponentWorkload(w workload) bool {
	return o.matches(w.meta.Labels[componentv1.ComponentNameLabelKey])
}
