package main

import (
	"context"
	"fmt"
	"log/slog"
	"net/http"

	"github.com/cloudogu/ces-exporter/configuration"
	"github.com/cloudogu/ces-exporter/core"
	"github.com/cloudogu/ces-exporter/discovery"
	"github.com/cloudogu/ces-exporter/export"
	"github.com/cloudogu/ces-exporter/maintenance"
	"github.com/cloudogu/ces-exporter/systeminfo"
	componentEcoClient "github.com/cloudogu/k8s-component-lib/client"
	ecoSystemV2 "github.com/cloudogu/k8s-dogu-lib/v2/client"
	ecoSystemV3 "github.com/cloudogu/k8s-dogu-lib/v3/client"
	libdogu "github.com/cloudogu/k8s-registry-lib/dogu"
	"github.com/cloudogu/k8s-registry-lib/repository"
	"k8s.io/client-go/kubernetes"
	corev1 "k8s.io/client-go/kubernetes/typed/core/v1"
	ctrl "sigs.k8s.io/controller-runtime"
	rclient "sigs.k8s.io/controller-runtime/pkg/client"
)

// multinodeControllerProvider holds the clients and Discovery for a Multinode
// exporter, plus its optional admission server and Pod replacement operation.
type multinodeControllerProvider struct {
	componentClient ecosystemComponentClient
	doguClient      ecosystemDogusClient
	client          kubernetesClient
	config          *core.Configuration
	bclient         *core.BackupScheduleRuntimeClient
	rtclient        rclient.Client
	discovery       discovery.Discovery
	exportWebhook   *http.Server
	podRestarter    *export.PodRestarter
}

// newMultinodeControllerProvider creates the cluster clients and shares one
// Discovery between the v2 API, the optional webhook, and the Pod restarter.
// Setup errors abort startup.
func newMultinodeControllerProvider(config core.Configuration) (*multinodeControllerProvider, error) {
	clusterConfig, err := ctrl.GetConfig()
	if err != nil {
		return nil, fmt.Errorf("failed to get k8s cluster config: %w", err)
	}

	rtclient, err := rclient.New(clusterConfig, rclient.Options{})
	if err != nil {
		return nil, fmt.Errorf("error creating client for the multinode controller: %w", err)
	}

	bclient := core.NewBackupScheduleRuntimeClient(rtclient, config.Namespace)

	componentClient, err := componentEcoClient.NewForConfig(clusterConfig)
	if err != nil {
		return nil, fmt.Errorf("failed to create component client: %w", err)
	}

	doguClient, err := ecoSystemV2.NewForConfig(clusterConfig)
	if err != nil {
		return nil, fmt.Errorf("failed to create dogu client: %w", err)
	}

	cl, err := kubernetes.NewForConfig(clusterConfig)
	if err != nil {
		return nil, fmt.Errorf("failed to create k8s client: %w", err)
	}
	migrationDogus, err := ecoSystemV3.NewForConfig(clusterConfig)
	if err != nil {
		return nil, fmt.Errorf("create migration Discovery Dogu client: %w", err)
	}
	discover := discovery.New(cl, migrationDogus, componentClient)

	var webhook *http.Server
	var podRestarter *export.PodRestarter
	if config.ExportWebhook.CertDir != "" {
		webhook, err = newExportWebhook(config, cl, discover)
		if err != nil {
			return nil, err
		}
		podRestarter = export.NewPodRestarter(config.Namespace, discover, cl.CoreV1().Pods(config.Namespace))
	}

	return &multinodeControllerProvider{
		componentClient: componentClient,
		doguClient:      doguClient,
		client:          cl,
		config:          &config,
		bclient:         bclient,
		rtclient:        rtclient,
		discovery:       discover,
		exportWebhook:   webhook,
		podRestarter:    podRestarter,
	}, nil
}

// createControllers builds the Multinode API controllers, supplies the v2
// export mode provider with Discovery and namespaced Pod and Service clients, and starts
// the configured export schedule with a ConfigMap client.
func (m *multinodeControllerProvider) createControllers(_ context.Context) (*systeminfo.Controller, *configuration.Controller, *maintenance.Controller, *export.Controller, *export.ControllerV2) {
	configMaps := m.client.CoreV1().ConfigMaps(m.config.Namespace)
	secrets := m.client.CoreV1().Secrets(m.config.Namespace)
	globalConfigRepo := repository.NewGlobalConfigRepository(configMaps)
	sensitiveRepo := repository.NewSensitiveDoguConfigRepository(secrets)
	doguRepo := repository.NewDoguConfigRepository(configMaps)
	doguVersionReg := libdogu.NewDoguVersionRegistry(configMaps)
	services := m.client.CoreV1().Services(m.config.Namespace)
	dogus := m.doguClient.Dogus(m.config.Namespace)

	systemInfoProvider := systeminfo.NewMultinodeSystemInfoProvider(
		configMaps,
		m.client.CoreV1().PersistentVolumeClaims(m.config.Namespace),
		m.config.Namespace,
		m.componentClient.Components(m.config.Namespace),
	)
	systemInfoController := systeminfo.NewController(systemInfoProvider)

	exportModeProvider := export.NewMultinodeExportModeProvider(m.config.Namespace, configMaps, dogus, services)
	exportModeController := export.NewController(exportModeProvider)

	exportModeProviderV2 := export.NewMultinodeExportModeProviderV2(m.config.Namespace, m.discovery, m.client.CoreV1().Pods(m.config.Namespace), services)
	exportModeControllerV2 := export.NewControllerV2(exportModeProviderV2)

	// start cron job for setting export mode. See env variable "EXPORT_CRON" for timetable
	go m.startCronJob(configMaps)

	configurationProvider := configuration.NewMultinodeConfigurationProvider(
		m.config.Namespace,
		sensitiveRepo,
		doguRepo,
		globalConfigRepo,
		doguVersionReg,
		m.bclient,
		secrets,
	)
	configController := configuration.NewController(configurationProvider)

	maintenanceModeAdapter := repository.NewMaintenanceModeAdapter("ces-exporter", m.rtclient, m.config.Namespace)
	maintenanceModeProvider := maintenance.NewMultinodeProvider(maintenanceModeAdapter)
	maintenanceModeController := maintenance.NewController(maintenanceModeProvider)

	return systemInfoController, configController, maintenanceModeController, exportModeController, exportModeControllerV2
}

// startCronJob runs the configured export schedule with the namespaced ConfigMap
// client and optional Pod restarter. It logs any scheduling error.
func (m *multinodeControllerProvider) startCronJob(configMaps corev1.ConfigMapInterface) {
	if m.config.CronExp == "" {
		return
	}
	cj := export.NewCronJob(m.config.CronExp, configMaps, m.config.Namespace, m.config.VerboseCron, m.podRestarter)
	err := cj.Run()

	if err != nil {
		slog.Error(fmt.Sprintf("failed to start cronjob: %s", err.Error()))
	}
}
