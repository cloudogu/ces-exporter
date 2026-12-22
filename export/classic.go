package export

import (
	"context"
	"fmt"
	"log/slog"
	"path"
	"strings"

	"github.com/cloudogu/ces-exporter/core"
	"github.com/cloudogu/ces-exporter/etcd"
	"github.com/moby/moby/client"
)

const (
	dockerClientGetErrFmt = "failed to get docker client: %w"
)

type execClient interface {
	GetAllDogus() ([]string, error)
	ContainerList(ctx context.Context, options client.ContainerListOptions) (client.ContainerListResult, error)
	ContainerInspect(ctx context.Context, containerID string) (client.ContainerInspectResult, error)
}

type ExecClient struct{}

type ClassicExportModeProvider struct {
	currentExportDogu string
	execClient        execClient
	config            core.Configuration
}

func NewClassicExportModeProvider(conf core.Configuration) *ClassicExportModeProvider {
	return &ClassicExportModeProvider{config: conf, execClient: &ExecClient{}}
}

// GetExportDogu gets the dogu.name currently set in the ces-exporter-dogu-exporter service
func (c *ClassicExportModeProvider) GetExportDogu(_ context.Context) (*doguExport, error) {
	dogu, err := c.checkDogu(c.currentExportDogu)
	if err != nil {
		return nil, err
	}

	dE := &doguExport{
		Dogu:         dogu,
		VolumePath:   createVolumePath(dogu),
		ExporterPort: c.config.ClassicExportPort,
	}
	return dE, nil
}

// SetExportDogu sets the given dogu as dogu.name in the ces-exporter-dogu-exporter service
func (c *ClassicExportModeProvider) SetExportDogu(_ context.Context, doguName string) (*doguExport, error) {
	dogu, err := c.checkDogu(doguName)
	if err != nil {
		return nil, err
	}
	c.currentExportDogu = dogu

	dE := &doguExport{
		Dogu:         dogu,
		VolumePath:   createVolumePath(dogu),
		ExporterPort: c.config.ClassicExportPort,
	}
	return dE, nil
}

// GetExportMode ignores excluded dogus, they only apply to Multinode discovery.
func (c *ClassicExportModeProvider) GetExportMode(ctx context.Context, _ []string) (*exportModeStatus, error) {
	// Get all dogus
	dogus, err := c.execClient.GetAllDogus()
	if err != nil {
		return nil, err
	}

	// Filter dogus that are installed but not started - nether healthy nor unhealthy
	var dockercontainers = make(map[string]bool)
	containers, err := c.execClient.ContainerList(ctx, client.ContainerListOptions{})
	if err != nil {
		return nil, err
	}
	for _, con := range containers.Items {
		containername := strings.Split(strings.Join(con.Names, ","), "/")[1]
		dockercontainers[containername] = true
	}

	healthy := true
	for _, dogu := range dogus {
		_, ok := dockercontainers[dogu]
		if !ok {
			slog.Info(fmt.Sprintf("skipping %s because it is not running", dogu))
			continue
		}

		cj, err := c.execClient.ContainerInspect(ctx, dogu)
		if err != nil {
			slog.Error("error getting container json", "err", err)
			healthy = false
			break
		}

		slog.Info(fmt.Sprintf("%s: %s", dogu, cj.Container.State.Health.Status))
		if cj.Container.State.Health.Status != "healthy" {
			healthy = false
			// break on first unhealthy dogu
			slog.Warn(fmt.Sprintf("dogu %s is %s", dogu, cj.Container.State.Health.Status))
			break
		}
	}
	// since we did not step out until now - the global export-mode-status is true
	return &exportModeStatus{IsActive: healthy}, nil

}

func (c *ClassicExportModeProvider) checkDogu(dogu string) (string, error) {
	dogus, err := c.execClient.GetAllDogus()
	if err != nil {
		return "", fmt.Errorf("failed to get dogu list: %w", err)
	}
	found := false
	for _, d := range dogus {
		if d == dogu {
			found = true
			break
		}
	}
	if !found {
		return "", fmt.Errorf("can not get dogu %s", dogu)
	}
	return dogu, nil
}

func createVolumePath(doguName string) string {
	return path.Join(dataVolumePath, doguName, dataVolumeSubDir)
}

func (e *ExecClient) GetAllDogus() ([]string, error) {
	return etcd.GetAllDogus()
}

func (e *ExecClient) ContainerList(ctx context.Context, options client.ContainerListOptions) (client.ContainerListResult, error) {
	// Get Docker client
	docker, err := client.New(client.FromEnv)
	if err != nil {
		return client.ContainerListResult{}, fmt.Errorf(dockerClientGetErrFmt, err)
	}
	return docker.ContainerList(ctx, options)
}

func (e *ExecClient) ContainerInspect(ctx context.Context, containerID string) (client.ContainerInspectResult, error) {
	// Get Docker client
	docker, err := client.New(client.FromEnv)
	if err != nil {
		return client.ContainerInspectResult{}, fmt.Errorf(dockerClientGetErrFmt, err)
	}
	return docker.ContainerInspect(ctx, containerID, client.ContainerInspectOptions{})
}
