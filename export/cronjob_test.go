package export

import (
	"bytes"
	"context"
	"fmt"
	"log/slog"
	"testing"
	"testing/synctest"

	"github.com/adhocore/gronx/pkg/tasker"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/util/retry"
)

// TestInvalidCron verifies that Run rejects a malformed schedule.
func TestInvalidCron(t *testing.T) {
	t.Run("cron expression is invalid", func(t *testing.T) {
		expr := "invalid"
		cronjob := NewCronJob(expr, nil, "ecosystem", true, nil)

		err := cronjob.Run()
		require.Contains(t, err.Error(), "configured exporter cron expression 'invalid' is invalid")
	})
}

// TestCallCronJob verifies webhook export mode activation for one run.
func TestCallCronJob(t *testing.T) {
	const configMapName = "ces-exporter-webhook-config"
	const namespace = "ecosystem"

	t.Run("create the missing webhook ConfigMap", func(t *testing.T) {
		ctx := t.Context()
		configMaps := newMockConfigMaps(t)
		created := &corev1.ConfigMap{
			ObjectMeta: metav1.ObjectMeta{Name: configMapName, Namespace: namespace},
			Data:       map[string]string{"exportMode": "true"},
		}
		get := configMaps.EXPECT().Get(ctx, configMapName, metav1.GetOptions{}).
			Return(nil, apierrors.NewNotFound(schema.GroupResource{Resource: "configmaps"}, configMapName)).Once()
		create := configMaps.EXPECT().Create(ctx, created, metav1.CreateOptions{}).Return(created, nil).Once()
		mock.InOrder(get, create)

		cronjob := NewCronJob("* * * * *", configMaps, namespace, true, nil)
		code, err := cronjob.callCronJob(ctx)
		require.NoError(t, err)
		require.Zero(t, code)
	})

	t.Run("enable the existing webhook ConfigMap and preserve other entries", func(t *testing.T) {
		ctx := t.Context()
		configMaps := newMockConfigMaps(t)
		existing := &corev1.ConfigMap{
			ObjectMeta: metav1.ObjectMeta{Name: configMapName, Namespace: namespace, ResourceVersion: "1"},
			Data:       map[string]string{"exportMode": "false", "other": "keep"},
		}
		updated := existing.DeepCopy()
		updated.Data["exportMode"] = "true"
		get := configMaps.EXPECT().Get(ctx, configMapName, metav1.GetOptions{}).Return(existing, nil).Once()
		update := configMaps.EXPECT().Update(ctx, updated, metav1.UpdateOptions{}).Return(updated, nil).Once()
		mock.InOrder(get, update)

		cronjob := NewCronJob("* * * * *", configMaps, namespace, true, nil)
		code, err := cronjob.callCronJob(ctx)
		require.NoError(t, err)
		require.Zero(t, code)
	})

	t.Run("log a ConfigMap read failure without failing the schedule", func(t *testing.T) {
		var logs bytes.Buffer
		previousLogger := slog.Default()
		slog.SetDefault(slog.New(slog.NewTextHandler(&logs, nil)))
		t.Cleanup(func() { slog.SetDefault(previousLogger) })

		ctx := t.Context()
		configMaps := newMockConfigMaps(t)
		configMaps.EXPECT().Get(ctx, "ces-exporter-webhook-config", metav1.GetOptions{}).
			Return(nil, fmt.Errorf("test ConfigMap read error"))
		cronjob := NewCronJob("* * * * *", configMaps, namespace, true, nil)

		code, err := cronjob.callCronJob(ctx)
		require.NoError(t, err)
		require.Zero(t, code)
		require.Contains(t, logs.String(), "Error while enabling webhook export mode")
		require.Contains(t, logs.String(), "test ConfigMap read error")
	})
}

