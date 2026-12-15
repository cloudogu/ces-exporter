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

// endpointSelector points the exporter Service at the source Pod of an export
// endpoint and returns the exporter port once its sidecar answers.
type endpointSelector interface {
	Select(ctx context.Context, endpointID string) (int, error)
}

// Controller serves the inventory of the migration sources in one namespace
// and switches the exporter Service between their export endpoints.
type Controller struct {
	namespace        string
	discovery        discovery.Discovery
	crs              client.Reader
	exportModeReader exportModeReader
	endpointSelector endpointSelector
}

// NewController creates the v2 API for the given namespace.
func NewController(namespace string, discover discovery.Discovery, crs client.Reader, mode exportModeReader, selector endpointSelector) *Controller {
	return &Controller{namespace: namespace, discovery: discover, crs: crs, exportModeReader: mode, endpointSelector: selector}
}

// Register adds the v2 routes to mux, each wrapped by auth.
func (c *Controller) Register(mux *http.ServeMux, auth func(http.HandlerFunc) http.HandlerFunc) {
	mux.HandleFunc("GET /v2/resources", auth(c.GetResources))
	mux.HandleFunc("GET /v2/export/mode", auth(c.GetExportMode))
	mux.HandleFunc("GET /v2/export/{ownerType}/{ownerName}", auth(c.GetOwnerExports))
	mux.HandleFunc("POST /v2/export/{ownerType}/{ownerName}/{endpointId}", auth(c.SelectExportEndpoint))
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
		errorResponse(w, err)
		return
	}

	versions, err := c.versions(r.Context())
	if err != nil {
		errorResponse(w, err)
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

// Request errors wrap one of these values. Each message names the affected
// owner, PVC or endpoint and stays readable as a whole.
var (
	errInvalidOwnerType    = fmt.Errorf("ownerType must be %q or %q", discovery.OwnerDogu, discovery.OwnerComponent)
	errNotMigrationSource  = errors.New("is not a migration source")
	errNoExportingWorkload = errors.New("no workload exports")
	errUnknownEndpoint     = errors.New("is no export endpoint")
)

// errorResponse answers a failed request with the status of its cause:
// invalid requests with 400, unknown owners and endpoints with 404, claims
// that cannot be assigned unambiguously with 409, an endpoint that does not
// answer with 503 and other failures with 500.
func errorResponse(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, errInvalidOwnerType):
		core.BadRequest(w, err.Error())
	case errors.Is(err, errNotMigrationSource), errors.Is(err, errUnknownEndpoint):
		core.ErrorResponse(w, http.StatusNotFound, err.Error())
	case errors.Is(err, errNoExportingWorkload),
		errors.Is(err, discovery.ErrMissingClaim),
		errors.Is(err, discovery.ErrConflictingOwnership),
		errors.Is(err, discovery.ErrUnsupportedBlockPVC):
		core.ErrorResponse(w, http.StatusConflict, err.Error())
	case errors.Is(err, export.ErrEndpointNotReady):
		core.ErrorResponse(w, http.StatusServiceUnavailable, err.Error())
	default:
		core.InternalServerErrorResponse(w, err)
	}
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
	exports, err := c.ownerExports(r.Context(), discovery.OwnerType(r.PathValue("ownerType")), r.PathValue("ownerName"))
	if err != nil {
		errorResponse(w, err)
		return
	}

	core.JSON(w, http.StatusOK, exports)
}

// ownerExports lists the claim exports of one owner. Only this owner is
// discovered, so problems of other owners do not fail the request.
func (c *Controller) ownerExports(ctx context.Context, ownerType discovery.OwnerType, ownerName string) ([]claimExport, error) {
	if !ownerType.Valid() {
		return nil, fmt.Errorf("%w, got %q", errInvalidOwnerType, ownerType)
	}

	inventory, err := c.discovery.InventoryForOwner(ctx, c.namespace, ownerType, ownerName)
	if err != nil {
		return nil, err
	}

	if len(inventory.Owners) == 0 {
		return nil, fmt.Errorf("%s %q %w", ownerType, ownerName, errNotMigrationSource)
	}

	exports := make([]claimExport, 0, len(inventory.Claims))
	for _, claim := range inventory.Claims {
		if len(claim.Workloads) == 0 {
			return nil, fmt.Errorf("%w PVC %q of %s %q", errNoExportingWorkload, claim.PVCName, claim.OwnerType, claim.OwnerName)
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

	return exports, nil
}

// endpointSelection is the response of POST /v2/export/{ownerType}/{ownerName}/{endpointId}:
// where to connect and which PVCs the selected endpoint exports.
type endpointSelection struct {
	OwnerType    discovery.OwnerType `json:"ownerType"`
	OwnerName    string              `json:"ownerName"`
	EndpointID   string              `json:"endpointId"`
	ExporterPort int                 `json:"exporterPort"`
	PVCs         []endpointPVC       `json:"pvcs"`
}

// endpointPVC is a PVC that the selected endpoint exports.
type endpointPVC struct {
	PVCName    string `json:"pvcName"`
	SourcePath string `json:"sourcePath"`
}

// SelectExportEndpoint switches the exporter Service to the source Pod of one
// endpoint of the owner. It answers with the connection only after the SSH
// banner proves that the sidecar of this endpoint answers.
func (c *Controller) SelectExportEndpoint(w http.ResponseWriter, r *http.Request) {
	ownerType := discovery.OwnerType(r.PathValue("ownerType"))
	ownerName := r.PathValue("ownerName")
	endpointID := r.PathValue("endpointId")
	pvcs, err := c.endpointOf(r.Context(), ownerType, ownerName, endpointID)
	if err != nil {
		errorResponse(w, err)
		return
	}

	port, err := c.endpointSelector.Select(r.Context(), endpointID)
	if err != nil {
		errorResponse(w, err)
		return
	}

	core.JSON(w, http.StatusOK, endpointSelection{
		OwnerType:    ownerType,
		OwnerName:    ownerName,
		EndpointID:   endpointID,
		ExporterPort: port,
		PVCs:         pvcs,
	})
}

// endpointOf lists the PVCs of one owner that the endpoint exports. An
// endpoint that exports none of them, even one of another owner, is unknown.
func (c *Controller) endpointOf(ctx context.Context, ownerType discovery.OwnerType, ownerName, endpointID string) ([]endpointPVC, error) {
	exports, err := c.ownerExports(ctx, ownerType, ownerName)
	if err != nil {
		return nil, err
	}

	var pvcs []endpointPVC
	for _, claim := range exports {
		if claim.EndpointID == endpointID {
			pvcs = append(pvcs, endpointPVC{PVCName: claim.PVCName, SourcePath: claim.SourcePath})
		}
	}

	if len(pvcs) == 0 {
		return nil, fmt.Errorf("%q %w of %s %q", endpointID, errUnknownEndpoint, ownerType, ownerName)
	}

	return pvcs, nil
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
