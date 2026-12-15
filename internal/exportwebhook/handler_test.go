package exportwebhook

import (
	"bytes"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/cloudogu/ces-exporter/discovery"
	"github.com/cloudogu/ces-exporter/internal/exportendpoint"
	componentv1 "github.com/cloudogu/k8s-component-lib/api/v1"
	doguv3 "github.com/cloudogu/k8s-dogu-lib/v3/api/v3beta1"
	jsonpatch "github.com/evanphx/json-patch/v5"
	"github.com/stretchr/testify/require"
	admissionv1 "k8s.io/api/admission/v1"
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	kubefake "k8s.io/client-go/kubernetes/fake"
	k8stesting "k8s.io/client-go/testing"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
)

// TestAdmissionExportMode checks the reusable ConfigMap, real PVC discovery
// for an unsaved Pod, patch application, and fail-open behavior on read errors.
func TestAdmissionExportMode(t *testing.T) {
	const namespace = "ecosystem"
	const doguName = "nexus"
	const keyName = "ces-importer-public-key"
	volume := corev1.Volume{
		Name:         "dogu-data",
		VolumeSource: corev1.VolumeSource{PersistentVolumeClaim: &corev1.PersistentVolumeClaimVolumeSource{ClaimName: doguName}},
	}
	alias := volume
	alias.Name = "same-claim"
	external := corev1.Volume{
		Name:         "external",
		VolumeSource: corev1.VolumeSource{PersistentVolumeClaim: &corev1.PersistentVolumeClaimVolumeSource{ClaimName: "external"}},
	}
	set := &appsv1.StatefulSet{
		ObjectMeta: metav1.ObjectMeta{Name: doguName, Namespace: namespace, UID: "set", Labels: map[string]string{"dogu.name": doguName}},
		Spec:       appsv1.StatefulSetSpec{Template: corev1.PodTemplateSpec{Spec: corev1.PodSpec{Volumes: []corev1.Volume{volume, alias, external}}}},
	}
	kube := kubefake.NewSimpleClientset(
		&corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{Name: keyName, Namespace: namespace}, Data: map[string]string{"publicKey": "test-key"}},
	)
	dogu := &doguv3.Dogu{
		ObjectMeta: metav1.ObjectMeta{Name: doguName, Namespace: namespace},
		Spec:       doguv3.DoguSpec{Name: "official/" + doguName, DoguApiVersion: doguv3.DoguApiVersionV2},
	}
	pvc := &corev1.PersistentVolumeClaim{ObjectMeta: metav1.ObjectMeta{Name: doguName, Namespace: namespace}}
	scheme := runtime.NewScheme()
	schemeBuilder := runtime.NewSchemeBuilder(doguv3.AddToScheme, componentv1.AddToScheme, appsv1.AddToScheme, corev1.AddToScheme)
	require.NoError(t, schemeBuilder.AddToScheme(scheme))
	resources := fake.NewClientBuilder().WithScheme(scheme).WithObjects(dogu, pvc, set).Build()
	discover := discovery.New(resources)
	configMaps := kube.CoreV1().ConfigMaps(namespace)
	handler := NewHandler(Config{Namespace: namespace, SidecarImage: "test-sidecar", PublicKeyConfigMap: keyName, PublicKeyDataKey: "publicKey"}, configMaps, discover)
	pod := corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{
			Name: "nexus-0", Annotations: map[string]string{"application": "keep"},
			OwnerReferences: []metav1.OwnerReference{*metav1.NewControllerRef(set, appsv1.SchemeGroupVersion.WithKind("StatefulSet"))},
		},
		Spec: corev1.PodSpec{
			Containers: []corev1.Container{{Name: "app", VolumeMounts: []corev1.VolumeMount{{Name: volume.Name, MountPath: "/data"}}}},
			Volumes:    []corev1.Volume{volume, alias, external},
		},
	}
	raw, err := json.Marshal(pod)
	require.NoError(t, err)
	request := admissionv1.AdmissionRequest{
		UID: "admission", Operation: admissionv1.Create, Namespace: namespace,
		Resource: metav1.GroupVersionResource{Version: "v1", Resource: "pods"},
		Object:   runtime.RawExtension{Raw: raw},
	}

	require.Empty(t, admit(t, handler, &request).Patch)
	mode, err := configMaps.Create(t.Context(), &corev1.ConfigMap{
		ObjectMeta: metav1.ObjectMeta{Name: ModeConfigMapName, Namespace: namespace},
		Data:       map[string]string{"exportMode": "false"},
	}, metav1.CreateOptions{})
	require.NoError(t, err)
	require.Empty(t, admit(t, handler, &request).Patch)

	mode.Data["exportMode"] = "true"
	mode, err = configMaps.Update(t.Context(), mode, metav1.UpdateOptions{})
	require.NoError(t, err)
	response := admit(t, handler, &request)
	require.Empty(t, response.Warnings)
	require.NotNil(t, response.PatchType)
	require.Equal(t, admissionv1.PatchTypeJSONPatch, *response.PatchType)
	patch, err := jsonpatch.DecodePatch(response.Patch)
	require.NoError(t, err)
	patched, err := patch.Apply(raw)
	require.NoError(t, err)
	var mutated corev1.Pod
	require.NoError(t, json.Unmarshal(patched, &mutated))
	require.Len(t, mutated.Spec.Containers, 2)
	require.Equal(t, pod.Spec.Containers[0], mutated.Spec.Containers[0])
	require.Equal(t, "keep", mutated.Annotations["application"])
	require.Equal(t, "statefulset.nexus.0", mutated.Labels[exportendpoint.LabelKey])
	require.Len(t, mutated.Spec.Volumes, 4)
	require.Equal(t, keyName, mutated.Spec.Volumes[3].ConfigMap.Name)
	sidecar := mutated.Spec.Containers[1]
	require.Equal(t, "test-sidecar", sidecar.Image)
	require.Equal(t, []corev1.VolumeMount{
		{Name: keyVolumeName, MountPath: "/root/.ssh/authorized_keys", SubPath: "publicKey", ReadOnly: true},
		{Name: volume.Name, MountPath: "/export/nexus", ReadOnly: true},
	}, sidecar.VolumeMounts)
	// The sidecar image adds DOGU_NAME to its SSH banner; the endpoint ID lets
	// the exporter tell which endpoint answers behind the shared Service.
	require.Equal(t, []corev1.EnvVar{{Name: "DOGU_NAME", Value: "statefulset.nexus.0"}}, sidecar.Env)
	require.True(t, HasInjectedSidecar(&mutated))
	require.False(t, HasInjectedSidecar(&pod))
	markedOnly := pod.DeepCopy()
	markedOnly.Annotations[injectedAnnotation] = "true"
	require.False(t, HasInjectedSidecar(markedOnly))

	t.Run("ignores non-Pod creates", func(t *testing.T) {
		update := request.DeepCopy()
		update.Operation = admissionv1.Update
		response := admit(t, handler, update)
		require.Empty(t, response.Patch)
		require.Empty(t, response.Warnings)
	})

	t.Run("allows requests that cannot be mutated", func(t *testing.T) {
		for _, tc := range []struct {
			name  string
			alter func(*corev1.Pod)
		}{
			{name: "different Pod namespace", alter: func(p *corev1.Pod) { p.Namespace = "different" }},
			{name: "sidecar name already in use", alter: func(p *corev1.Pod) { p.Spec.Containers[0].Name = sidecarName }},
			{name: "key volume name already in use", alter: func(p *corev1.Pod) {
				p.Spec.Volumes = append(p.Spec.Volumes, corev1.Volume{Name: keyVolumeName})
			}},
		} {
			t.Run(tc.name, func(t *testing.T) {
				changed := pod.DeepCopy()
				tc.alter(changed)
				review := request.DeepCopy()
				var err error
				review.Object.Raw, err = json.Marshal(changed)
				require.NoError(t, err)
				response := admit(t, handler, review)
				require.Empty(t, response.Patch)
				require.Len(t, response.Warnings, 1)
			})
		}
		malformed := request.DeepCopy()
		malformed.Object.Raw = []byte(`true`)
		response := admit(t, handler, malformed)
		require.Empty(t, response.Patch)
		require.Len(t, response.Warnings, 1)
	})

	t.Run("requires a nonempty importer public key", func(t *testing.T) {
		key, err := configMaps.Get(t.Context(), keyName, metav1.GetOptions{})
		require.NoError(t, err)
		require.NoError(t, configMaps.Delete(t.Context(), keyName, metav1.DeleteOptions{}))
		response := admit(t, handler, &request)
		require.Empty(t, response.Patch)
		require.Len(t, response.Warnings, 1)
		empty := key.DeepCopy()
		empty.Data["publicKey"] = " \n"
		_, err = configMaps.Create(t.Context(), empty, metav1.CreateOptions{})
		require.NoError(t, err)
		response = admit(t, handler, &request)
		require.Empty(t, response.Patch)
		require.Len(t, response.Warnings, 1)
		_, err = configMaps.Update(t.Context(), key, metav1.UpdateOptions{})
		require.NoError(t, err)
	})

	t.Run("preserves existing pod labels", func(t *testing.T) {
		labeledPod := pod.DeepCopy()
		labeledPod.Labels = map[string]string{"app": "nexus", exportendpoint.LabelKey: "stale"}
		labeledRaw, err := json.Marshal(labeledPod)
		require.NoError(t, err)
		labeledRequest := request.DeepCopy()
		labeledRequest.Object.Raw = labeledRaw

		response := admit(t, handler, labeledRequest)
		patch, err := jsonpatch.DecodePatch(response.Patch)
		require.NoError(t, err)
		patched, err := patch.Apply(labeledRaw)
		require.NoError(t, err)
		var mutated corev1.Pod
		require.NoError(t, json.Unmarshal(patched, &mutated))
		require.Equal(t, map[string]string{"app": "nexus", exportendpoint.LabelKey: "statefulset.nexus.0"}, mutated.Labels)
	})

	request.Object.Raw = patched
	require.Empty(t, admit(t, handler, &request).Patch)
	noVolumes := pod.DeepCopy()
	noVolumes.Spec.Volumes = nil
	request.Object.Raw, err = json.Marshal(noVolumes)
	require.NoError(t, err)
	response = admit(t, handler, &request)
	require.Empty(t, response.Patch)
	require.Empty(t, response.Warnings)
	request.Object.Raw = raw
	mode.Data["exportMode"] = "false"
	_, err = configMaps.Update(t.Context(), mode, metav1.UpdateOptions{})
	require.NoError(t, err)
	require.Empty(t, admit(t, handler, &request).Patch)

	kube.PrependReactor("get", "configmaps", func(k8stesting.Action) (bool, runtime.Object, error) {
		return true, nil, errors.New("config maps unavailable")
	})
	response = admit(t, handler, &request)
	require.Empty(t, response.Patch)
	require.NotEmpty(t, response.Warnings)
}

