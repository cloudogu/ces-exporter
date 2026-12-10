package discovery

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/base64"
	"encoding/json"
	"strconv"
	"testing"

	componentv1 "github.com/cloudogu/k8s-component-lib/api/v1"
	doguv3 "github.com/cloudogu/k8s-dogu-lib/v3/api/v3beta1"
	"github.com/stretchr/testify/require"
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	kubefake "k8s.io/client-go/kubernetes/fake"
	"k8s.io/utils/ptr"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
)

// fixtureNamespace is the namespace used by the default objects and queries.
const fixtureNamespace = "ces"

// discoveryFixture holds isolated fake API stores and the Kubernetes boundary mock.
// Set a read error or add fake client reactors before starting a query to inject errors.
type discoveryFixture struct {
	client.Reader
	t             *testing.T
	kube          *MockKubernetes
	builtIn       *kubefake.Clientset
	doguListCalls int
	doguErr       error
	componentErr  error
}

// newDiscoveryFixture seeds the appropriate API stores with the supplied objects.
// Kubernetes clients are mocked at the Discovery boundary and backed by in-memory typed clients.
func newDiscoveryFixture(t *testing.T, objects ...runtime.Object) *discoveryFixture {
	t.Helper()
	f := &discoveryFixture{t: t, kube: NewMockKubernetes(t)}
	var builtIn, resources []runtime.Object
	for _, obj := range objects {
		switch obj := obj.(type) {
		case *doguv3.Dogu, *componentv1.Component:
			resources = append(resources, obj)
		default:
			builtIn = append(builtIn, obj)
		}
	}
	f.builtIn = kubefake.NewSimpleClientset(builtIn...)
	scheme := runtime.NewScheme()
	schemeBuilder := runtime.NewSchemeBuilder(doguv3.AddToScheme, componentv1.AddToScheme)
	require.NoError(t, schemeBuilder.AddToScheme(scheme))
	f.Reader = fake.NewClientBuilder().WithScheme(scheme).WithRuntimeObjects(resources...).Build()
	return f
}

// discovery connects the fixture's Apps, Core, Dogu and Component clients
// to a Discovery that the test can query.
func (f *discoveryFixture) discovery() Discovery {
	f.kube.EXPECT().AppsV1().Return(f.builtIn.AppsV1()).Maybe()
	f.kube.EXPECT().CoreV1().Return(f.builtIn.CoreV1()).Maybe()
	return New(f.kube, f)
}

// List records Dogu reads and checks the Component migration selector.
func (f *discoveryFixture) List(ctx context.Context, list client.ObjectList, opts ...client.ListOption) error {
	f.t.Helper()
	switch list.(type) {
	case *doguv3.DoguList:
		f.doguListCalls++
		if f.doguErr != nil {
			return f.doguErr
		}
	case *componentv1.ComponentList:
		options := (&client.ListOptions{}).ApplyOptions(opts)
		require.NotNil(f.t, options.LabelSelector)
		require.Equal(f.t, "k8s.cloudogu.com/stateful-component=true", options.LabelSelector.String())
		if f.componentErr != nil {
			return f.componentErr
		}
		// Include ineligible Components to model a stale API response.
		opts = []client.ListOption{client.InNamespace(options.Namespace)}
	}
	return f.Reader.List(ctx, list, opts...)
}

// fixtureMeta returns fresh namespaced metadata with a predictable, nonempty UID.
// Callers may change the namespace, UID, labels or annotations to model exceptions.
func fixtureMeta(name string) metav1.ObjectMeta {
	return metav1.ObjectMeta{Name: name, Namespace: fixtureNamespace, UID: types.UID(name + "-uid")}
}

// fixtureDogu creates a Dogu on the modern endpoint with the supplied spec API version.
// Pass an empty version to model a Dogu that uses the default V2 semantics.
func fixtureDogu(name, qualifiedName string, version doguv3.DoguApiVersion) *doguv3.Dogu {
	return &doguv3.Dogu{ObjectMeta: fixtureMeta(name), Spec: doguv3.DoguSpec{Name: qualifiedName, DoguApiVersion: version}}
}

// fixtureComponent creates a Component with independent CR, release and deployment
// namespace names. Its label records whether the Component participates in migration.
func fixtureComponent(name, release, deployNamespace string, stateful bool) *componentv1.Component {
	obj := &componentv1.Component{ObjectMeta: fixtureMeta(name)}
	obj.Spec.Name = release
	obj.Spec.DeployNamespace = deployNamespace
	obj.Labels = map[string]string{statefulComponentLabel: strconv.FormatBool(stateful)}
	return obj
}

