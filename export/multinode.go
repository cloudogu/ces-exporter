package export

import (
	"context"
	"fmt"
	"slices"

	"github.com/cloudogu/ces-exporter/discovery"
	"github.com/cloudogu/ces-exporter/internal/exportendpoint"
	corev1 "k8s.io/api/core/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

const (
	cesDoguExporter = "ces-exporter-dogu-exporter"
	cesLoadBalancer = "ces-loadbalancer"
)

// modeStatusReader reports whether every export Pod runs with an exporter
// sidecar, apart from the Pods of excluded dogus.
type modeStatusReader interface {
	Status(ctx context.Context, excludedDogus []string) (ModeStatus, error)
}

// endpointSelector points the exporter Service at the source Pod of an export
// endpoint and returns the exporter port once its sidecar answers.
type endpointSelector interface {
	Select(ctx context.Context, endpointID string) (int, error)
}

// MultinodeExportModeProvider serves the first API generation on Multinode
// sources through the export provisioning of the admission webhook: V2 dogus
// are exported by their single export endpoint.
type MultinodeExportModeProvider struct {
	namespace string
	discovery discovery.Discovery
	services  client.Reader
	mode      modeStatusReader
	endpoints endpointSelector
}

// NewMultinodeExportModeProvider creates the provider for one namespace.
func NewMultinodeExportModeProvider(namespace string, discover discovery.Discovery, services client.Reader, mode modeStatusReader, endpoints endpointSelector) *MultinodeExportModeProvider {
	return &MultinodeExportModeProvider{namespace: namespace, discovery: discover, services: services, mode: mode, endpoints: endpoints}
}

// GetExportDogu returns the V2 dogu whose export endpoint the exporter Service
// selects. A Service that selects no endpoint of a V2 dogu is an error.
func (m MultinodeExportModeProvider) GetExportDogu(ctx context.Context) (*doguExport, error) {
	var service corev1.Service
	if err := m.services.Get(ctx, client.ObjectKey{Namespace: m.namespace, Name: cesDoguExporter}, &service); err != nil {
		return nil, fmt.Errorf("get Service %q: %w", cesDoguExporter, err)
	}

	if len(service.Spec.Ports) == 0 {
		return nil, fmt.Errorf("service %q has no port", cesDoguExporter)
	}

	selected := service.Spec.Selector[exportendpoint.LabelKey]
	inventory, err := m.discovery.Inventory(ctx, m.namespace, discovery.WithCategories(discovery.DoguV2))
	if err != nil {
		return nil, err
	}

	for _, claim := range inventory.Claims {
		if source, ok := exportendpoint.SourceOf(claim); ok && source.ID == selected {
			return &doguExport{Dogu: claim.OwnerName, VolumePath: exportendpoint.SourcePath(claim.PVCName), ExporterPort: int(service.Spec.Ports[0].Port)}, nil
		}
	}

	return nil, fmt.Errorf("service %q selects no V2 dogu, but endpoint %q", cesDoguExporter, selected)
}

// SetExportDogu switches the exporter Service to the export endpoint of the V2
// dogu doguName. The dogu must have exactly one endpoint; V3 dogus are
// exported through the v2 API.
func (m MultinodeExportModeProvider) SetExportDogu(ctx context.Context, doguName string) (*doguExport, error) {
	endpointID, volumePath, err := m.endpointOfV2Dogu(ctx, doguName)
	if err != nil {
		return nil, err
	}

	port, err := m.endpoints.Select(ctx, endpointID)
	if err != nil {
		return nil, err
	}

	return &doguExport{Dogu: doguName, VolumePath: volumePath, ExporterPort: port}, nil
}

// endpointOfV2Dogu resolves the single export endpoint of a V2 dogu and the
// directory in its sidecar that holds the data PVC.
func (m MultinodeExportModeProvider) endpointOfV2Dogu(ctx context.Context, doguName string) (endpointID string, volumePath string, err error) {
	inventory, err := m.discovery.InventoryForOwner(ctx, m.namespace, discovery.OwnerDogu, doguName)
	if err != nil {
		return "", "", err
	}

	if len(inventory.Owners) == 0 {
		return "", "", fmt.Errorf("dogu %q is not a migration source", doguName)
	}

	if inventory.Owners[0].Category != discovery.DoguV2 {
		return "", "", fmt.Errorf("dogu %q is a V3 dogu, export it through the v2 API", doguName)
	}

	var endpointIDs []string
	for _, claim := range inventory.Claims {
		source, ok := exportendpoint.SourceOf(claim)
		if !ok {
			return "", "", fmt.Errorf("no workload exports PVC %q of dogu %q", claim.PVCName, doguName)
		}

		if !slices.Contains(endpointIDs, source.ID) {
			endpointIDs = append(endpointIDs, source.ID)
		}
	}

	if len(endpointIDs) != 1 {
		return "", "", fmt.Errorf("dogu %q has %d export endpoints, expected exactly one", doguName, len(endpointIDs))
	}

	// A V2 dogu has one data PVC, so its first claim is the only one.
	return endpointIDs[0], exportendpoint.SourcePath(inventory.Claims[0].PVCName), nil
}

// GetExportMode reports the export mode as active exactly when every export
// Pod runs with an exporter sidecar. It ignores the excluded dogus.
func (m MultinodeExportModeProvider) GetExportMode(ctx context.Context, excludedDogus []string) (*exportModeStatus, error) {
	status, err := m.mode.Status(ctx, excludedDogus)
	if err != nil {
		return nil, err
	}

	if status.State == ModeActive {
		return &exportModeStatus{IsActive: true}, nil
	}
	return &exportModeStatus{Reason: status.Reason}, nil
}