func TestEnableWebhookExportModeRetriesConcurrentChanges(t *testing.T) {
	const name = "ces-exporter-webhook-config"
	const namespace = "ecosystem"
	ctx := t.Context()
	resource := schema.GroupResource{Resource: "configmaps"}
	configMaps := newMockConfigMaps(t)
	created := &corev1.ConfigMap{
		ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: namespace},
		Data:       map[string]string{"exportMode": "true"},
	}
	existing := created.DeepCopy()
	existing.ResourceVersion = "1"
	existing.Data["exportMode"] = "false"
	updated := existing.DeepCopy()
	updated.Data["exportMode"] = "true"
	latest := updated.DeepCopy()
	latest.ResourceVersion = "2"

	mock.InOrder(
		configMaps.EXPECT().Get(ctx, name, metav1.GetOptions{}).
			Return(nil, apierrors.NewNotFound(resource, name)).Once(),
		configMaps.EXPECT().Create(ctx, created, metav1.CreateOptions{}).
			Return(nil, apierrors.NewAlreadyExists(resource, name)).Once(),
		configMaps.EXPECT().Get(ctx, name, metav1.GetOptions{}).Return(existing, nil).Once(),
		configMaps.EXPECT().Update(ctx, updated, metav1.UpdateOptions{}).
			Return(nil, apierrors.NewConflict(resource, name, fmt.Errorf("concurrent update"))).Once(),
		configMaps.EXPECT().Get(ctx, name, metav1.GetOptions{}).Return(latest, nil).Once(),
	)

	cronjob := NewCronJob("* * * * *", configMaps, namespace, true, nil)
	require.NoError(t, cronjob.enableWebhookExportMode(ctx))
}

func TestEnableWebhookExportModeReturnsLastConflict(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		const name = "ces-exporter-webhook-config"
		ctx := t.Context()
		configMaps := newMockConfigMaps(t)
		conflict := apierrors.NewConflict(schema.GroupResource{Resource: "configmaps"}, name, fmt.Errorf("concurrent update"))
		configMaps.EXPECT().Get(ctx, name, metav1.GetOptions{}).
			RunAndReturn(func(context.Context, string, metav1.GetOptions) (*corev1.ConfigMap, error) {
				return &corev1.ConfigMap{}, nil
			}).Times(retry.DefaultRetry.Steps)
		configMaps.EXPECT().Update(ctx, &corev1.ConfigMap{Data: map[string]string{"exportMode": "true"}}, metav1.UpdateOptions{}).
			Return(nil, conflict).Times(retry.DefaultRetry.Steps)

		cronjob := NewCronJob("* * * * *", configMaps, "ecosystem", false, nil)
		require.ErrorIs(t, cronjob.enableWebhookExportMode(ctx), conflict)
	})
}

// TestRunCronJob verifies that Run registers the configured schedule and that
// the scheduled task can leave an already enabled ConfigMap in place.
func TestRunCronJob(t *testing.T) {
	const expr = "* * * * *"
	const namespace = "ecosystem"
	ctx := t.Context()
	configMaps := newMockConfigMaps(t)
	configMaps.EXPECT().Get(ctx, "ces-exporter-webhook-config", metav1.GetOptions{}).
		Return(&corev1.ConfigMap{Data: map[string]string{"exportMode": "true"}}, nil).Once()

	cronjob := NewCronJob(expr, configMaps, namespace, true, nil)
	mockTasker := newMockTaskRunner(t)
	var scheduledTask tasker.TaskFunc
	mockTasker.EXPECT().Task(expr, mock.Anything).Run(func(_ string, task tasker.TaskFunc, _ ...bool) {
		scheduledTask = task
	}).Return(nil).Once()
	mockTasker.EXPECT().Run().Run(func() {
		require.NotNil(t, scheduledTask)
		code, err := scheduledTask(ctx)
		require.NoError(t, err)
		require.Zero(t, code)
	}).Once()
	cronjob.newTasker = func(tasker.Option) taskRunner {
		return mockTasker
	}

	require.NoError(t, cronjob.Run())
	mock.InOrder(mockTasker.EXPECT().Running().Return(true).Once(), mockTasker.EXPECT().Stop().Once())
	cronjob.Stop()
}
