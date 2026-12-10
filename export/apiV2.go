package export

import (
	"context"
	"net/http"

	"github.com/cloudogu/ces-exporter/core"
	"github.com/cloudogu/ces-exporter/discovery"
)

type ProviderV2 interface {
	SetExportClaim(ctx context.Context, ownerType discovery.OwnerType, ownerName string, endPointId string) (*exportConnection, error)
	GetExportModeV2(ctx context.Context) (*exportModeStatus, error)
}

// ControllerV2 serves Multinode export requests using its export mode provider.
type ControllerV2 struct {
	provider ProviderV2
}

// NewControllerV2 returns a controller with the supplied initialized v2 provider.
func NewControllerV2(provider ProviderV2) *ControllerV2 {
	return &ControllerV2{provider: provider}
}

func (m *ControllerV2) GetExportMode(w http.ResponseWriter, r *http.Request) {
	// delegate call to multinode or classic provider
	mode, err := m.provider.GetExportModeV2(r.Context())
	// internal error if provider fails
	if err != nil {
		core.InternalServerErrorResponse(w, err)
		return
	}

	core.JSON(w, http.StatusOK, mode)
}