func TestAdmissionRejectsInvalidHTTPRequests(t *testing.T) {
	handler := NewHandler(Config{}, nil, nil)
	for _, tc := range []struct {
		method string
		body   string
		status int
	}{
		{method: http.MethodGet, status: http.StatusMethodNotAllowed},
		{method: http.MethodPost, body: `{`, status: http.StatusBadRequest},
		{method: http.MethodPost, body: `{}`, status: http.StatusBadRequest},
	} {
		recorder := httptest.NewRecorder()
		handler.ServeHTTP(recorder, httptest.NewRequest(tc.method, Path, bytes.NewBufferString(tc.body)))
		require.Equal(t, tc.status, recorder.Code)
	}
}

// admit submits a review over the HTTP interface and verifies that the webhook
// allows the Pod and echoes the admission UID.
func admit(t *testing.T, handler http.Handler, request *admissionv1.AdmissionRequest) *admissionv1.AdmissionResponse {
	t.Helper()
	body, err := json.Marshal(admissionv1.AdmissionReview{Request: request})
	require.NoError(t, err)
	recorder := httptest.NewRecorder()
	handler.ServeHTTP(recorder, httptest.NewRequest(http.MethodPost, Path, bytes.NewReader(body)))
	require.Equal(t, http.StatusOK, recorder.Code)
	var result admissionv1.AdmissionReview
	require.NoError(t, json.Unmarshal(recorder.Body.Bytes(), &result))
	require.NotNil(t, result.Response)
	require.Equal(t, request.UID, result.Response.UID)
	require.True(t, result.Response.Allowed)
	return result.Response
}
