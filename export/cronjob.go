package export

import (
	"context"
	"fmt"
	"log/slog"
	"time"

	"github.com/adhocore/gronx"
	"github.com/adhocore/gronx/pkg/tasker"
	"github.com/cloudogu/ces-exporter/internal/exportwebhook"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	typedcorev1 "k8s.io/client-go/kubernetes/typed/core/v1"
	"k8s.io/client-go/util/retry"
)

// configMaps stores the export mode in the webhook config map.
type configMaps interface {
	typedcorev1.ConfigMapInterface
}

// CronJob schedules activation of the Multinode webhook export mode.
type CronJob struct {
	namespace   string
	configMaps  configMaps
	restarter   *PodRestarter
	expr        string
	taskr       taskRunner
	verboseCron bool
	newTasker   newTaskerFunc
}

type taskRunner interface {
	Task(expr string, task tasker.TaskFunc, concurrent ...bool) *tasker.Tasker
	Run()
	Stop()
	Running() bool
}

type newTaskerFunc func(opt tasker.Option) taskRunner

// NewCronJob configures a job with a ConfigMap client scoped to namespace.
// A nil restarter allows mode updates without Pod replacement when the webhook is disabled.
// Run validates the cron expression and starts the schedule.
func NewCronJob(expr string, configMaps configMaps, namespace string, verboseCron bool, restarter *PodRestarter) *CronJob {
	return &CronJob{
		namespace:   namespace,
		configMaps:  configMaps,
		restarter:   restarter,
		expr:        expr,
		verboseCron: verboseCron,
		newTasker: func(opt tasker.Option) taskRunner {
			return tasker.New(opt)
		},
	}
}

func (cj *CronJob) Run() error {
	if !gronx.IsValid(cj.expr) {
		return fmt.Errorf("configured exporter cron expression '%s' is invalid", cj.expr)
	}
	cj.taskr = cj.newTasker(tasker.Option{
		Verbose: cj.verboseCron,
	})

	cj.taskr.Task(cj.expr, func(ctx context.Context) (int, error) {
		return cj.callCronJob(ctx)
	})

	cj.taskr.Run()

	return nil
}

func (cj *CronJob) Stop() {
	if cj.taskr != nil && cj.taskr.Running() {
		cj.taskr.Stop()
	}
}

// callCronJob enables webhook export mode, then replaces discovered Pods when
// configured. It logs failures without returning a scheduler error.
func (cj *CronJob) callCronJob(ctx context.Context) (int, error) {
	slog.Info("start export mode cronjob due to timetable ")
	if err := cj.enableWebhookExportMode(ctx); err != nil {
		slog.Error("Error while enabling webhook export mode", "name", exportwebhook.ModeConfigMapName, "err", err)
		return 0, nil
	}
	if cj.restarter != nil {
		if err := cj.restarter.restart(ctx); err != nil {
			slog.ErrorContext(ctx, "Error while replacing export Pods", "namespace", cj.namespace, "err", err)
			return 0, nil
		}
	}

	// the cron job does not fail. All errors will be logged
	slog.Info("export mode cron job finished")
	return 0, nil
}

// enableWebhookExportMode creates the webhook ConfigMap or sets its exportMode
// entry to "true", preserving all other data. It returns API errors after
// retrying concurrent creates or updates against the latest ConfigMap.
func (cj *CronJob) enableWebhookExportMode(ctx context.Context) error {
	backoff := retry.DefaultRetry
	var err error
	for backoff.Steps > 0 {
		err = cj.setWebhookExportMode(ctx)
		if !apierrors.IsAlreadyExists(err) && !apierrors.IsConflict(err) {
			return err
		}
		if backoff.Steps == 1 {
			break
		}
		time.Sleep(backoff.Step())
	}
	return err
}

func (cj *CronJob) setWebhookExportMode(ctx context.Context) error {
	configMap, err := cj.configMaps.Get(ctx, exportwebhook.ModeConfigMapName, metav1.GetOptions{})
	if apierrors.IsNotFound(err) {
		_, err = cj.configMaps.Create(ctx, &corev1.ConfigMap{
			ObjectMeta: metav1.ObjectMeta{Name: exportwebhook.ModeConfigMapName, Namespace: cj.namespace},
			Data:       map[string]string{exportwebhook.ExportModeDataKey: "true"},
		}, metav1.CreateOptions{})
		return err
	}
	if err != nil {
		return err
	}
	if configMap.Data == nil {
		configMap.Data = make(map[string]string)
	}
	if configMap.Data[exportwebhook.ExportModeDataKey] == "true" {
		return nil
	}
	configMap.Data[exportwebhook.ExportModeDataKey] = "true"
	_, err = cj.configMaps.Update(ctx, configMap, metav1.UpdateOptions{})
	return err
}
