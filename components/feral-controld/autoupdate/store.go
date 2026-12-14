// Package autoupdate owns the device-level automatic-updates setting
// (feral-file#3657). Persisted as plain "true\n" or "false\n" at
// /home/feralfile/.state/auto-update so both feral-controld and ffos shell
// updaters (feral-updater.sh --auto, feral-recovery-update.sh) read the same
// single source of truth without needing a JSON parser in shell or fighting
// .start-services.sh's timer enablement.
package autoupdate

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
)

// ErrDurabilityUncertain indicates the atomic rename committed, but syncing the
// parent directory failed.
var ErrDurabilityUncertain = errors.New("auto-update directory durability unconfirmed")

// Store serializes reads and writes of the device's automatic-updates setting.
type Store struct {
	mu                    sync.Mutex
	path                  string
	enabled               bool
	durable               bool
	durabilityUnconfirmed bool
	snap                  atomic.Bool
	syncDir               func(string) error
}

func syncDirPath(dir string) error {
	d, err := os.Open(dir) //nolint:gosec // G304: dir derived from fixed state path.
	if err != nil {
		return err
	}
	syncErr := d.Sync()
	closeErr := d.Close()
	if syncErr != nil {
		return syncErr
	}
	return closeErr
}

// Open loads the persisted auto-update state from path. An absent file means
// the default (enabled = true). Any malformed or unreadable file leaves the
// store non-durable while Snapshot() returns default true.
func Open(path string) (*Store, error) {
	s := &Store{path: path, enabled: true, durable: true}
	s.snap.Store(true)

	b, err := os.ReadFile(path) //nolint:gosec // G304: production passes fixed constant.AUTO_UPDATE_FILE; tests inject t.TempDir.
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return s, nil
		}
		s.durable = false
		return s, fmt.Errorf("read auto-update setting: %w", err)
	}
	trimmed := strings.TrimSpace(string(b))
	switch trimmed {
	case "", "true":
		s.enabled = true
	case "false":
		s.enabled = false
	default:
		s.durable = false
		return s, fmt.Errorf("invalid auto-update setting value %q", trimmed)
	}
	s.snap.Store(s.enabled)
	return s, nil
}

// Fallback returns a non-durable store defaulting to enabled=true when Open
// failed at startup; a later successful SetLocked restores durability.
func Fallback(path string) *Store {
	s := &Store{path: path, enabled: true, durable: false}
	s.snap.Store(true)
	return s
}

// Lock acquires the store mutex.
func (s *Store) Lock() { s.mu.Lock() }

// Unlock releases the store mutex.
func (s *Store) Unlock() { s.mu.Unlock() }

// Snapshot returns the current setting without acquiring mu.
func (s *Store) Snapshot() bool { return s.snap.Load() }

// DurableLocked reports whether on-disk state was loaded or saved cleanly and
// its parent directory entry is confirmed durable (mirrors seriesplayback.Store).
func (s *Store) DurableLocked() bool { return s.durable && !s.durabilityUnconfirmed }

// ConfirmDurableLocked retries synchronizing the parent directory after an
// ErrDurabilityUncertain write.
func (s *Store) ConfirmDurableLocked() error {
	syncFn := s.syncDir
	if syncFn == nil {
		syncFn = syncDirPath
	}
	if err := syncFn(filepath.Dir(s.path)); err != nil {
		return err
	}
	s.durabilityUnconfirmed = false
	return nil
}

// SetSyncDirForTest overrides directory synchronization in tests.
func (s *Store) SetSyncDirForTest(fn func(string) error) {
	s.mu.Lock()
	s.syncDir = fn
	s.mu.Unlock()
}

// CurrentLocked returns the current setting while holding Lock.
func (s *Store) CurrentLocked() bool { return s.enabled }

// SetLocked atomically persists enabled to disk while holding Lock.
func (s *Store) SetLocked(enabled bool) error {
	dir := filepath.Dir(s.path)
	if err := os.MkdirAll(dir, 0o750); err != nil {
		return fmt.Errorf("create auto-update state dir: %w", err)
	}
	tmp, err := os.CreateTemp(dir, ".auto-update-*.tmp")
	if err != nil {
		return fmt.Errorf("create auto-update temp file: %w", err)
	}
	tmpPath := tmp.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmpPath)
		}
	}()

	payload := "true\n"
	if !enabled {
		payload = "false\n"
	}
	if _, err := tmp.WriteString(payload); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("write auto-update temp file: %w", err)
	}
	if err := tmp.Chmod(0o644); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("chmod auto-update temp file: %w", err)
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("sync auto-update temp file: %w", err)
	}
	if err := tmp.Close(); err != nil {
		return fmt.Errorf("close auto-update temp file: %w", err)
	}
	if err := os.Rename(tmpPath, s.path); err != nil {
		return fmt.Errorf("rename auto-update state file: %w", err)
	}
	cleanup = false

	s.enabled = enabled
	s.durable = true
	s.snap.Store(enabled)

	syncFn := s.syncDir
	if syncFn == nil {
		syncFn = syncDirPath
	}
	if err := syncFn(dir); err != nil {
		s.durabilityUnconfirmed = true
		return fmt.Errorf("%w: %w", ErrDurabilityUncertain, err)
	}
	s.durabilityUnconfirmed = false
	return nil
}
