package discovery

import (
	"context"
	"strconv"
	"strings"
	"testing"

	componentv1 "github.com/cloudogu/k8s-component-lib/api/v1"
	doguv3 "github.com/cloudogu/k8s-dogu-lib/v3/api/v3beta1"
	"github.com/stretchr/testify/require"
	appsv1 "k8s.io/api/apps/v1"
	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/utils/ptr"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/apiutil"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
)

// fixtureNamespace is the namespace used by the default objects and queries.
const fixtureNamespace = "ces"

// discoveryFixture wraps a fake resource reader and records reads.
// Set a read error before starting a query to inject failures.
type discoveryFixture struct {
	client.Reader
	t                 *testing.T
	doguListCalls     int
	doguErr           error
	componentErr      error
	allComponents     bool
	scheme            *runtime.Scheme
	reads             []fixtureRead
	readErrors        map[fixtureRead]error
	workloadSelectors []string
}

type fixtureRead struct {
	verb, resource string
}

// newDiscoveryFixture seeds the fake resource reader with the supplied objects.
func newDiscoveryFixture(t *testing.T, objects ...runtime.Object) *discoveryFixture {
	t.Helper()
	f := &discoveryFixture{t: t, readErrors: make(map[fixtureRead]error)}
	f.scheme = runtime.NewScheme()
	schemeBuilder := runtime.NewSchemeBuilder(doguv3.AddToScheme, componentv1.AddToScheme, appsv1.AddToScheme, corev1.AddToScheme, batchv1.AddToScheme)
	require.NoError(t, schemeBuilder.AddToScheme(f.scheme))
	f.Reader = fake.NewClientBuilder().
		WithScheme(f.scheme).
		WithRuntimeObjects(objects...).
		WithIndex(&componentv1.Component{}, "metadata.name", func(obj client.Object) []string {
			return []string{obj.GetName()}
		}).
		Build()
	return f
}

func (f *discoveryFixture) discovery() Discovery {
	return New(f)
}

func (f *discoveryFixture) recordRead(verb string, obj runtime.Object) error {
	f.t.Helper()
	gk, err := apiutil.GVKForObject(obj, f.scheme)
	require.NoError(f.t, err)
	if verb == "list" {
		gk.Kind = strings.TrimSuffix(gk.Kind, "List")
	}
	resource, _ := meta.UnsafeGuessKindToResource(gk)
	read := fixtureRead{verb, resource.Resource}
	f.reads = append(f.reads, read)
	return f.readErrors[read]
}

func (f *discoveryFixture) Get(ctx context.Context, key client.ObjectKey, obj client.Object, opts ...client.GetOption) error {
	if err := f.recordRead("get", obj); err != nil {
		return err
	}
	return f.Reader.Get(ctx, key, obj, opts...)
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
		if f.allComponents {
			require.Nil(f.t, options.LabelSelector)
		} else {
			require.NotNil(f.t, options.LabelSelector)
			require.Equal(f.t, "k8s.cloudogu.com/stateful-component=true", options.LabelSelector.String())
		}
		if f.componentErr != nil {
			return f.componentErr
		}
	default:
		switch list.(type) {
		case *appsv1.DeploymentList, *appsv1.StatefulSetList:
			options := (&client.ListOptions{}).ApplyOptions(opts)
			if options.LabelSelector != nil {
				f.workloadSelectors = append(f.workloadSelectors, options.LabelSelector.String())
			}
		}
		if err := f.recordRead("list", list); err != nil {
			return err
		}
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

func fixtureVolumeStatus(claim, kind, workload string) doguv3.VolumeStatus {
	return doguv3.VolumeStatus{
		ClaimName: claim,
		State:     doguv3.VolumeStatusStateResizeFailed,
		MountedBy: []corev1.TypedLocalObjectReference{
			{APIGroup: ptr.To(appsv1.GroupName), Kind: kind, Name: workload},
		},
	}
}
