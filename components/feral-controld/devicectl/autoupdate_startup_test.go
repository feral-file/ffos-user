package devicectl

import (
	"context"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/feral-file/ffos-user/components/feral-controld/otagate"
)

func TestStartupOTAGate_RespectsAutoUpdateDisabledWhileManualUpdateStillRuns(t *testing.T) {
	gate := &fakeStartupGate{results: []otagate.Result{otagate.ResultNoUpdateNeeded}}
	e := startupGateExecutor(t, true, gate)

	cfg := newBlockingGateConfig()
	e.otaGate = otagate.New(otagate.Deps{
		Config: cfg,
		Logger: e.logger,
	})

	var enabled atomic.Bool
	enabled.Store(false)
	SetAutoUpdateEnabled(e, enabled.Load)

	// Automatic updates OFF: startup OTA gate must not run and must not latch.
	e.MaybeRunStartupOTAGateOnOnline(context.Background())
	assert.Zero(t, gate.calls(), "startup OTA gate must skip when automatic updates are disabled")
	assert.False(t, e.startupOTAGateDone.Load())

	// Manual updateToLatest must still run even while automatic updates are OFF.
	res, err := e.updateToLatest(context.Background())
	require.NoError(t, err)
	assert.Equal(t, CmdOK, res)
	cfg.awaitEntered(t)
	close(cfg.release)
	require.Eventually(t, func() bool { return !e.otaUpdateInFlight.Load() }, 5*time.Second, 10*time.Millisecond)

	// Turning automatic updates back ON lets a later online transition run the gate.
	enabled.Store(true)
	e.MaybeRunStartupOTAGateOnOnline(context.Background())
	assert.Equal(t, 1, gate.calls())
	assert.True(t, e.startupOTAGateDone.Load())
}
