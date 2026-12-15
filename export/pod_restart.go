package export

import (
	"context"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"time"

	"github.com/cloudogu/ces-exporter/discovery"
	"github.com/cloudogu/ces-exporter/internal/exportwebhook"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/util/wait"
	coreclient "k8s.io/client-go/kubernetes/typed/core/v1"
)

const (
	// replacementTimeout limits the time allowed for one Pod replacement.
	replacementTimeout = 10 * time.Minute
	// replacementPollInterval controls how often a pending replacement is checked.
	replacementPollInterval = time.Second
)

// PodRestarter replaces existing migration Pods so the webhook can inject their sidecars.
type PodRestarter struct {
	namespace string
	discovery discovery.Discovery
	pods      coreclient.PodInterface
}

// NewPodRestarter prepares sequential replacement using the shared Discovery
// and a Pod client scoped to namespace. Both clients must be initialized.
func NewPodRestarter(namespace string, discover discovery.Discovery, pods coreclient.PodInterface) *PodRestarter {
	return &PodRestarter{namespace: namespace, discovery: discover, pods: pods}
}

// restart selects the original Pods from one Discovery inventory and replaces
// them in name order. A workload scaled to zero fails the run before any Pod
// deletion. API errors and unready replacements stop further replacements.
func (r *PodRestarter) restart(ctx context.Context) error {
	inventory, err := r.discovery.Inventory(ctx, r.namespace)
	if err != nil {
		return fmt.Errorf("discover export Pods: %w", err)
	}

	// Check the desired replica count even if Pods are still terminating.
	if sErr := scaledToZero(inventory); sErr != nil {
		return sErr
	}

	selected := make(map[string]bool)
	for _, claim := range inventory.Claims {
		for _, workload := range claim.Workloads {
			for _, name := range workload.PodNames {
				selected[name] = true
			}
		}
	}
	if len(selected) == 0 {
		return nil
	}

	snapshot, err := r.pods.List(ctx, metav1.ListOptions{})
	if err != nil {
		return fmt.Errorf("failed to list original export Pods: %w", err)
	}
	slices.SortFunc(snapshot.Items, func(a, b corev1.Pod) int { return strings.Compare(a.Name, b.Name) })
	// A previous run may have stopped while an injected replacement was still
	// starting. Defer further deletions until that Pod is ready.
	for i := range snapshot.Items {
		pod := &snapshot.Items[i]
		if selected[pod.Name] && pod.DeletionTimestamp == nil && exportwebhook.HasInjectedSidecar(pod) && !podReady(pod) {
			return fmt.Errorf("export Pod %q with injected sidecar is not Ready", pod.Name)
		}
	}
	for i := range snapshot.Items {
		pod := &snapshot.Items[i]
		if !selected[pod.Name] || pod.Status.Phase == corev1.PodSucceeded || pod.Status.Phase == corev1.PodFailed {
			continue
		}
		if exportwebhook.HasInjectedSidecar(pod) && pod.DeletionTimestamp == nil {
			continue
		}
		if err := r.replace(ctx, pod); err != nil {
			return err
		}
	}
	return nil
}

// replace deletes only the original Pod UID and waits for a new Ready Pod
// from its controller with a webhook-injected sidecar.
func (r *PodRestarter) replace(ctx context.Context, pod *corev1.Pod) error {
	owner := metav1.GetControllerOf(pod)
	if pod.UID == "" || owner == nil || owner.UID == "" || (owner.Kind != "ReplicaSet" && owner.Kind != "StatefulSet") {
		return fmt.Errorf("cannot identify the controller of export Pod %q", pod.Name)
	}
	current, err := r.pods.List(ctx, metav1.ListOptions{})
	if err != nil {
		return fmt.Errorf("failed to list Pods before replacing %q: %w", pod.Name, err)
	}
	// Take a fresh baseline so neither an existing sibling nor the replacement
	// from the previous deletion can satisfy this wait.
	previous := make(map[types.UID]bool, len(current.Items))
	for i := range current.Items {
		previous[current.Items[i].UID] = true
	}
	if !previous[pod.UID] {
		return fmt.Errorf("export Pod %q changed since discovery", pod.Name)
	}
	if pod.DeletionTimestamp == nil {
		slog.InfoContext(ctx, "Replacing export Pod", "namespace", r.namespace, "pod", pod.Name)
		if err := r.pods.Delete(ctx, pod.Name, metav1.DeleteOptions{Preconditions: &metav1.Preconditions{UID: &pod.UID}}); err != nil {
			return fmt.Errorf("failed to delete export Pod %q: %w", pod.Name, err)
		}
	}

	err = wait.PollUntilContextTimeout(ctx, replacementPollInterval, replacementTimeout, true, func(ctx context.Context) (bool, error) {
		pods, err := r.pods.List(ctx, metav1.ListOptions{})
		if err != nil {
			return false, err
		}
		return slices.ContainsFunc(pods.Items, func(candidate corev1.Pod) bool {
			if candidate.UID == "" || previous[candidate.UID] || candidate.DeletionTimestamp != nil {
				return false
			}
			if owner.Kind == "StatefulSet" && candidate.Name != pod.Name {
				return false
			}
			controller := metav1.GetControllerOf(&candidate)
			return controller != nil && controller.UID == owner.UID &&
				exportwebhook.HasInjectedSidecar(&candidate) && podReady(&candidate)
		}), nil
	})
	if err != nil {
		return fmt.Errorf("wait for Ready replacement with export sidecar for Pod %q: %w", pod.Name, err)
	}
	return nil
}

// scaledToZero reports the first workload that is scaled to zero replicas
// while it uses a migration PVC. Its data cannot be exported.
func scaledToZero(inventory discovery.Inventory) error {
	for _, claim := range inventory.Claims {
		for _, workload := range claim.Workloads {
			if workload.DesiredReplicas == 0 {
				return fmt.Errorf("%s %q is scaled to zero replicas but uses migration PVC %q. Scale up %q to resolve this error", workload.Workload.Kind, workload.Workload.Name, claim.PVCName, workload.Workload.Name)
			}
		}
	}
	return nil
}

// podReady reports whether Kubernetes marked the supplied Pod Ready.
func podReady(pod *corev1.Pod) bool {
	return slices.ContainsFunc(pod.Status.Conditions, func(condition corev1.PodCondition) bool {
		return condition.Type == corev1.PodReady && condition.Status == corev1.ConditionTrue
	})
}
