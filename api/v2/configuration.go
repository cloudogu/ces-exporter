package v2

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"

	"github.com/cloudogu/ces-exporter/configuration"
	"github.com/cloudogu/ces-exporter/core"
	"github.com/cloudogu/ces-exporter/discovery"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/validation"
)

var (
	errReadConfiguration   = errors.New("failed to read owner configuration")
	errEncodeConfiguration = errors.New("failed to encode owner configuration")
)

type ownerConfigurationReader interface {
	Read(context.Context, discovery.OwnerType, string) (configuration.OwnerConfiguration, error)
}

// GetOwnerConfiguration exports the configuration of one migration owner.
func (c *Controller) GetOwnerConfiguration(w http.ResponseWriter, r *http.Request) {
	ownerType := discovery.OwnerType(r.PathValue("ownerType"))
	if !ownerType.Valid() {
		core.BadRequest(w, errInvalidOwnerType.Error())
		return
	}
	name := r.PathValue("ownerName")
	if len(validation.NameIsDNSSubdomain(name, false)) != 0 {
		core.BadRequest(w, "ownerName must be a Kubernetes DNS subdomain")
		return
	}

	result, err := c.configuration.Read(r.Context(), ownerType, name)
	switch {
	case errors.Is(err, configuration.ErrOwnerUnavailable):
		core.ErrorResponse(w, http.StatusNotFound, configuration.ErrOwnerUnavailable.Error())
		return
	case errors.Is(err, configuration.ErrConfigurationOwnership):
		core.ErrorResponse(w, http.StatusConflict, configuration.ErrConfigurationOwnership.Error())
		return
	case err != nil:
		// Kubernetes errors may contain Secret data. Log only the reason, never err.Error().
		slog.Error("failed to read owner configuration", "ownerType", ownerType, "ownerName", name, "reason", apierrors.ReasonForError(err))
		core.ErrorResponse(w, http.StatusInternalServerError, errReadConfiguration.Error())
		return
	}

	body, err := json.Marshal(result)
	if err != nil {
		core.InternalServerErrorResponse(w, errEncodeConfiguration)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	if _, err := w.Write(body); err != nil {
		slog.Error("failed to write owner configuration")
	}
}
