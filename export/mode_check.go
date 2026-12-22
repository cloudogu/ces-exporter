package export

import (
	"cmp"
	"context"
	"fmt"
	"slices"

	"github.com/cloudogu/ces-exporter/discovery"
	"github.com/cloudogu/ces-exporter/internal/exportwebhook"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

// ModeState tells whether the webhook export mode is ready for the importer.
type ModeState string

const (
	// ModeActive means every export Pod runs with an exporter sidecar.
	ModeActive ModeState = "active"
	// ModeInactive means the export mode is disabled or not yet ready.
	ModeInactive ModeState = "inactive"
)

// ModeStatus is the readiness of the webhook export mode. Reason names the
// first thing that keeps an inactive mode from being ready.
type ModeStatus struct {
	State  ModeState `json:"state"`
	Reason string    `json:"reason,omitempty"`
}

// ModeCheck reports whether the webhook export mode is ready: enabled in the
// webhook ConfigMap and every export Pod Ready with an injected sidecar.
type ModeCheck struct {
	namespace string
	discovery discovery.Discovery
	resources client.Reader
}

// NewModeCheck creates the check for one namespace.
func NewModeCheck(namespace string, discover discovery.Discovery, resources client.Reader) *ModeCheck {
	return &ModeCheck{namespace: namespace, discovery: discover, resources: resources}
}

// Status checks the export mode. The ConfigMap alone is no proof of
// readiness. Excluded dogus are not checked. Failures that leave the readiness unknown are returned as errors.
func (c *ModeCheck) Status(ctx context.Context, excludedDogus []string) (ModeStatus, error) {
	var configMap corev1.ConfigMap
	err := c.resources.Get(ctx, client.ObjectKey{Namespace: c.namespace, Name: exportwebhook.ModeConfigMapName}, &configMap)
	if err != nil && !apierrors.IsNotFound(err) {
		return ModeStatus{}, fmt.Errorf("failed read ConfigMap %q: %w", exportwebhook.ModeConfigMapName, err)
	}

	if err != nil || configMap.Data[exportwebhook.ExportModeDataKey] != "true" {
		return inactive("export mode is not enabled in ConfigMap %q", exportwebhook.ModeConfigMapName), nil
	}

	inventory, err := c.discovery.Inventory(ctx, c.namespace, discovery.WithoutDogus(excludedDogus...))
	if err != nil {
		return inactive("failed discover export Pods: %v", err), nil
	}

	workloads := exportWorkloads(inventory)
	if sErr := scaledToZero(workloads); sErr != nil {
		return inactive("%v", sErr), nil
	}

	var podList corev1.PodList
	if pErr := c.resources.List(ctx, &podList, client.InNamespace(c.namespace)); pErr != nil {
		return ModeStatus{}, fmt.Errorf("failed list export Pods: %w", pErr)
	}

	pods := make(map[string]*corev1.Pod, len(podList.Items))
	for i := range podList.Items {
		pods[podList.Items[i].Name] = &podList.Items[i]
	}

	for _, workload := range workloads {
		// Filter finished pods from the workload
		running := slices.DeleteFunc(workload.podNames, func(name string) bool {
			return podFinished(pods[name])
		})

		if len(running) < int(workload.desiredReplicas) {
			return inactive("%s %q runs %d of %d desired Pods", workload.ref.Kind, workload.ref.Name, len(running), workload.desiredReplicas), nil
		}

		for _, name := range running {
			if _, ok := pods[name]; !ok {
				return inactive("export Pod %q does not exist", name), nil
			}

			if !exportwebhook.HasInjectedSidecar(pods[name]) {
				return inactive("export Pod %q has no exporter sidecar", name), nil
			}

			if !podReady(pods[name]) {
				return inactive("export Pod %q is not Ready", name), nil
			}
		}
	}

	return ModeStatus{State: ModeActive}, nil
}

// exportWorkload is a workload that holds selected claims, with the observed
// Pods of all these claims.
type exportWorkload struct {
	ref             discovery.ResourceRef
	desiredReplicas int32
	// pvcName is the first selected claim, named in error messages.
	pvcName  string
	podNames []string
}

// exportWorkloads groups the claims by workload, sorted by kind and name, each
// with its Pods in name order. Claims of StatefulSet replicas beyond the desired
// replicas have no Pod and add none.
func exportWorkloads(inventory discovery.Inventory) []exportWorkload {
	byRef := make(map[discovery.ResourceRef]*exportWorkload)
	for _, claim := range inventory.Claims {
		for _, use := range claim.Workloads {
			workload := byRef[use.Workload]
			if workload == nil {
				workload = &exportWorkload{ref: use.Workload, desiredReplicas: use.DesiredReplicas, pvcName: claim.PVCName}
				byRef[use.Workload] = workload
			}

			workload.podNames = append(workload.podNames, use.PodNames...)
		}
	}

	workloads := make([]exportWorkload, 0, len(byRef))
	for _, workload := range byRef {
		slices.Sort(workload.podNames)
		workload.podNames = slices.Compact(workload.podNames)
		workloads = append(workloads, *workload)
	}

	slices.SortFunc(workloads, func(a, b exportWorkload) int {
		return cmp.Or(cmp.Compare(a.ref.Kind, b.ref.Kind), cmp.Compare(a.ref.Name, b.ref.Name))
	})

	return workloads
}

// podFinished reports whether an existing Pod reached a terminal phase.
func podFinished(pod *corev1.Pod) bool {
	return pod != nil && (pod.Status.Phase == corev1.PodSucceeded || pod.Status.Phase == corev1.PodFailed)
}

func inactive(format string, args ...any) ModeStatus {
	return ModeStatus{State: ModeInactive, Reason: fmt.Sprintf(format, args...)}
}
