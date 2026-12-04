package discovery

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"strconv"
	"strings"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/apimachinery/pkg/util/yaml"
)

const (
	// helmReleaseName records the release that manages a live resource.
	helmReleaseName = "meta.helm.sh/release-name"
	// helmReleaseNamespace records the namespace of the managing release.
	helmReleaseNamespace = "meta.helm.sh/release-namespace"
	// helmSecretType identifies Helm's release storage Secrets.
	helmSecretType = "helm.sh/release.v1"
)

// releaseManifest indexes the workload and PVC declarations in a deployed
// Helm revision. A value of true means the PVC declares backup-scope.
type releaseManifest map[ResourceRef]bool

// contains reports whether the release declares the resource.
func (m releaseManifest) contains(ref ResourceRef) bool {
	_, found := m[ref]
	return found
}

// releaseClaim reports whether the release declares backup-scope on the PVC
// and whether that release declares both the workload and the PVC. It reads
// the release with ctx and returns lookup errors.
func (q *query) releaseClaim(ctx context.Context, work workload, name string) (marked, declared bool, err error) {
	release := work.meta.Annotations[helmReleaseName]
	if release == "" || work.meta.Annotations[helmReleaseNamespace] != q.namespace {
		return false, false, nil
	}
	manifest, err := q.release(ctx, release)
	if err != nil {
		return false, false, fmt.Errorf("verify Helm ownership of %s %q and PVC %q: %w", work.ref.Kind, work.ref.Name, name, err)
	}
	marked, found := manifest[ResourceRef{Kind: "PersistentVolumeClaim", Name: name}]
	return marked, found && manifest.contains(work.ref), nil
}

// release finds and caches the highest deployed Helm revision stored as a
// Secret in the queried namespace. It uses ctx for the Secret lookup and
// returns an error if the revision is missing or unreadable.
func (q *query) release(ctx context.Context, name string) (releaseManifest, error) {
	if manifest, ok := q.releases[name]; ok {
		return manifest, nil
	}
	selector := labels.Set{"owner": "helm", "name": name, "status": "deployed"}.AsSelector().String()
	secrets, err := q.reader.kube.CoreV1().Secrets(q.namespace).List(ctx, metav1.ListOptions{LabelSelector: selector})
	if err != nil {
		return nil, fmt.Errorf("list deployed revisions for Helm release %s/%s: %w", q.namespace, name, err)
	}
	var latest *corev1.Secret
	var latestRevision int
	// Filter to deployed revisions before comparing their numbers so that a
	// failed or pending upgrade cannot contribute resources to the inventory.
	for i := range secrets.Items {
		secret := &secrets.Items[i]
		if secret.Type != helmSecretType {
			continue
		}
		revision, err := strconv.Atoi(secret.Labels["version"])
		if err != nil || revision < 1 {
			return nil, fmt.Errorf("invalid revision label on Helm release Secret %s/%s", q.namespace, secret.Name)
		}
		if revision > latestRevision {
			latest = secret
			latestRevision = revision
		}
	}
	if latest == nil {
		return nil, fmt.Errorf("no deployed Helm release %s/%s found in Secrets", q.namespace, name)
	}
	manifest, err := decodeRelease(latest.Data["release"], name, q.namespace)
	if err != nil {
		return nil, fmt.Errorf("read Helm release %s/%s from Secret %q: %w", q.namespace, name, latest.Name, err)
	}
	q.releases[name] = manifest
	return manifest, nil
}

// decodeRelease reads the base64-encoded gzip payload from a Helm Secret,
// verifies the release identity and deployed status, and indexes supported
// resources. It returns no manifest on decoding, validation, or close errors.
func decodeRelease(encoded []byte, name, namespace string) (releaseManifest, error) {
	// Helm base64-encodes the gzip payload inside Secret data. The Kubernetes
	// client has already decoded the outer encoding from the API.
	data := base64.NewDecoder(base64.StdEncoding, bytes.NewReader(encoded))
	compressed, err := gzip.NewReader(data)
	if err != nil {
		return nil, fmt.Errorf("open compressed release: %w", err)
	}
	var release struct {
		Name      string
		Namespace string
		Info      struct{ Status string }
		Manifest  string
	}
	decodeErr := json.NewDecoder(compressed).Decode(&release)
	closeErr := compressed.Close()
	if decodeErr != nil {
		return nil, fmt.Errorf("decode release metadata: %w", decodeErr)
	}
	if closeErr != nil {
		return nil, fmt.Errorf("close compressed release: %w", closeErr)
	}
	if release.Name != name || release.Namespace != namespace || release.Info.Status != "deployed" {
		return nil, fmt.Errorf("stored release identity or status does not match the deployed release")
	}

	manifest := make(releaseManifest)
	documents := yaml.NewYAMLOrJSONDecoder(strings.NewReader(release.Manifest), 4096)
	for {
		var resource manifestResource
		err := documents.Decode(&resource)
		if err == io.EOF {
			return manifest, nil
		}
		if err != nil {
			return nil, fmt.Errorf("decode release manifest: %w", err)
		}
		resource.addTo(manifest, namespace)
	}
}

// manifestResource contains the manifest fields needed for ownership checks.
// Items holds nested objects from a Kubernetes List.
type manifestResource struct {
	APIVersion string `json:"apiVersion"`
	Kind       string
	Metadata   struct {
		Name      string
		Namespace string
		Labels    map[string]string
	}
	Items []manifestResource
}

// addTo indexes PVCs, Deployments, and StatefulSets in the release namespace,
// including objects nested in a List. A PVC's value records whether it declares
// backup-scope. An omitted object namespace inherits the release namespace.
func (r manifestResource) addTo(manifest releaseManifest, namespace string) {
	if r.Kind == "List" && r.APIVersion == "v1" {
		for _, item := range r.Items {
			item.addTo(manifest, namespace)
		}
		return
	}
	if r.Metadata.Namespace != "" && r.Metadata.Namespace != namespace {
		return
	}
	switch {
	case r.APIVersion == "v1" && r.Kind == "PersistentVolumeClaim":
		_, marked := r.Metadata.Labels[backupScopeLabel]
		manifest[ResourceRef{Kind: r.Kind, Name: r.Metadata.Name}] = marked
	case r.APIVersion == "apps/v1" && (r.Kind == deploymentKind || r.Kind == statefulSetKind):
		manifest[ResourceRef{Kind: r.Kind, Name: r.Metadata.Name}] = false
	}
}
