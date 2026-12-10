package export

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"

	"github.com/cloudogu/ces-exporter/discovery"
	"github.com/cloudogu/ces-exporter/internal/exportwebhook"
	apicorev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	corev1 "k8s.io/client-go/kubernetes/typed/core/v1"
)

const (
	exportPodUIDLabel = "k8s.cloudogu.com/export-pod-uid"
)

// MultinodeExportModeProviderV2 reports the v2 export mode from the sidecars
// present on migration Pods and holds the client for the shared SSH Service.
type MultinodeExportModeProviderV2 struct {
	namespace string
	discovery discovery.Discovery
	pods      corev1.PodInterface
	services  serviceClient
}

// NewMultinodeExportModeProviderV2 creates a provider with an initialized
// Discovery service and Pod and Service clients scoped to namespace.
func NewMultinodeExportModeProviderV2(namespace string, discover discovery.Discovery, pods corev1.PodInterface, services serviceClient) *MultinodeExportModeProviderV2 {
	return &MultinodeExportModeProviderV2{namespace: namespace, discovery: discover, pods: pods, services: services}
}

func (m *MultinodeExportModeProviderV2) SetExportClaim(ctx context.Context, ownerType discovery.OwnerType, ownerName string, endPointId string) (*exportConnection, error) {
	// validate input
	if (ownerType != discovery.OwnerDogu && ownerType != discovery.OwnerComponent) || endPointId == "" {
		return nil, fmt.Errorf("invalid export endpoint parameters")
	}

	// select port by parameters
	pod, err := m.selectExportPod(ctx, ownerType, ownerName, endPointId)
	if err != nil {
		return nil, fmt.Errorf("failed to select pod: %w", err)
	}

	// check if pod is ready
	if !podReady(pod) {
		return nil, fmt.Errorf("source Pod %q is not ready")
	}
	if !exportwebhook.InjectedSidecarReady(pod) {
		return nil, fmt.Errorf("source Pod %q has no ready injected export sidecar", pod.Name)
	}

	if err = m.markExportPod(ctx, pod); err != nil {
		return nil, err
	}

	if _, err = m.switchExportService(ctx, pod); err != nil {
		return nil, err
	}

	return nil, nil
}

func (m *MultinodeExportModeProviderV2) selectExportPod(ctx context.Context, ownerType discovery.OwnerType, ownerName string, endPointId string) (*apicorev1.Pod, error) {
	// get inventory
	inventory, err := m.discovery.Inventory(ctx, m.namespace)
	if err != nil {
		return nil, fmt.Errorf("read migration inventory failed: %w", err)
	}

	for _, claim := range inventory.Claims {
		// filter for selected claim
		if claim.OwnerType != ownerType || claim.OwnerName != ownerName {
			continue
		}
		for _, workload := range claim.Workloads {
			for _, podName := range workload.PodNames {
				pod, err := m.pods.Get(ctx, podName, metav1.GetOptions{})
				if apierrors.IsNotFound(err) {
					continue // pod is missing since inventory
				}
				if err != nil {
					return nil, fmt.Errorf("failed to get pod %q: %w", podName, err)
				}
				if pod.UID == "" || exportEndpointID(ownerType, ownerName, workload.Workload, pod) != endPointId {
					continue
				}

				selection, err := m.discovery.ResolvePod(ctx, pod)
				if err != nil {
					return nil, fmt.Errorf("failed to verify claims for pod %q: %w", pod.Name, err)
				}
				for _, volume := range selection.Volumes {
					if volume.ClaimKey == claim.ClaimKey {
						return pod, nil
					}
				}
			}
		}
	}
	return nil, fmt.Errorf("export endpoint %q is unknown or stale for %s %q", endPointId, ownerType, ownerName)
}

func exportEndpointID(ownerType discovery.OwnerType, ownerName string, workload discovery.ResourceRef, pod *apicorev1.Pod) string {
	key := fmt.Sprintf("%s/%s/%s/%s/%s", ownerName, ownerName, workload.Kind, workload.Name, pod.UID)
	digest := sha256.Sum256([]byte(key))
	return hex.EncodeToString(digest[:])
}

// the service selector needs to find a pod by label, so we mark it with the uid as label instead
func (m *MultinodeExportModeProviderV2) markExportPod(ctx context.Context, pod *apicorev1.Pod) error {
	uid := string(pod.UID)
	if pod.Labels[exportPodUIDLabel] == uid {
		return nil
	}
	marked := pod.DeepCopy()
	if marked.Labels == nil {
		marked.Labels = make(map[string]string)
	}
	marked.Labels[exportPodUIDLabel] = uid

	if _, err := m.pods.Update(ctx, marked, metav1.UpdateOptions{}); err != nil {
		return fmt.Errorf("failed to mark Pod %q for export: %w", pod.Name, err)
	}
	return nil
}

func (m *MultinodeExportModeProviderV2) switchExportService(ctx context.Context, pod *apicorev1.Pod) (*apicorev1.Service, error) {
	service, err := m.services.Get(ctx, cesDoguExporter, metav1.GetOptions{})
	if err != nil {
		return nil, fmt.Errorf("failed to get SSH export service: %w", err)
	}

	// this will delete an optional dogu label as well, to prevent
	// v1 and v2 api mashups
	updated := service.DeepCopy()
	updated.Spec.Selector = map[string]string{
		exportPodUIDLabel: string(pod.UID),
	}

	service, err = m.services.Update(ctx, updated, metav1.UpdateOptions{})
	if err != nil {
		return nil, fmt.Errorf("failed to switch SSH export service to Pod %q: %w", pod.Name, err)
	}
	return service, nil
}

// GetExportModeV2 reports active if every Pod named in the inventory has the
// export sidecar container
func (m *MultinodeExportModeProviderV2) GetExportModeV2(ctx context.Context) (*exportModeStatus, error) {
	inventory, err := m.discovery.Inventory(ctx, m.namespace)
	if err != nil {
		return &exportModeStatus{IsActive: false}, fmt.Errorf("discover export Pods: %w", err)
	}

	// collect all pods mentioned in the inventory
	unverified := make(map[string]struct{})
	for _, claim := range inventory.Claims {
		for _, workload := range claim.Workloads {
			for _, name := range workload.PodNames {
				unverified[name] = struct{}{}
			}
		}
	}
	// an empty pod list - no pvcs to migrate
	if len(unverified) == 0 {
		return &exportModeStatus{IsActive: true}, nil
	}

	// get all pods
	pods, err := m.pods.List(ctx, metav1.ListOptions{})
	if err != nil {
		return &exportModeStatus{IsActive: false}, fmt.Errorf("list Pods for export mode: %w", err)
	}
	// check if pod is part of the inventory and if the pod has a sidecar
	for i := range pods.Items {
		pod := &pods.Items[i]
		if _, selected := unverified[pod.Name]; selected {
			if exportwebhook.HasSidecar(pod) {
				delete(unverified, pod.Name)
			} else {
				// break if at least one pod has no sidecar
				return &exportModeStatus{IsActive: false}, nil
			}
		}
	}
	return &exportModeStatus{IsActive: len(unverified) == 0}, nil
}