// fixturePVC creates a claim with the given ownership labels and default filesystem mode.
// Its metadata and spec remain editable for conflicting ownership or block-mode scenarios.
func fixturePVC(name string, labels map[string]string) *corev1.PersistentVolumeClaim {
	obj := &corev1.PersistentVolumeClaim{ObjectMeta: fixtureMeta(name)}
	obj.Labels = labels
	return obj
}

// fixtureVolume creates a named pod volume pointing to a PVC.
func fixtureVolume(name, claim string) corev1.Volume {
	return corev1.Volume{Name: name, VolumeSource: corev1.VolumeSource{
		PersistentVolumeClaim: &corev1.PersistentVolumeClaimVolumeSource{ClaimName: claim},
	}}
}

// fixtureTemplate constructs a pod template using the supplied volumes.
func fixtureTemplate(volumes ...corev1.Volume) corev1.PodTemplateSpec {
	return corev1.PodTemplateSpec{Spec: corev1.PodSpec{Volumes: volumes}}
}

// fixtureRef makes a controller reference from live metadata, including its UID.
func fixtureRef(apiVersion, kind string, obj metav1.Object) metav1.OwnerReference {
	return metav1.OwnerReference{APIVersion: apiVersion, Kind: kind, Name: obj.GetName(), UID: obj.GetUID(), Controller: ptr.To(true)}
}

// fixturePod creates a pod with arbitrary controller references and volumes.
func fixturePod(name string, controllers []metav1.OwnerReference, volumes ...corev1.Volume) *corev1.Pod {
	pod := &corev1.Pod{ObjectMeta: fixtureMeta(name), Spec: fixtureTemplate(volumes...).Spec}
	pod.OwnerReferences = controllers
	return pod
}

// fixtureDeployment creates a Deployment with configurable metadata and volumes.
// Replicas are omitted so the default of one can be tested or overridden.
func fixtureDeployment(meta metav1.ObjectMeta, volumes ...corev1.Volume) *appsv1.Deployment {
	return &appsv1.Deployment{ObjectMeta: meta, Spec: appsv1.DeploymentSpec{Template: fixtureTemplate(volumes...)}}
}

// fixtureStatefulSet creates a StatefulSet with an explicit ordinal range and claim templates.
// Tests can add explicit volumes to its pod template as needed.
func fixtureStatefulSet(meta metav1.ObjectMeta, start, replicas int32, claims ...corev1.PersistentVolumeClaim) *appsv1.StatefulSet {
	return &appsv1.StatefulSet{ObjectMeta: meta, Spec: appsv1.StatefulSetSpec{
		Replicas: ptr.To(replicas), Ordinals: &appsv1.StatefulSetOrdinals{Start: start}, VolumeClaimTemplates: claims,
	}}
}

// fixtureReplicaSet creates either a standalone ReplicaSet or a child with the
// controller references in meta, using the supplied volumes as its pod template.
func fixtureReplicaSet(meta metav1.ObjectMeta, volumes ...corev1.Volume) *appsv1.ReplicaSet {
	return &appsv1.ReplicaSet{ObjectMeta: meta, Spec: appsv1.ReplicaSetSpec{Template: fixtureTemplate(volumes...)}}
}

// fixtureReleaseAnnotations returns Helm metadata for a release in the fixture namespace.
func fixtureReleaseAnnotations(release string) map[string]string {
	return map[string]string{helmReleaseName: release, helmReleaseNamespace: fixtureNamespace}
}

// fixtureHelmSecret encodes a release in the same format as Helm Secret storage.
// Revision, stored status, namespace and manifest can be varied independently.
func fixtureHelmSecret(t *testing.T, name, namespace string, revision int, status, manifest string) *corev1.Secret {
	t.Helper()
	secret := &corev1.Secret{
		ObjectMeta: fixtureMeta("sh.helm.release.v1." + name + ".v" + strconv.Itoa(revision)),
		Type:       helmSecretType,
	}
	secret.Labels = map[string]string{"owner": "helm", "name": name, "status": "deployed", "version": strconv.Itoa(revision)}
	payload := map[string]any{"name": name, "namespace": namespace, "info": map[string]string{"status": status}, "manifest": manifest}
	data, err := json.Marshal(payload)
	require.NoError(t, err)
	secret.Data = map[string][]byte{"release": fixtureHelmPayload(t, data)}
	return secret
}

// fixtureHelmPayload compresses arbitrary release bytes so tests can model bad JSON
// independently of the compression and base64 layers.
func fixtureHelmPayload(t *testing.T, data []byte) []byte {
	t.Helper()
	// Secret.Data already represents the outer Kubernetes decoding. Encode only Helm's inner payload here.
	var compressed bytes.Buffer
	writer := gzip.NewWriter(&compressed)
	_, err := writer.Write(data)
	require.NoError(t, err)
	require.NoError(t, writer.Close())
	return []byte(base64.StdEncoding.EncodeToString(compressed.Bytes()))
}
