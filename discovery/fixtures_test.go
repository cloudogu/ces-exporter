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
	componentclient "github.com/cloudogu/k8s-component-lib/client"
	doguv2 "github.com/cloudogu/k8s-dogu-lib/v3/api/v2"
	doguv3 "github.com/cloudogu/k8s-dogu-lib/v3/api/v3beta1"
	dogufake "github.com/cloudogu/k8s-dogu-lib/v3/client/fake"
	"github.com/stretchr/testify/require"
	appsv1 "k8s.io/api/apps/v1"
	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	kubefake "k8s.io/client-go/kubernetes/fake"
	batchclient "k8s.io/client-go/kubernetes/typed/batch/v1"
	"k8s.io/utils/ptr"
)

// fixtureNamespace is the namespace used by the default objects and queries.
const fixtureNamespace = "ces"

// discoveryFixture holds isolated fake API stores and the Kubernetes boundary mock.
// Set componentErr or add fake client reactors before starting a query to inject read errors.
type discoveryFixture struct {
	t            *testing.T
	kube         *MockKubernetes
	builtIn      *kubefake.Clientset
	dogus        *dogufake.Clientset
	components   []componentv1.Component
	componentErr error
}

// newDiscoveryFixture seeds the appropriate API stores with the supplied objects.
// Kubernetes clients are mocked at the Discovery boundary and backed by in-memory typed clients.
func newDiscoveryFixture(t *testing.T, objects ...runtime.Object) *discoveryFixture {
	t.Helper()
	f := &discoveryFixture{t: t, kube: NewMockKubernetes(t)}
	var builtIn, dogus []runtime.Object
	for _, obj := range objects {
		switch obj := obj.(type) {
		case *doguv2.Dogu, *doguv3.Dogu:
			dogus = append(dogus, obj)
		case *componentv1.Component:
			f.components = append(f.components, *obj.DeepCopy())
		default:
			builtIn = append(builtIn, obj)
		}
	}
	f.builtIn = kubefake.NewSimpleClientset(builtIn...)
	f.dogus = dogufake.NewSimpleClientset(dogus...)
	return f
}

// discovery connects the fixture clients to the real Discovery. An optional batch
// client replaces the default so a test can exercise a generated typed workload mock.
func (f *discoveryFixture) discovery(batch ...batchclient.BatchV1Interface) Discovery {
	f.kube.EXPECT().AppsV1().Return(f.builtIn.AppsV1()).Maybe()
	f.kube.EXPECT().CoreV1().Return(f.builtIn.CoreV1()).Maybe()
	if len(batch) == 1 {
		f.kube.EXPECT().BatchV1().Return(batch[0]).Maybe()
	} else {
		f.kube.EXPECT().BatchV1().Return(f.builtIn.BatchV1()).Maybe()
	}
	return New(f.kube, f.dogus, f)
}

// Components supplies the namespace-scoped Component client used by discovery.
// The embedded interface on the returned client leaves unrelated API methods unused.
func (f *discoveryFixture) Components(namespace string) componentclient.ComponentInterface {
	return &fixtureComponentClient{fixture: f, namespace: namespace}
}

// fixtureComponentClient exposes only the Component read used by Discovery.
type fixtureComponentClient struct {
	componentclient.ComponentInterface
	fixture   *discoveryFixture
	namespace string
}

// List checks the migration selector and returns the fixture's response for this
// namespace. Objects with a mismatched eligibility label can model a stale API response.
func (c *fixtureComponentClient) List(_ context.Context, options metav1.ListOptions) (*componentv1.ComponentList, error) {
	c.fixture.t.Helper()
	require.Equal(c.fixture.t, "k8s.cloudogu.com/stateful-component=true", options.LabelSelector)
	if c.fixture.componentErr != nil {
		return nil, c.fixture.componentErr
	}
	list := &componentv1.ComponentList{}
	for _, component := range c.fixture.components {
		if component.Namespace == c.namespace {
			list.Items = append(list.Items, *component.DeepCopy())
		}
	}
	return list, nil
}

// fixtureCronJobs adapts the generated read mock to Kubernetes' full CronJob client.
type fixtureCronJobs struct {
	batchclient.CronJobInterface
	read *mockTypedWorkloadClient[*batchv1.CronJob, batchv1.CronJobList]
}

// List forwards the namespace-scoped read to the generated mock.
func (c fixtureCronJobs) List(ctx context.Context, options metav1.ListOptions) (*batchv1.CronJobList, error) {
	return c.read.List(ctx, options)
}

// fixtureBatch exposes a mocked CronJob client alongside the ordinary fixture batch clients.
type fixtureBatch struct {
	batchclient.BatchV1Interface
	t        *testing.T
	cronJobs fixtureCronJobs
}

// CronJobs returns the configured client and checks the requested namespace.
func (b fixtureBatch) CronJobs(namespace string) batchclient.CronJobInterface {
	b.t.Helper()
	require.Equal(b.t, fixtureNamespace, namespace)
	return b.cronJobs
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

// fixtureLegacyDogu creates a Dogu available from the legacy API endpoint.
func fixtureLegacyDogu(name, qualifiedName string) *doguv2.Dogu {
	return &doguv2.Dogu{ObjectMeta: fixtureMeta(name), Spec: doguv2.DoguSpec{Name: qualifiedName}}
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

// fixtureController is a Kubernetes object that can seed a fake client and serve as a controller reference.
type fixtureController interface {
	runtime.Object
	metav1.Object
}

// fixtureDiagnosticController creates an unsupported workload and returns its
// API version for pod ownership references. An unknown kind fails the test.
func fixtureDiagnosticController(t *testing.T, kind string, meta metav1.ObjectMeta, volumes ...corev1.Volume) (fixtureController, string) {
	t.Helper()
	template := fixtureTemplate(volumes...)
	switch kind {
	case "CronJob":
		spec := batchv1.CronJobSpec{JobTemplate: batchv1.JobTemplateSpec{Spec: batchv1.JobSpec{Template: template}}}
		return &batchv1.CronJob{ObjectMeta: meta, Spec: spec}, "batch/v1"
	case "Job":
		return &batchv1.Job{ObjectMeta: meta, Spec: batchv1.JobSpec{Template: template}}, "batch/v1"
	case "DaemonSet":
		return &appsv1.DaemonSet{ObjectMeta: meta, Spec: appsv1.DaemonSetSpec{Template: template}}, "apps/v1"
	case "ReplicaSet":
		return fixtureReplicaSet(meta, volumes...), "apps/v1"
	case "ReplicationController":
		return &corev1.ReplicationController{ObjectMeta: meta, Spec: corev1.ReplicationControllerSpec{Template: &template}}, "v1"
	default:
		t.Fatalf("no fixture for controller kind %q", kind)
		return nil, ""
	}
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
