package main

import (
	"bytes"
	"context"
	"fmt"
	"log/slog"
	"os"
	"testing"
	"testing/synctest"

	"github.com/cloudogu/ces-exporter/core"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"
	"go.etcd.io/etcd/client/v2"
)

func TestWriteAuthorizedKey(t *testing.T) {
	t.Run("print slog error if write function fails", func(t *testing.T) {
		var buf bytes.Buffer
		logger := slog.New(slog.NewTextHandler(&buf, nil))
		slog.SetDefault(logger)

		writeAuthorizedKey("", func(name string, data []byte, perm os.FileMode) error {
			return fmt.Errorf("testerror")
		})
		assert.Contains(t, buf.String(), "level=ERROR msg=\"Could not write changed ssh key to file: testerror")
	})

	t.Run("print slog info if write function succeeds", func(t *testing.T) {
		var buf bytes.Buffer
		logger := slog.New(slog.NewTextHandler(&buf, nil))
		slog.SetDefault(logger)

		writeAuthorizedKey("", func(name string, data []byte, perm os.FileMode) error {
			return nil
		})
		assert.Contains(t, buf.String(), "level=INFO msg=\"Successfully wrote new ssh key to authorized_keys file...")
	})
}

func TestUpdateApiKeysAndSshKey(t *testing.T) {
	t.Setenv(fqdnEnv, "fqdn")
	synctest.Test(t, func(t *testing.T) {
		confCtx := newMockWatchConfigurationContext(t)
		confCtx.EXPECT().Get(regKeyVolumeIncreaseFactor).Return("1.3", nil)
		readApiKey := make(chan struct{})
		confCtx.EXPECT().Get(regKeyApi).RunAndReturn(func(_ string) (string, error) {
			<-readApiKey
			return "oldval", nil
		}).Once()
		confCtx.EXPECT().Get(regKeySsh).Return("oldssh", nil).Once()
		var apiEvents, sshEvents chan *client.Response
		confCtx.EXPECT().Watch(mock.Anything, regKeyApi, false, mock.Anything).
			Run(func(_ context.Context, _ string, _ bool, events chan *client.Response) {
				apiEvents = events
			}).Once()
		confCtx.EXPECT().Watch(mock.Anything, regKeySsh, false, mock.Anything).
			Run(func(_ context.Context, _ string, _ bool, events chan *client.Response) {
				sshEvents = events
			}).Once()

		conf := core.Configuration{
			ApiKey:    "original",
			IsClassic: true,
		}
		provider, err := newClassicControllerProvider(&conf)
		require.NoError(t, err)

		provider.reg = confCtx
		var writtenKeys []string
		provider.write = func(name string, data []byte, _ os.FileMode) error {
			assert.Equal(t, authorizedKeys, name)
			writtenKeys = append(writtenKeys, string(data))
			return nil
		}

		provider.createControllers(t.Context())
		// Release the registry response after controller setup has read the configuration.
		close(readApiKey)
		synctest.Wait()
		defer close(apiEvents)
		defer close(sshEvents)
		require.Equal(t, "oldval", conf.ApiKey)
		require.Equal(t, []string{"oldssh"}, writtenKeys)

		apiEvents <- &client.Response{Node: &client.Node{Value: "newval"}}
		sshEvents <- &client.Response{Node: &client.Node{Value: "newssh"}}
		synctest.Wait()
		require.Equal(t, "newval", conf.ApiKey)
		require.Equal(t, []string{"oldssh", "newssh"}, writtenKeys)
	})
}

func Test_getVolumeIncreaseFactor(t *testing.T) {
	regMock := newMockWatchConfigurationContext(t)

	var mockedReturnValue string
	var mockedError error

	regMock.EXPECT().Get(regKeyVolumeIncreaseFactor).RunAndReturn(func(_ string) (string, error) {
		return mockedReturnValue, mockedError
	})

	tests := []struct {
		name                 string
		volumeIncreaseFactor string
		mErr                 error
		expected             float32
	}{
		{name: "30%", volumeIncreaseFactor: "1.3", expected: 1.3},
		{name: "110%", volumeIncreaseFactor: "2.1", expected: 2.1},
		{name: "50,55%", volumeIncreaseFactor: "1.555", expected: 1.555},
		{name: "invalid factor", volumeIncreaseFactor: "invalid", expected: defaultVolumeIncreaseFactor},
		{name: "registry error", mErr: assert.AnError, expected: defaultVolumeIncreaseFactor},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			mockedReturnValue = tt.volumeIncreaseFactor
			mockedError = tt.mErr

			actual := getVolumeIncreaseFactor(regMock)
			assert.Equal(t, tt.expected, actual)
		})
	}
}
