package autoupdate

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestStore_DefaultAndPersistRoundTrip(t *testing.T) {
	path := filepath.Join(t.TempDir(), "state", "auto-update")

	store, err := Open(path)
	require.NoError(t, err)
	assert.True(t, store.Snapshot(), "absent file defaults to automatic updates on")

	store.Lock()
	require.True(t, store.DurableLocked())
	require.NoError(t, store.SetLocked(false))
	assert.False(t, store.CurrentLocked())
	store.Unlock()
	assert.False(t, store.Snapshot())

	raw, err := os.ReadFile(path) //nolint:gosec // G304: test temp dir path
	require.NoError(t, err)
	assert.Equal(t, "false\n", string(raw))

	reopened, err := Open(path)
	require.NoError(t, err)
	assert.False(t, reopened.Snapshot())

	reopened.Lock()
	require.NoError(t, reopened.SetLocked(true))
	reopened.Unlock()
	assert.True(t, reopened.Snapshot())

	raw, err = os.ReadFile(path) //nolint:gosec // G304: test temp dir path
	require.NoError(t, err)
	assert.Equal(t, "true\n", string(raw))
}

func TestStore_InvalidFileIsNonDurableUntilOverwritten(t *testing.T) {
	path := filepath.Join(t.TempDir(), "auto-update")
	require.NoError(t, os.WriteFile(path, []byte("garbage\n"), 0o600))

	store, err := Open(path)
	require.Error(t, err)
	assert.True(t, store.Snapshot(), "fallback snapshot stays default true")

	store.Lock()
	assert.False(t, store.DurableLocked())
	require.NoError(t, store.SetLocked(false))
	assert.True(t, store.DurableLocked())
	store.Unlock()
	assert.False(t, store.Snapshot())
}
