// Package v2 serves the second generation of the exporter API. It covers
// V2 dogus, V3 dogus and platform components that are migrated together
// (ADR 0067). The first generation without prefix stays unchanged.
package v2

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"

	"github.com/cloudogu/ces-exporter/core"
	"github.com/cloudogu/ces-exporter/discovery"
	"github.com/cloudogu/ces-exporter/export"
	"github.com/cloudogu/ces-exporter/internal/exportendpoint"
	componentv1 "github.com/cloudogu/k8s-component-lib/api/v1"
	doguv3 "github.com/cloudogu/k8s-dogu-lib/v3/api/v3beta1"
	"k8s.io/utils/ptr"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

// kindStatefulSet is the workload kind whose replicas own separate claims.
const kindStatefulSet = "StatefulSet"

// exportModeReader reports whether the webhook export mode is ready.
type exportModeReader interface {
	Status(ctx context.Context) (export.ModeStatus, error)
}

// Controller serves the inventory of the migration sources in one namespace.
type Controller struct {
	namespace        string
	discovery        discovery.Discovery
	crs              client.Reader
	exportModeReader exportModeReader
}

// NewController creates the v2 API for the given namespace.
func NewController(namespace string, discover discovery.Discovery, crs client.Reader, mode exportModeReader) *Controller {
	return &Controller{namespace: namespace, discovery: discover, crs: crs, exportModeReader: mode}
}

// Register adds the v2 routes to mux, each wrapped by auth.
func (c *Controller) Register(mux *http.ServeMux, auth func(http.HandlerFunc) http.HandlerFunc) {
	mux.HandleFunc("GET /v2/resources", auth(c.GetResources))
	mux.HandleFunc("GET /v2/export/mode", auth(c.GetExportMode))
	mux.HandleFunc("GET /v2/export/{ownerType}/{ownerName}", auth(c.GetOwnerExports))
}

// GetExportMode reports whether the export mode is ready and, if not, why.
func (c *Controller) GetExportMode(w http.ResponseWriter, r *http.Request) {
	status, err := c.exportModeReader.Status(r.Context())
	if err != nil {
		core.InternalServerErrorResponse(w, err)
		return
	}

	core.JSON(w, http.StatusOK, status)
}

// resource is an entry of GET /v2/resources.
type resource struct {
	OwnerType discovery.OwnerType `json:"ownerType"`
	OwnerName string              `json:"ownerName"`
	Category  discovery.Category  `json:"category"`
	Version   string              `json:"version"`
}

// GetResources lists all migration owners with the version from their CR.
func (c *Controller) GetResources(w http.ResponseWriter, r *http.Request) {
	inventory, err := c.discovery.Inventory(r.Context(), c.namespace)
	if err != nil {
		inventoryErrorResponse(w, err)
		return
	}

	versions, err := c.versions(r.Context())
	if err != nil {
		core.InternalServerErrorResponse(w, err)
		return
	}

	resources := make([]resource, 0, len(inventory.Owners))
	for _, owner := range inventory.Owners {
		resources = append(resources, resource{
			OwnerType: owner.Type,
			OwnerName: owner.Name,
			Category:  owner.Category,
			Version:   versions[ownerKey{owner.Type, owner.Name}],
		})
	}

	core.JSON(w, http.StatusOK, resources)
}

// inventoryErrorResponse reports claims that discovery cannot assign
// unambiguously as a conflict in the cluster state and other failures as
// internal errors.
func inventoryErrorResponse(w http.ResponseWriter, err error) {
	if errors.Is(err, discovery.ErrMissingClaim) ||
		errors.Is(err, discovery.ErrConflictingOwnership) ||
		errors.Is(err, discovery.ErrUnsupportedBlockPVC) {
		core.ErrorResponse(w, http.StatusConflict, err.Error())
		return
	}

	core.InternalServerErrorResponse(w, err)
}

// ownerKey identifies an owner's CR independent of its category.
type ownerKey struct {
	ownerType discovery.OwnerType
	name      string
}

