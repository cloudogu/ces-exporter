package main

import (
	"bytes"
	"context"
	"errors"
	"io"
	"testing"

	componentv1 "github.com/cloudogu/k8s-component-lib/api/v1"
	doguv3 "github.com/cloudogu/k8s-dogu-lib/v3/api/v3beta1"
	"github.com/stretchr/testify/require"
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"
)

func TestRestartDeletesOnlyInventoryPodsOnce(t *testing.T) {
	const namespace = "ecosystem"
	set := &appsv1.StatefulSet{ObjectMeta: metav1.ObjectMeta{Name: "store", Namespace: namespace, UID: "store-uid"}}
	selected := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{
			Name: "store-0", Namespace: namespace, UID: "store-0-uid",
			OwnerReferences: []metav1.OwnerReference{*metav1.NewControllerRef(set, appsv1.SchemeGroupVersion.WithKind("StatefulSet"))},
		},
	}
	dogu := &doguv3.Dogu{
		ObjectMeta: metav1.ObjectMeta{Name: "store", Namespace: namespace},
		Spec:       doguv3.DoguSpec{Name: "official/store", DoguApiVersion: doguv3.DoguApiVersionV3},
	}
	objects := []client.Object{set, selected, dogu}
	for _, name := range []string{"data", "config"} {
		selected.Spec.Volumes = append(selected.Spec.Volumes, corev1.Volume{
			Name: name, VolumeSource: corev1.VolumeSource{PersistentVolumeClaim: &corev1.PersistentVolumeClaimVolumeSource{ClaimName: name}},
		})
		dogu.Status.VolumeStatus = append(dogu.Status.VolumeStatus, doguv3.VolumeStatus{
			ClaimName: name, MountedBy: []corev1.TypedLocalObjectReference{{Kind: "StatefulSet", Name: set.Name}},
		})
		objects = append(objects, &corev1.PersistentVolumeClaim{ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: namespace}})
	}
	unrelated := &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: "unrelated", Namespace: namespace, UID: "unrelated-uid"}}
	foreign := selected.DeepCopy()
	foreign.Namespace = "other"
	foreign.UID = "foreign-uid"
	objects = append(objects, unrelated, foreign)

	scheme := runtime.NewScheme()
	schemeBuilder := runtime.NewSchemeBuilder(doguv3.AddToScheme, componentv1.AddToScheme, appsv1.AddToScheme, corev1.AddToScheme)
	require.NoError(t, schemeBuilder.AddToScheme(scheme))
	var deleted []client.ObjectKey
	resources := fake.NewClientBuilder().WithScheme(scheme).WithObjects(objects...).WithInterceptorFuncs(interceptor.Funcs{
		Delete: func(ctx context.Context, c client.WithWatch, obj client.Object, opts ...client.DeleteOption) error {
			deleted = append(deleted, client.ObjectKeyFromObject(obj))
			options := (&client.DeleteOptions{}).ApplyOptions(opts)
			require.NotNil(t, options.Preconditions)
			require.Equal(t, &selected.UID, options.Preconditions.UID)
			return c.Delete(ctx, obj, opts...)
		},
	}).Build()

	var out bytes.Buffer
	require.NoError(t, restartPods(t.Context(), resources, namespace, &out))
	require.Equal(t, []client.ObjectKey{client.ObjectKeyFromObject(selected)}, deleted)
	require.Equal(t, "Pod ecosystem/store-0 deleted\n", out.String())

	t.Run("pod was already deleted", func(t *testing.T) {
		out.Reset()
		resources := fake.NewClientBuilder().WithScheme(scheme).WithObjects(objects...).WithInterceptorFuncs(interceptor.Funcs{
			Delete: func(_ context.Context, _ client.WithWatch, obj client.Object, _ ...client.DeleteOption) error {
				return apierrors.NewNotFound(corev1.Resource("pods"), obj.GetName())
			},
		}).Build()
		require.NoError(t, restartPods(t.Context(), resources, namespace, &out))
		require.Empty(t, out.String())
	})

	t.Run("delete denied", func(t *testing.T) {
		denied := errors.New("denied by policy")
		resources := fake.NewClientBuilder().WithScheme(scheme).WithObjects(objects...).WithInterceptorFuncs(interceptor.Funcs{
			Delete: func(context.Context, client.WithWatch, client.Object, ...client.DeleteOption) error { return denied },
		}).Build()
		err := restartPods(t.Context(), resources, namespace, io.Discard)
		require.ErrorIs(t, err, denied)
		require.ErrorContains(t, err, "delete Pod ecosystem/store-0")
	})

	t.Run("selected pod has no original UID", func(t *testing.T) {
		out.Reset()
		withoutUID := selected.DeepCopy()
		withoutUID.UID = ""
		resources := fake.NewClientBuilder().WithScheme(scheme).WithObjects(objects[2:]...).WithObjects(set, withoutUID).Build()
		require.ErrorContains(t, restartPods(t.Context(), resources, namespace, &out), "pod ecosystem/store-0 changed since the initial listing")
		require.Empty(t, out.String())
	})

	t.Run("empty inventory", func(t *testing.T) {
		out.Reset()
		resources := fake.NewClientBuilder().WithScheme(scheme).Build()
		require.NoError(t, restartPods(t.Context(), resources, namespace, &out))
		require.Equal(t, "No Pods selected by inventory in namespace ecosystem\n", out.String())
	})

	t.Run("discovery list fails", func(t *testing.T) {
		discoveryErr := errors.New("discovery unavailable")
		resources := fake.NewClientBuilder().WithScheme(scheme).WithInterceptorFuncs(interceptor.Funcs{
			List: func(ctx context.Context, c client.WithWatch, list client.ObjectList, opts ...client.ListOption) error {
				if _, ok := list.(*corev1.PodList); ok {
					return c.List(ctx, list, opts...)
				}
				return discoveryErr
			},
		}).Build()
		err := restartPods(t.Context(), resources, namespace, io.Discard)
		require.ErrorIs(t, err, discoveryErr)
		require.ErrorContains(t, err, "discover export Pods")
	})
}
