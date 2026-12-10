package commandrouter_test

import (
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap"

	"github.com/feral-file/ffos-user/components/feral-controld/autoupdate"
	"github.com/feral-file/ffos-user/components/feral-controld/commandrouter"
	"github.com/feral-file/ffos-user/components/feral-controld/commands"
)

func TestHandler_AutoUpdateGetAndSet(t *testing.T) {
	ts := setup(t)
	defer ts.teardown()

	store, err := autoupdate.Open(filepath.Join(t.TempDir(), "auto-update"))
	require.NoError(t, err)
	commandrouter.SetAutoUpdate(ts.handler, store, zap.NewNop())

	res, err := ts.handler.Process(ts.ctx, commands.Command{Type: commands.CMD_GET_AUTO_UPDATE})
	require.NoError(t, err)
	assert.Equal(t, map[string]interface{}{"ok": true, "autoUpdate": true}, res)

	res, err = ts.handler.Process(ts.ctx, commands.Command{
		Type:      commands.CMD_SET_AUTO_UPDATE,
		Arguments: map[string]interface{}{"autoUpdate": false},
	})
	require.NoError(t, err)
	assert.Equal(t, map[string]interface{}{"ok": true, "autoUpdate": false}, res)

	src, ok := commandrouter.AutoUpdateSource(ts.handler)
	require.True(t, ok)
	got := src()
	require.NotNil(t, got)
	assert.False(t, *got)

	// Invalid payload rejected.
	res, err = ts.handler.Process(ts.ctx, commands.Command{
		Type:      commands.CMD_SET_AUTO_UPDATE,
		Arguments: map[string]interface{}{"autoUpdate": "false"},
	})
	require.NoError(t, err)
	assert.Equal(t, map[string]interface{}{"ok": false, "error": "invalidRequest"}, res)
}
