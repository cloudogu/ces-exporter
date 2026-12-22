// Package v2 serves the second generation of the exporter API. It covers
// V2 dogus, V3 dogus and platform components that are migrated together
// (ADR 0067). The first generation without prefix stays unchanged.
package v2

import (
	"context"
	"errors"
	"fmt"
	"net/http"

	"github.com/cloudogu/ces-exporter/core"
	"github.com/cloudogu/ces-exporter/discovery"
	"github.com/cloudogu/ces-exporter/export"
	"github.com/cloudogu/ces-exporter/internal/exportendpoint"
)

// exportModeReader reports whether the webhook export mode is ready.
type exportModeReader interface {
	Status(ctx context.Context, excludedDogus []string) (export.ModeStatus, error)
}

type resourceDiscovery interface {
	discovery.Discovery
	Resources(context.Context, string, discovery.V2VersionRegistry) ([]discovery.Resource, error)
}

// endpointSelector points the exporter Service at the source Pod of an export
// endpoint and returns the exporter port once its sidecar answers.
type endpointSelector interface {
	Select(ctx context.Context, endpointID string) (int, error)
}

// Controller serves inventory and configuration for migration sources in one namespace
// and switches the exporter Service between their export endpoints.
type Controller struct {
	namespace        string
	discovery        resourceDiscovery
	versions         discovery.V2VersionRegistry
	exportModeReader exportModeReader
	endpointSelector endpointSelector
	configuration    ownerConfigurationReader
}

// NewController creates the v2 API for the given namespace.
func NewController(
	namespace string,
	discover resourceDiscovery,
	versions discovery.V2VersionRegistry,
	mode exportModeReader,
	selector endpointSelector,
	configuration ownerConfigurationReader,
) *Controller {
	return &Controller{
		namespace:        namespace,
		discovery:        discover,
		versions:         versions,
		exportModeReader: mode,
		endpointSelector: selector,
		configuration:    configuration,
	}
}

// Register adds the v2 routes to mux, each wrapped by auth.
func (c *Controller) Register(mux *http.ServeMux, auth func(http.HandlerFunc) http.HandlerFunc) {
	mux.HandleFunc("GET /v2/resources", auth(c.GetResources))
	mux.HandleFunc("GET /v2/configuration/{ownerType}/{ownerName}", auth(c.GetOwnerConfiguration))
	mux.HandleFunc("GET /v2/export/mode", auth(c.GetExportMode))
	mux.HandleFunc("GET /v2/export/{ownerType}/{ownerName}", auth(c.GetOwnerExports))
	mux.HandleFunc("POST /v2/export/{ownerType}/{ownerName}/{endpointId}", auth(c.SelectExportEndpoint))
}

// GetExportMode reports whether the export mode is ready and, if not, why.
func (c *Controller) GetExportMode(w http.ResponseWriter, r *http.Request) {
	status, err := c.exportModeReader.Status(r.Context(), r.URL.Query()["excludeDogu"])
	if err != nil {
		core.InternalServerErrorResponse(w, err)
		return
	}

	core.JSON(w, http.StatusOK, status)
}

// GetResources lists the resources used to check system equality before migration.
func (c *Controller) GetResources(w http.ResponseWriter, r *http.Request) {
	resources, err := c.discovery.Resources(r.Context(), c.namespace, c.versions)
	if err != nil {
		errorResponse(w, err)
		return
	}

	inventory, err := c.discovery.Inventory(r.Context(), c.namespace, discovery.WithoutDogus(r.URL.Query()["excludeDogu"]...))
	if err != nil {
		errorResponse(w, err)
		return
	}

	for i, owner := range resources {
		claims := inventory.ClaimsOf(owner.Owner)
		resources[i].PVCs = make([]discovery.ResourcePVC, len(claims))

		for j, claim := range claims {
			resources[i].PVCs[j] = discovery.ResourcePVC{
				PVCName:       claim.PVCName,
				CapacityBytes: claim.CapacityBytes,
			}
		}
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
		source, ok := exportendpoint.SourceOf(claim)
		if !ok {
			return nil, fmt.Errorf("%w PVC %q of %s %q", errNoExportingWorkload, claim.PVCName, claim.OwnerType, claim.OwnerName)
		}

		exports = append(exports, claimExport{
			OwnerType:  claim.OwnerType,
			OwnerName:  claim.OwnerName,
			PVCName:    claim.PVCName,
			Workload:   source.Workload,
			Ordinal:    source.Ordinal,
			EndpointID: source.ID,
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
