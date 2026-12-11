// Package exportwebhook adds the exporter sidecar to newly admitted Pods.
package exportwebhook

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/cloudogu/ces-exporter/discovery"
	"github.com/cloudogu/ces-exporter/internal/exportendpoint"
	"github.com/cloudogu/k8s-registry-lib/repository"
	admissionv1 "k8s.io/api/admission/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/utils/ptr"
)

const (
	// Path is the HTTPS endpoint registered with the Kubernetes API server.
	Path = "/mutate-pods"
	// ModeConfigMapName names the ConfigMap whose exportMode field gates mutation.
	ModeConfigMapName = "ces-exporter-webhook-config"
	// ExportModeDataKey identifies the ConfigMap entry that enables mutation when set to "true".
	ExportModeDataKey = "exportMode"
)

// Config identifies the namespace, sidecar image, and ConfigMap key mounted
// as the importer's SSH authorized_keys file.
type Config struct {
	Namespace          string
	SidecarImage       string
	PublicKeyConfigMap string
	PublicKeyDataKey   string
}

// handler resolves migration mounts and responds to Pod admission requests.
type handler struct {
	config     Config
	configMaps repository.ConfigMapClient
	discovery  discovery.Discovery
}

// NewHandler creates an admission handler using a ConfigMap client scoped to
// config.Namespace and the shared Discovery. Both clients must be initialized.
func NewHandler(config Config, configMaps repository.ConfigMapClient, discover discovery.Discovery) http.Handler {
	return &handler{config: config, configMaps: configMaps, discovery: discover}
}

// ServeHTTP handles a v1 AdmissionReview POST. Malformed reviews receive HTTP
// errors. Mutation failures allow the Pod without a patch and return a warning.
func (h *handler) ServeHTTP(w http.ResponseWriter, req *http.Request) {
	if req.Method != http.MethodPost {
		http.Error(w, "POST required", http.StatusMethodNotAllowed)
		return
	}
	var review admissionv1.AdmissionReview
	if err := json.NewDecoder(http.MaxBytesReader(w, req.Body, 4<<20)).Decode(&review); err != nil || review.Request == nil {
		http.Error(w, "invalid AdmissionReview", http.StatusBadRequest)
		return
	}

	// Leave time to send a fail-open response before the admission timeout.
	ctx, cancel := context.WithTimeout(req.Context(), 8*time.Second)
	defer cancel()
	request := review.Request
	response := &admissionv1.AdmissionResponse{UID: request.UID, Allowed: true}
	patch, err := h.mutate(ctx, request)
	if err != nil {
		slog.ErrorContext(ctx, "export sidecar injection failed", "namespace", request.Namespace, "pod", request.Name, "err", err)
		response.Warnings = []string{"export sidecar injection failed; inspect ces-exporter logs"}
	} else if len(patch) != 0 {
		response.PatchType = ptr.To(admissionv1.PatchTypeJSONPatch)
		response.Patch = patch
	}
	w.Header().Set("Content-Type", "application/json")
	result := admissionv1.AdmissionReview{
		TypeMeta: metav1.TypeMeta{APIVersion: admissionv1.SchemeGroupVersion.String(), Kind: "AdmissionReview"},
		Response: response,
	}
	if err := json.NewEncoder(w).Encode(result); err != nil {
		slog.ErrorContext(ctx, "write admission response", "err", err)
	}
}

// mutate builds a patch for eligible Pod CREATE requests while exportMode is
// set to "true". It returns nil for requests without an eligible mutation.
func (h *handler) mutate(ctx context.Context, req *admissionv1.AdmissionRequest) ([]byte, error) {
	if req.Operation != admissionv1.Create || req.Resource != (metav1.GroupVersionResource{Version: "v1", Resource: "pods"}) ||
		req.SubResource != "" || req.Namespace != h.config.Namespace {
		return nil, nil
	}
	mode, err := h.configMaps.Get(ctx, ModeConfigMapName, metav1.GetOptions{})
	if apierrors.IsNotFound(err) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read ConfigMap %q: %w", ModeConfigMapName, err)
	}
	if mode.Data[ExportModeDataKey] != "true" {
		return nil, nil
	}

	var pod corev1.Pod
	if err := json.Unmarshal(req.Object.Raw, &pod); err != nil {
		return nil, fmt.Errorf("decode Pod: %w", err)
	}
	if pod.Namespace == "" {
		pod.Namespace = req.Namespace
	}
	if pod.Namespace != req.Namespace {
		return nil, fmt.Errorf("pod namespace %q differs from request namespace %q", pod.Namespace, req.Namespace)
	}
	selection, err := h.discovery.ResolvePod(ctx, &pod)
	if err != nil {
		return nil, fmt.Errorf("resolve export volumes: %w", err)
	}
	if len(selection.Volumes) == 0 {
		return nil, nil
	}
	if selection.Workload == nil {
		return nil, fmt.Errorf("resolve export endpoint for Pod %q: missing workload", pod.Name)
	}
	endpointID := exportendpoint.ID(*selection.Workload, selection.Ordinal)
	patch, err := injectionPatch(&pod, selection.Volumes, h.config, endpointID)
	if err != nil || len(patch) == 0 {
		return patch, err
	}

	// A missing key would prevent Kubernetes from starting the patched Pod.
	key, err := h.configMaps.Get(ctx, h.config.PublicKeyConfigMap, metav1.GetOptions{})
	if err != nil {
		return nil, fmt.Errorf("read importer public key ConfigMap %q: %w", h.config.PublicKeyConfigMap, err)
	}
	if strings.TrimSpace(key.Data[h.config.PublicKeyDataKey]) == "" {
		return nil, fmt.Errorf("importer public key is empty")
	}
	return patch, nil
}
