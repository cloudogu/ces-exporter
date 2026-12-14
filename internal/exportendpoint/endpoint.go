// Package exportendpoint names the export endpoints that the exporter API
// offers and the admission webhook labels on injected Pods.
package exportendpoint

import (
	"crypto/sha256"
	"encoding/hex"
	"path"
	"strconv"
	"strings"

	"github.com/cloudogu/ces-exporter/discovery"
	"k8s.io/apimachinery/pkg/util/validation"
)

// ID derives the endpoint identity of a source workload. It is computed on
// every request instead of stored, so it stays stable across Pod replacements.
// A StatefulSet replica adds its ordinal; all replicas of a Deployment share
// one endpoint because they share their claims.
func ID(workload discovery.ResourceRef, ordinal *int32) string {
	id := strings.ToLower(workload.Kind) + "." + strings.ToLower(workload.Name)
	if ordinal != nil {
		id += "." + strconv.Itoa(int(*ordinal))
	}
	if len(id) <= validation.LabelValueMaxLength {
		return id
	}
	// Keep a readable prefix and make the shortened value unique by the full id's hash.
	sum := sha256.Sum256([]byte(id))
	suffix := "-" + hex.EncodeToString(sum[:])[:hashLength]
	return id[:validation.LabelValueMaxLength-len(suffix)] + suffix
}

// hashLength is the number of hex characters of the hash that shortens an overlong id.
const hashLength = 8

// LabelKey is the Pod label whose value is the endpoint ID. The exporter
// service selects the current source Pod by this label.
const LabelKey = "k8s.cloudogu.com/exporter-endpoint"

// exportRoot is the directory in the exporter sidecar below which every
// selected PVC is mounted.
const exportRoot = "/export"

// SourcePath is the directory in the exporter sidecar that holds the data of
// the named PVC. The webhook mounts the claim there and the API reports it.
func SourcePath(pvcName string) string {
	return path.Join(exportRoot, pvcName)
}
