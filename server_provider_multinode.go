package main

import (
	"context"
	"fmt"
	"log/slog"
	"net/http"

	apiv2 "github.com/cloudogu/ces-exporter/api/v2"
	"github.com/cloudogu/ces-exporter/configuration"
	"github.com/cloudogu/ces-exporter/core"
	"github.com/cloudogu/ces-exporter/discovery"
	"github.com/cloudogu/ces-exporter/export"
	"github.com/cloudogu/ces-exporter/maintenance"
	"github.com/cloudogu/ces-exporter/systeminfo"
	componentv1 "github.com/cloudogu/k8s-component-lib/api/v1"
	componentEcoClient "github.com/cloudogu/k8s-component-lib/client"
	doguv2 "github.com/cloudogu/k8s-dogu-lib/v2/client"
	doguv3 "github.com/cloudogu/k8s-dogu-lib/v3/api/v3beta1"
	libdogu "github.com/cloudogu/k8s-registry-lib/dogu"
	"github.com/cloudogu/k8s-registry-lib/repository"
	serviceaccountv2 "github.com/cloudogu/k8s-serviceaccount-lib/v2/api/v2"
	appsv1 "k8s.io/api/apps/v1"
	coreapi "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/kubernetes"
	corev1 "k8s.io/client-go/kubernetes/typed/core/v1"
	"k8s.io/client-go/rest"
	ctrl "sigs.k8s.io/controller-runtime"
	rclient "sigs.k8s.io/controller-runtime/pkg/client"
)

// multinodeControllerProvider holds the clients, optional admission server,
// its Pod replacement operation, and the v2 API for a Multinode exporter.
type multinodeControllerProvider struct {
	componentClient ecosystemComponentClient
	doguClient      *doguv2.EcoSystemV2Client
	client          kubernetesClient
	config          *core.Configuration
	bclient         *core.BackupScheduleRuntimeClient
	rtclient        rclient.Client
	exportWebhook   *http.Server
	podRestarter    *export.PodRestarter
	v2Controller    *apiv2.Controller
	exportProvider  *export.MultinodeExportModeProvider
}

// newMultinodeControllerProvider creates the cluster clients for the existing
// controllers and shares one Discovery between the v2 API, the optional
// webhook and the Pod restarter. Setup errors abort startup.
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

	doguClient, err := doguv2.NewForConfig(clusterConfig)
	if err != nil {
		return nil, fmt.Errorf("failed to create dogu client: %w", err)
	}

	cl, err := kubernetes.NewForConfig(clusterConfig)
	if err != nil {
		return nil, fmt.Errorf("failed to create k8s client: %w", err)
	}

	provider := &multinodeControllerProvider{
		componentClient: componentClient,
		doguClient:      doguClient,
		client:          cl,
		config:          &config,
		bclient:         bclient,
		rtclient:        rtclient,
	}
	if err := provider.configureMigration(clusterConfig); err != nil {
		return nil, err
	}
	return provider, nil
}

// configureMigration shares the migration resource client across the APIs,
// the optional webhook and the Pod restarter.
func (m *multinodeControllerProvider) configureMigration(clusterConfig *rest.Config) error {
	scheme := runtime.NewScheme()
	schemeBuilder := runtime.NewSchemeBuilder(
		doguv3.AddToScheme, componentv1.AddToScheme, serviceaccountv2.AddToScheme,
		appsv1.AddToScheme, coreapi.AddToScheme,
	)
	if err := schemeBuilder.AddToScheme(scheme); err != nil {
		return fmt.Errorf("register migration resource types: %w", err)
	}

	resources, err := rclient.New(clusterConfig, rclient.Options{Scheme: scheme})
	if err != nil {
		return fmt.Errorf("create migration resource client: %w", err)
	}

	namespace := m.config.Namespace
	discover := discovery.New(resources)
	versions := libdogu.NewDoguVersionRegistry(m.client.CoreV1().ConfigMaps(namespace))
	// Both API generations share the readiness check and the endpoint switch.
	modeCheck := export.NewModeCheck(namespace, discover, resources)
	endpoints := export.NewEndpointSwitch(namespace, resources)
	ownerConfiguration := configuration.NewOwnerConfigurationReader(namespace, resources)
	m.v2Controller = apiv2.NewController(namespace, discover, versions, modeCheck, endpoints, ownerConfiguration)
	m.exportProvider = export.NewMultinodeExportModeProvider(namespace, discover, resources, modeCheck, endpoints)

	m.exportWebhook, err = newExportWebhook(*m.config, m.client, discover)
	if err != nil {
		return err
	}
	if m.exportWebhook != nil {
		m.podRestarter = export.NewPodRestarter(namespace, discover, m.client.CoreV1().Pods(namespace))
	}
	return nil
}

// createControllers builds the Multinode API controllers and starts the export
// schedule when configured and the webhook is enabled.
func (m *multinodeControllerProvider) createControllers(_ context.Context) (*systeminfo.Controller, *configuration.Controller, *maintenance.Controller, *export.Controller) {
	configMaps := m.client.CoreV1().ConfigMaps(m.config.Namespace)
	secrets := m.client.CoreV1().Secrets(m.config.Namespace)
	globalConfigRepo := repository.NewGlobalConfigRepository(configMaps)
	sensitiveRepo := repository.NewSensitiveDoguConfigRepository(secrets)
	doguRepo := repository.NewDoguConfigRepository(configMaps)
	doguVersionReg := libdogu.NewDoguVersionRegistry(configMaps)

	systemInfoProvider := systeminfo.NewMultinodeSystemInfoProvider(
		configMaps,
		m.client.CoreV1().PersistentVolumeClaims(m.config.Namespace),
		m.config.Namespace,
		m.componentClient.Components(m.config.Namespace),
		m.doguClient.Dogus(m.config.Namespace),
	)
	systemInfoController := systeminfo.NewController(systemInfoProvider)

	exportModeController := export.NewController(m.exportProvider)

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

	return systemInfoController, configController, maintenanceModeController, exportModeController
}

// registerV2Routes serves the second API generation. Only Multinode sources
// offer it; Classic sources answer its routes with 404.
func (m *multinodeControllerProvider) registerV2Routes(mux *http.ServeMux, auth func(http.HandlerFunc) http.HandlerFunc) {
	m.v2Controller.Register(mux, auth)
}

// startCronJob runs the configured export schedule when the webhook is enabled.
func (m *multinodeControllerProvider) startCronJob(configMaps corev1.ConfigMapInterface) {
	if m.exportWebhook == nil || m.config.CronExp == "" {
		return
	}
	cj := export.NewCronJob(m.config.CronExp, configMaps, m.config.Namespace, m.config.VerboseCron, m.podRestarter)
	err := cj.Run()

	if err != nil {
		slog.Error(fmt.Sprintf("failed to start cronjob: %s", err.Error()))
	}
}
