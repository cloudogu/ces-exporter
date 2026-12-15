package systeminfo

import (
	"context"
	"fmt"
	v1 "github.com/cloudogu/k8s-component-lib/api/v1"
	doguv2 "github.com/cloudogu/k8s-dogu-lib/v2/api/v2"
	dogucompat "github.com/cloudogu/k8s-dogu-lib/v3/api/v2"
	libdogu "github.com/cloudogu/k8s-registry-lib/dogu"
	"github.com/cloudogu/k8s-registry-lib/repository"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	corev1 "k8s.io/client-go/kubernetes/typed/core/v1"
	"log/slog"
)

const (
	cesExporterName = "ces-exporter"
)

type configMaps interface {
	corev1.ConfigMapInterface
}

type pvcClient interface {
	corev1.PersistentVolumeClaimInterface
}

type componentLister interface {
	List(ctx context.Context, opts metav1.ListOptions) (*v1.ComponentList, error)
}

type doguLister interface {
	List(ctx context.Context, opts metav1.ListOptions) (*doguv2.DoguList, error)
}

type MultinodeSystemInfoProvider struct {
	configMaps      configMaps
	pvc             pvcClient
	namespace       string
	componentLister componentLister
	doguLister      doguLister
}

func NewMultinodeSystemInfoProvider(configMaps configMaps, pvc pvcClient, namespace string, componentLister componentLister, doguLister doguLister) *MultinodeSystemInfoProvider {
	return &MultinodeSystemInfoProvider{
		configMaps:      configMaps,
		pvc:             pvc,
		namespace:       namespace,
		componentLister: componentLister,
		doguLister:      doguLister,
	}
}

func (m *MultinodeSystemInfoProvider) isMultinode() bool {
	return true
}

func (m *MultinodeSystemInfoProvider) getComponents(ctx context.Context) ([]component, error) {
	slog.Debug("collect components...")
	var components []component
	componentsList, err := m.componentLister.List(ctx, metav1.ListOptions{})
	if err != nil {
		return nil, fmt.Errorf("failed to get installed components: %w", err)
	}

	for _, c := range componentsList.Items {
		if c.Spec.Name == cesExporterName {
			// skip ces-exporter, otherwise the target instance tries to validate that the ces-exporter is installed
			continue
		}
		slog.Debug(fmt.Sprintf("found component %s in version %s installed", c.Spec.Name, c.Status.InstalledVersion))
		components = append(components, component{
			Name:    c.Spec.Name,
			Version: c.Status.InstalledVersion,
		})
	}

	return components, nil
}

func (m *MultinodeSystemInfoProvider) getDogus(ctx context.Context) ([]dogu, error) {
	slog.Debug("collect dogus from local dogu registry...")
	doguResources, err := m.doguLister.List(ctx, metav1.ListOptions{})
	if err != nil {
		return nil, fmt.Errorf("list Dogu resources for system information: %w", err)
	}
	nonV2Dogus := make(map[string]bool)
	for _, d := range doguResources.Items {
		view := dogucompat.Dogu{ObjectMeta: d.ObjectMeta}
		if !view.IsV2() {
			nonV2Dogus[d.Name] = true
		}
	}
	localDoguReg := libdogu.NewDoguVersionRegistry(m.configMaps)
	doguRepository := libdogu.NewLocalDoguDescriptorRepository(m.configMaps)

	var dogus []dogu
	localDogus, err := localDoguReg.GetCurrentOfAll(ctx)
	if err != nil {
		return nil, fmt.Errorf("failed to get installed dogus: %w", err)
	}

	for _, d := range localDogus {
		if nonV2Dogus[d.Name.String()] {
			continue
		}
		slog.Debug(fmt.Sprintf("found dogu %s in version %s in local dogu registry", d.Name.String(), d.Version.String()))

		doguDescriptor, err := doguRepository.Get(ctx, d)
		if err != nil {
			return nil, fmt.Errorf("failed to get dogu descriptor for dogu %s: %w", d.Name.String(), err)
		}

		var size int64
		pvc, err := m.pvc.Get(ctx, d.Name.String(), metav1.GetOptions{})
		if err != nil {
			slog.Debug(fmt.Sprintf("no pvc found for dogu %s so size is set to 0.", d.Name.String()))
		} else {
			size = pvc.Status.Capacity.Storage().Value()
		}

		dogus = append(dogus, dogu{
			Name:    doguDescriptor.Name,
			Version: d.Version.String(),
			Volume: volume{
				SizeInBytes: size,
			},
		})
	}

	return dogus, nil
}

func (m *MultinodeSystemInfoProvider) getFqdn(ctx context.Context) (string, error) {
	slog.Debug("get fqdn from global registry")
	globalConfigRepo := repository.NewGlobalConfigRepository(m.configMaps)

	globalConfig, err := globalConfigRepo.Get(ctx)
	if err != nil {
		return "", fmt.Errorf("failed to get global config: %w", err)
	}

	value, exists := globalConfig.Get(globalConfigKeyFqdn)
	if !exists {
		return "", fmt.Errorf("critical error: no fqdn is configured in registry")
	}

	slog.Debug(fmt.Sprintf("found fqdn %s", value))

	return value.String(), nil
}