// versions reads spec.version of all Dogu and Component CRs in the namespace.
// Like Discovery, it reads Dogus only through V3beta1, which serves V2 and V3 dogus.
func (c *Controller) versions(ctx context.Context) (map[ownerKey]string, error) {
	versions := map[ownerKey]string{}
	var dogus doguv3.DoguList
	if err := c.crs.List(ctx, &dogus, client.InNamespace(c.namespace)); err != nil {
		return nil, fmt.Errorf("list Dogus using v3beta1 in namespace %q: %w", c.namespace, err)
	}

	for _, dogu := range dogus.Items {
		versions[ownerKey{discovery.OwnerDogu, dogu.Name}] = dogu.Spec.Version
	}

	var components componentv1.ComponentList
	if err := c.crs.List(ctx, &components, client.InNamespace(c.namespace)); err != nil {
		return nil, fmt.Errorf("list Components in namespace %q: %w", c.namespace, err)
	}

	for _, component := range components.Items {
		versions[ownerKey{discovery.OwnerComponent, component.Name}] = component.Spec.Version
	}

	return versions, nil
}

// claimExport is an entry of GET /v2/export/{ownerType}/{ownerName}: one
// migration claim and the endpoint that exports it.
type claimExport struct {
	OwnerType  discovery.OwnerType   `json:"ownerType"`
	OwnerName  string                `json:"ownerName"`
	PVCName    string                `json:"pvcName"`
	Workload   discovery.ResourceRef `json:"workload"`
	Ordinal    *int32                `json:"ordinal,omitempty"`
	EndpointID string                `json:"endpointId"`
	SourcePath string                `json:"sourcePath"`
}

// GetOwnerExports lists the migration claims of one owner, each with the
// endpoint of the source Pod that exports it.
func (c *Controller) GetOwnerExports(w http.ResponseWriter, r *http.Request) {
	ownerType := discovery.OwnerType(r.PathValue("ownerType"))
	ownerName := r.PathValue("ownerName")
	if !ownerType.Valid() {
		core.BadRequest(w, fmt.Sprintf("ownerType must be %q or %q, got %q", discovery.OwnerDogu, discovery.OwnerComponent, ownerType))

		return
	}

	// Scoped to the owner, so problems of other owners do not fail this request.
	inventory, err := c.discovery.InventoryForOwner(r.Context(), c.namespace, ownerType, ownerName)
	if err != nil {
		inventoryErrorResponse(w, err)
		return
	}

	if len(inventory.Owners) == 0 {
		core.ErrorResponse(w, http.StatusNotFound, fmt.Sprintf("%s %q is not a migration source", ownerType, ownerName))
		return
	}

	exports := make([]claimExport, 0, len(inventory.Claims))
	for _, claim := range inventory.Claims {
		if len(claim.Workloads) == 0 {
			core.ErrorResponse(w, http.StatusConflict, fmt.Sprintf("no workload exports PVC %q of %s %q", claim.PVCName, claim.OwnerType, claim.OwnerName))
			return
		}
		source := exportingWorkload(claim.Workloads)
		ordinal := sourceOrdinal(source)
		exports = append(exports, claimExport{
			OwnerType:  claim.OwnerType,
			OwnerName:  claim.OwnerName,
			PVCName:    claim.PVCName,
			Workload:   source.Workload,
			Ordinal:    ordinal,
			EndpointID: exportendpoint.ID(source.Workload, ordinal),
			SourcePath: exportendpoint.SourcePath(claim.PVCName),
		})
	}

	core.JSON(w, http.StatusOK, exports)
}

// exportingWorkload chooses the workload that exports a claim used by several
// workloads. The first by kind and name keeps the choice stable across requests.
func exportingWorkload(workloads []discovery.ClaimWorkload) discovery.ClaimWorkload {
	return slices.MinFunc(workloads, func(a, b discovery.ClaimWorkload) int {
		return cmp.Or(
			cmp.Compare(a.Workload.Kind, b.Workload.Kind),
			cmp.Compare(a.Workload.Name, b.Workload.Name),
		)
	})
}

// sourceOrdinal names the StatefulSet replica that exports a claim. A claim
// mounted explicitly instead of from a claim template is exported by replica 0;
// StatefulSets whose ordinals start elsewhere are not supported for such
// claims. Deployment replicas share one endpoint and have no ordinal.
func sourceOrdinal(source discovery.ClaimWorkload) *int32 {
	if source.Workload.Kind != kindStatefulSet {
		return nil
	}

	if source.Ordinal != nil {
		return source.Ordinal
	}

	return ptr.To[int32](0)
}
