package systeminfo

import (
	"context"
	"errors"
	"fmt"
	"testing"

	v1 "github.com/cloudogu/k8s-component-lib/api/v1"
	doguv2 "github.com/cloudogu/k8s-dogu-lib/v2/api/v2"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

type systemInfoDoguLister struct {
	dogus []doguv2.Dogu
	err   error
}

func (l systemInfoDoguLister) List(context.Context, metav1.ListOptions) (*doguv2.DoguList, error) {
	return &doguv2.DoguList{Items: l.dogus}, l.err
}

func newTestMultinodeSystemInfoProvider(configMaps configMaps, pvc pvcClient, namespace string, components componentLister) *MultinodeSystemInfoProvider {
	return NewMultinodeSystemInfoProvider(configMaps, pvc, namespace, components, systemInfoDoguLister{})
}

func TestMultinodeSystemInfoProvider(t *testing.T) {
	t.Run("isMultinode() always returns true", func(t *testing.T) {
		provider := newTestMultinodeSystemInfoProvider(nil, nil, "", nil)
		assert.True(t, provider.isMultinode())
	})

	t.Run("getComponents()", func(t *testing.T) {
		t.Run("can find components", func(t *testing.T) {
			lister := newMockComponentLister(t)
			lister.EXPECT().List(mock.Anything, mock.Anything).Return(&v1.ComponentList{
				Items: []v1.Component{
					{
						Spec:   v1.ComponentSpec{Name: "c1", Version: "v1"},
						Status: v1.ComponentStatus{InstalledVersion: "v1"},
					},
					{
						Spec:   v1.ComponentSpec{Name: "c2", Version: "v2"},
						Status: v1.ComponentStatus{InstalledVersion: "v2"},
					},
				},
			}, nil)
			provider := newTestMultinodeSystemInfoProvider(nil, nil, "", lister)

			expectedComponents := []component{
				{Name: "c1", Version: "v1"},
				{Name: "c2", Version: "v2"},
			}
			components, err := provider.getComponents(context.Background())
			assert.NoError(t, err)

			assert.Equal(t, expectedComponents, components)
		})

		t.Run("fail on component list", func(t *testing.T) {
			lister := newMockComponentLister(t)
			lister.EXPECT().List(mock.Anything, mock.Anything).Return(nil, fmt.Errorf("testerror"))
			provider := newTestMultinodeSystemInfoProvider(nil, nil, "", lister)

			components, err := provider.getComponents(context.Background())
			assert.Error(t, err)
			assert.Nil(t, components)
		})

		t.Run("skips ces exporter component", func(t *testing.T) {
			lister := newMockComponentLister(t)
			lister.EXPECT().List(mock.Anything, mock.Anything).Return(&v1.ComponentList{
				Items: []v1.Component{
					{
						Spec:   v1.ComponentSpec{Name: "c1", Version: "v1"},
						Status: v1.ComponentStatus{InstalledVersion: "v1"},
					},
					{
						Spec: v1.ComponentSpec{Name: "ces-exporter", Version: "v2"},
					},
				},
			}, nil)
			provider := newTestMultinodeSystemInfoProvider(nil, nil, "", lister)

			expectedComponents := []component{
				{Name: "c1", Version: "v1"},
			}
			components, err := provider.getComponents(context.Background())
			assert.NoError(t, err)

			assert.Equal(t, expectedComponents, components)
		})
	})

	t.Run("getDogus()", func(t *testing.T) {
		t.Run("reports a failed Dogu CR list before reading the registry", func(t *testing.T) {
			listErr := errors.New("Dogu list forbidden")
			configMaps := newMockConfigMaps(t)
			provider := NewMultinodeSystemInfoProvider(configMaps, nil, "namespace", nil, systemInfoDoguLister{err: listErr})

			dogus, err := provider.getDogus(t.Context())

			require.ErrorIs(t, err, listErr)
			require.ErrorContains(t, err, "list Dogu resources for system information")
			require.Nil(t, dogus)
		})

		t.Run("collects V2 dogus and skips V3 dogus before reading descriptors or volumes", func(t *testing.T) {
			cm := newMockConfigMaps(t)
			cm.EXPECT().List(mock.Anything, mock.Anything).Return(&corev1.ConfigMapList{
				Items: []corev1.ConfigMap{
					{ObjectMeta: metav1.ObjectMeta{
						Labels: map[string]string{
							"dogu.name": "mydogu",
						},
					}, Immutable: nil, Data: map[string]string{
						"current": "1.0.0-1",
					}, BinaryData: nil},
					{ObjectMeta: metav1.ObjectMeta{Labels: map[string]string{"dogu.name": "modern"}}, Data: map[string]string{"current": "2.0.0"}},
				},
			}, nil)
			cm.EXPECT().Get(mock.Anything, "dogu-spec-mydogu", mock.Anything).Return(&corev1.ConfigMap{
				Data: map[string]string{
					"1.0.0-1": "{\n  \"Name\": \"official/mydogu\",\n  \"Version\": \"1.0.0-1\"\n}",
				},
			}, nil)
			pvc := newMockPvcClient(t)
			pvc.EXPECT().Get(mock.Anything, "mydogu", mock.Anything).Return(&corev1.PersistentVolumeClaim{
				Status: corev1.PersistentVolumeClaimStatus{
					Capacity: map[corev1.ResourceName]resource.Quantity{
						"storage": resource.MustParse("1Gi"),
					},
				},
			}, nil)
			lister := systemInfoDoguLister{dogus: []doguv2.Dogu{
				{ObjectMeta: metav1.ObjectMeta{Name: "mydogu"}},
				{ObjectMeta: metav1.ObjectMeta{Name: "modern", Annotations: map[string]string{"k8s.cloudogu.com/v3beta1-doguApiVersion": "v3"}}},
			}}
			provider := NewMultinodeSystemInfoProvider(cm, pvc, "namespace", nil, lister)
			expectedDogus := []dogu{
				{Name: "official/mydogu", Version: "1.0.0-1", Volume: volume{SizeInBytes: 1073741824}},
			}
			dogus, err := provider.getDogus(context.Background())
			assert.NoError(t, err)

			assert.Equal(t, expectedDogus, dogus)
		})

		t.Run("fail on dogu list", func(t *testing.T) {
			cm := newMockConfigMaps(t)
			cm.EXPECT().List(mock.Anything, mock.Anything).Return(nil, fmt.Errorf("testerror"))
			provider := newTestMultinodeSystemInfoProvider(cm, nil, "", nil)

			components, err := provider.getDogus(context.Background())
			assert.Error(t, err)
			assert.Nil(t, components)
		})

		t.Run("fail on get dogu-descriptor", func(t *testing.T) {
			cm := newMockConfigMaps(t)
			cm.EXPECT().List(mock.Anything, mock.Anything).Return(&corev1.ConfigMapList{
				Items: []corev1.ConfigMap{
					{ObjectMeta: metav1.ObjectMeta{
						Labels: map[string]string{
							"dogu.name": "mydogu",
						},
					}, Immutable: nil, Data: map[string]string{
						"current": "1.0.0-1",
					}, BinaryData: nil},
				},
			}, nil)
			cm.EXPECT().Get(mock.Anything, "dogu-spec-mydogu", mock.Anything).Return(nil, assert.AnError)

			provider := newTestMultinodeSystemInfoProvider(cm, nil, "namespace", nil)

			_, err := provider.getDogus(context.Background())
			require.Error(t, err)

			assert.ErrorContains(t, err, "failed to get dogu descriptor for dogu mydogu: failed to get dogu descriptor config map for dogu \"mydogu\": assert.AnError")
		})

		t.Run("fail on get volume size - no error => volume size zero", func(t *testing.T) {
			cm := newMockConfigMaps(t)
			cm.EXPECT().List(mock.Anything, mock.Anything).Return(&corev1.ConfigMapList{
				Items: []corev1.ConfigMap{
					{ObjectMeta: metav1.ObjectMeta{
						Labels: map[string]string{
							"dogu.name": "mydogu",
						},
					}, Immutable: nil, Data: map[string]string{
						"current": "1.0.0-1",
					}, BinaryData: nil},
				},
			}, nil)
			cm.EXPECT().Get(mock.Anything, "dogu-spec-mydogu", mock.Anything).Return(&corev1.ConfigMap{
				Data: map[string]string{
					"1.0.0-1": "{\n  \"Name\": \"official/mydogu\",\n  \"Version\": \"1.0.0-1\"\n}",
				},
			}, nil)
			pvc := newMockPvcClient(t)
			pvc.EXPECT().Get(mock.Anything, "mydogu", mock.Anything).Return(nil, fmt.Errorf(""))
			provider := newTestMultinodeSystemInfoProvider(cm, pvc, "", nil)

			dogus, err := provider.getDogus(context.Background())
			assert.NoError(t, err)
			expectedDogus := []dogu{
				{Name: "official/mydogu", Version: "1.0.0-1", Volume: volume{SizeInBytes: 0}},
			}

			assert.Equal(t, expectedDogus, dogus)
		})

	})

	t.Run("getFqdn()", func(t *testing.T) {
		t.Run("can get fqdn from configmap", func(t *testing.T) {
			cm := newMockConfigMaps(t)
			cm.EXPECT().List(mock.Anything, mock.Anything).Return(&corev1.ConfigMapList{
				Items: []corev1.ConfigMap{
					{Data: map[string]string{
						"config.yaml": "fqdn: fqdn",
					}},
				},
			}, nil)
			provider := newTestMultinodeSystemInfoProvider(cm, nil, "", nil)
			fqdn, err := provider.getFqdn(context.Background())
			assert.NoError(t, err)
			assert.Equal(t, "fqdn", fqdn)
		})

		t.Run("fail on get global config repo", func(t *testing.T) {
			cm := newMockConfigMaps(t)
			cm.EXPECT().List(mock.Anything, mock.Anything).Return(nil, fmt.Errorf("testerror"))
			provider := newTestMultinodeSystemInfoProvider(cm, nil, "", nil)
			_, err := provider.getFqdn(context.Background())
			assert.Error(t, err)
			assert.Equal(
				t,
				"failed to get global config: could not get global config: unable to get data 'global-config' from cluster: unable to list config-map from cluster: testerror",
				err.Error(),
			)
		})

		t.Run("fail on get global config key for fqdn", func(t *testing.T) {
			cm := newMockConfigMaps(t)
			cm.EXPECT().List(mock.Anything, mock.Anything).Return(&corev1.ConfigMapList{
				Items: []corev1.ConfigMap{
					{Data: map[string]string{
						"config.yaml": "{}",
					}},
				},
			}, nil)
			provider := newTestMultinodeSystemInfoProvider(cm, nil, "", nil)
			_, err := provider.getFqdn(context.Background())
			assert.Error(t, err)
			assert.Equal(
				t,
				"critical error: no fqdn is configured in registry",
				err.Error(),
			)
		})
	})
}
