package exportwebhook

import (
	"encoding/json"
	"fmt"
	"path"
	"strings"

	"github.com/cloudogu/ces-exporter/discovery"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/utils/ptr"
)

const (
	// sidecarName identifies the container added by the webhook.
	sidecarName = "ces-exporter-sidecar"
	// keyVolumeName identifies the volume that provides the SSH public key.
	keyVolumeName = "ces-exporter-public-key"
	// injectedAnnotation records which Pods have already been patched.
	injectedAnnotation = "k8s.cloudogu.com/exporter-injected"
)

// patchOperation is an RFC 6902 operation in an admission mutation.
type patchOperation struct {
	Op    string `json:"op"`
	Path  string `json:"path"`
	Value any    `json:"value"`
}

// HasInjectedSidecar reports whether the Pod carries both the webhook's marker
// and its export container. The Pod must be non-nil.
func HasInjectedSidecar(pod *corev1.Pod) bool {
	return pod.Annotations[injectedAnnotation] == "true" && HasSidecar(pod)
}

// InjectedSidecarReady reports whether the non-nil Pod has the webhook's
// injected export container and Kubernetes reports that container as ready.
func InjectedSidecarReady(pod *corev1.Pod) bool {
	if !HasInjectedSidecar(pod) {
		return false
	}
	for _, status := range pod.Status.ContainerStatuses {
		if status.Name == sidecarName {
			return status.Ready
		}
	}
	return false
}

// HasSidecar reports whether the non-nil Pod specifies the export container.
func HasSidecar(pod *corev1.Pod) bool {
	for _, container := range pod.Spec.Containers {
		if container.Name == sidecarName {
			return true
		}
	}
	return false
}

// injectionPatch encodes the sidecar, key volume, and marker additions. The
// selected volumes must refer to the supplied Pod. A previously injected
// sidecar yields no patch. Reserved name collisions and encoding errors fail.
func injectionPatch(pod *corev1.Pod, volumes []discovery.PodVolume, config Config) ([]byte, error) {
	for _, container := range pod.Spec.Containers {
		if container.Name == sidecarName {
			if pod.Annotations[injectedAnnotation] == "true" {
				return nil, nil
			}
			return nil, fmt.Errorf("reserved sidecar name %q already exists", sidecarName)
		}
	}
	for _, volume := range pod.Spec.Volumes {
		if volume.Name == keyVolumeName {
			return nil, fmt.Errorf("reserved key volume name %q already exists", keyVolumeName)
		}
	}

	container := exporterSidecar(config, volumes)
	key := corev1.Volume{
		Name: keyVolumeName,
		VolumeSource: corev1.VolumeSource{ConfigMap: &corev1.ConfigMapVolumeSource{
			LocalObjectReference: corev1.LocalObjectReference{Name: config.PublicKeyConfigMap},
			Items:                []corev1.KeyToPath{{Key: config.PublicKeyDataKey, Path: config.PublicKeyDataKey}},
		}},
	}
	// Append to existing lists so the application keeps its containers and volumes.
	patch := []patchOperation{
		{Op: "add", Path: "/spec/containers/-", Value: container},
		{Op: "add", Path: "/spec/volumes/-", Value: key},
	}
	if len(pod.Annotations) == 0 {
		patch = append(patch, patchOperation{Op: "add", Path: "/metadata/annotations", Value: map[string]string{injectedAnnotation: "true"}})
	} else {
		annotationPath := "/metadata/annotations/" + strings.ReplaceAll(injectedAnnotation, "/", "~1")
		patch = append(patch, patchOperation{Op: "add", Path: annotationPath, Value: "true"})
	}
	return json.Marshal(patch)
}

// exporterSidecar builds the rsync container with read-only mounts for the
// SSH key and each selected PVC. The caller must supply at least one selection.
func exporterSidecar(config Config, volumes []discovery.PodVolume) corev1.Container {
	mounts := []corev1.VolumeMount{{
		Name: keyVolumeName, MountPath: "/root/.ssh/authorized_keys", SubPath: config.PublicKeyDataKey, ReadOnly: true,
	}}
	mounted := make(map[string]bool, len(volumes))
	for _, volume := range volumes {
		// Different Pod volumes can refer to the same PVC, which has one export path.
		if mounted[volume.PVCName] {
			continue
		}
		mounted[volume.PVCName] = true
		mounts = append(mounts, corev1.VolumeMount{Name: volume.VolumeName, MountPath: path.Join("/export", volume.PVCName), ReadOnly: true})
	}
	container := corev1.Container{
		Name: sidecarName, Image: config.SidecarImage, ImagePullPolicy: corev1.PullIfNotPresent, VolumeMounts: mounts,
		SecurityContext: &corev1.SecurityContext{
			RunAsUser: ptr.To(int64(0)), RunAsNonRoot: ptr.To(false),
			Capabilities: &corev1.Capabilities{
				Drop: []corev1.Capability{"ALL"},
				Add:  []corev1.Capability{"DAC_OVERRIDE", "SYS_CHROOT", "NET_BIND_SERVICE", "SETGID", "SETUID"},
			},
		},
	}
	if owner := volumes[0].ClaimKey; owner.OwnerType == discovery.OwnerDogu {
		container.Env = []corev1.EnvVar{{Name: "DOGU_NAME", Value: owner.OwnerName}}
	}
	return container
}
