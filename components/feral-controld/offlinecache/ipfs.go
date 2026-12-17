package offlinecache

import (
	"context"
	"errors"
	"fmt"
	"os"
	"slices"
	"time"

	dp1playlist "github.com/display-protocol/dp1-go/playlist"
	"github.com/prometheus/client_golang/prometheus"
	"go.uber.org/zap"

	"github.com/feral-file/ffos-user/components/feral-controld/contentpath"
	"github.com/feral-file/ffos-user/components/feral-controld/ipfs"
)

// The IPFS half of the device-local materializer (feral-file#3599, #3661).
// See devicelocal.go for the machinery and contentpath/ipfs.go for the
// address. It differs from the chain readers in four ways:
//
//   - A work can be far larger than memory, so it is staged on disk and
//     copied into the store once whole and checked.
//   - It can take minutes, so it has its own slots, taken in play order, and
//     no deadline: only a read that receives nothing ends.
//   - Its record does not expire. The bytes cannot change under their
//     address, and reading them again could fail because every holder is
//     gone. Space is reclaimed by least recent play, like any record.
//   - A read that fails is tried again while the work is on the playlist:
//     who holds a file, and who can be reached, changes by the minute.

// IPFSReader fetches a verified work into a folder (ipfs.Reader).
type IPFSReader interface {
	Fetch(ctx context.Context, ref contentpath.IPFSRef, dir string) (*ipfs.Tree, error)
}

// ipfsConcurrentJobs bounds works fetched at once. Three is what the office
// FF1 was measured with while it played.
const ipfsConcurrentJobs = 3

// ipfsFreshUntil is the expiry of a record that has none. The store and the
// player both read a record without a date as one to replace.
var ipfsFreshUntil = time.Date(9999, 1, 1, 0, 0, 0, 0, time.UTC)

// ipfsRetryDelays space out reads of a work that failed; the last one repeats.
var ipfsRetryDelays = []time.Duration{15 * time.Second, time.Minute, 5 * time.Minute, 30 * time.Minute}

// errNoLongerPlaying ends a queued read whose playlist has gone.
var errNoLongerPlaying = errors.New("device-local: the work is no longer on the playlist")

var ipfsFetches = prometheus.NewCounterVec(prometheus.CounterOpts{
	Name: "ipfs_work_fetches_total",
	Help: "Works read by content address, by result: ready, not_found, too_large, stalled, disk_full, failed.",
}, []string{"result"})

// IPFSMetrics are the collectors this file reports through. No label names a
// work: the fleet's numbers must not say what anyone has on the wall.
func IPFSMetrics() []prometheus.Collector { return []prometheus.Collector{ipfsFetches} }

// maxAddressed bounds AddressedSource's memory: two of the longest lists.
const maxAddressed = 20000

// AddressedSource is the device-local source of an IPFS work, whether or not
// the user also downloaded it. Remembered, because media health asks for every
// item of the list on every status poll and a list can hold ten thousand.
func (m *DeviceLocalMaterializer) AddressedSource(source string) (string, bool) {
	if m.ipfs == nil {
		return "", false
	}
	m.addressedMu.Lock()
	defer m.addressedMu.Unlock()
	local, known := m.addressed[source]
	if !known {
		local, _ = contentpath.IPFSLocalSource(source)
		if len(m.addressed) >= maxAddressed || m.addressed == nil {
			m.addressed = map[string]string{}
		}
		m.addressed[source] = local
	}
	return local, local != ""
}

// LocalSource is the device-local source the device reads source from by
// content address. ok is false for any other source, and for a work the user
// downloaded under its own source: that copy is theirs, and it plays.
func (m *DeviceLocalMaterializer) LocalSource(source string) (string, bool) {
	local, ok := m.AddressedSource(source)
	if !ok {
		return "", false
	}
	if rec, err := m.store.LoadItem(SourceKey(source)); err == nil && rec != nil && !rec.Automatic {
		return "", false
	}
	return local, true
}

// deviceRead returns items with every work read by content address under its
// device-local source. The caller's slice is left as it was.
func (m *DeviceLocalMaterializer) deviceRead(items []dp1playlist.PlaylistItem) []dp1playlist.PlaylistItem {
	out, copied := items, false
	for i := range items {
		local, ok := m.LocalSource(items[i].Source)
		if !ok {
			continue
		}
		if !copied {
			out, copied = slices.Clone(items), true
		}
		out[i].Source = local
	}
	return out
}

// Prioritize puts waiting reads in play order from index, the work now
// playing or about to: without it a viewer who jumps to the far end of a long
// list would wait for everything before it.
func (m *DeviceLocalMaterializer) Prioritize(items []dp1playlist.PlaylistItem, index int) {
	if m.ipfs == nil || index < 0 || index >= len(items) {
		return
	}
	m.mu.Lock()
	var waiting []*deviceLocalJob
	for _, job := range m.inflight {
		waiting = append(waiting, job)
	}
	if len(waiting) == 0 || (m.playing == index && m.playingOf == len(items)) {
		m.playing, m.playingOf = index, len(items)
		m.mu.Unlock()
		return
	}
	m.playing, m.playingOf = index, len(items)
	m.mu.Unlock()
	ranks := make(map[string]int64, len(items))
	for i := range items {
		// Last first, so a work listed twice keeps its sooner place.
		n := len(items) - 1 - i
		if local, ok := contentpath.IPFSLocalSource(items[(index+n)%len(items)].Source); ok {
			ranks[local] = int64(n)
		}
	}
	for _, job := range waiting {
		if rank, ok := ranks[job.source]; ok {
			job.rank.Store(rank)
		}
	}
	m.ipfsAdmission.wake()
}

// wanted reports whether the current playlist still has the work.
func (m *DeviceLocalMaterializer) wanted(key string) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.protected[key]
}

// retryLater starts the read again after a pause, unless the content itself
// is the problem or the playlist has moved on.
func (m *DeviceLocalMaterializer) retryLater(item dp1playlist.PlaylistItem, failed *deviceLocalJob) {
	err := failed.err
	if errors.Is(err, ipfs.ErrNotFound) || errors.Is(err, errNothingToOpen) || errors.Is(err, ipfs.ErrTooLarge) ||
		errors.Is(err, errDeviceLocalCleared) {
		return
	}
	key := SourceKey(item.Source)
	m.mu.Lock()
	n := m.retries[key]
	m.retries[key] = n + 1
	m.mu.Unlock()
	time.AfterFunc(ipfsRetryDelays[min(n, len(ipfsRetryDelays)-1)], func() {
		if m.base.Err() != nil {
			return
		}
		if !m.wanted(key) {
			m.mu.Lock()
			delete(m.retries, key)
			m.mu.Unlock()
			return
		}
		m.start(item, false, int(failed.rank.Load()))
	})
}

// ipfsWork fetches the work source names and returns what replay serves it
// from. done removes the staged files.
func (m *DeviceLocalMaterializer) ipfsWork(ctx context.Context, source string) (resources []Resource, blobs map[string]blobBody, done func(), err error) {
	done = func() {}
	defer func() { ipfsFetches.WithLabelValues(ipfsResult(err)).Inc() }()
	ref, ok := contentpath.ParseIPFSSourceURL(source)
	if !ok {
		return nil, nil, done, fmt.Errorf("ipfs: not a device-local IPFS source")
	}
	if m.ipfs == nil {
		return nil, nil, done, fmt.Errorf("%w: ipfs", errNoResolver)
	}
	if err := os.MkdirAll(m.staging, 0o700); err != nil {
		return nil, nil, done, fmt.Errorf("ipfs: creating the staging folder: %w", err)
	}
	dir, err := os.MkdirTemp(m.staging, "work-")
	if err != nil {
		return nil, nil, done, fmt.Errorf("ipfs: creating a staging folder: %w", err)
	}
	done = func() {
		if err := os.RemoveAll(dir); err != nil {
			m.logger.Warn("device-local: removing staged files failed", zap.Error(err))
		}
	}
	tree, err := m.fetchWithRoom(ctx, ref, source, dir)
	if err != nil {
		return nil, nil, done, err
	}
	removeStaged := done
	done = func() {
		removeStaged()
		tree.Release()
	}
	blobs = make(map[string]blobBody, len(tree.Files))
	files := make(map[string]treeFile, len(tree.Files))
	for p, f := range tree.Files {
		blobs[f.SHA256] = blobBody{file: f.Disk}
		files[p] = treeFile{sha: f.SHA256, contentType: f.ContentType}
	}
	resources, err = treeResources(ref.Origin(), ref.Path, source, files, ipfsFreshUntil)
	return resources, blobs, done, err
}

// ipfsReclaimRounds bounds how often one read makes room and starts again.
// What was already read comes back from the node's own cache.
const ipfsReclaimRounds = 3

// fetchWithRoom fetches ref, dropping older works while the disk is too full
// for it: oldest played first, never one the current playlist shows.
func (m *DeviceLocalMaterializer) fetchWithRoom(ctx context.Context, ref contentpath.IPFSRef, source, dir string) (*ipfs.Tree, error) {
	for round := 0; ; round++ {
		tree, err := m.ipfs.Fetch(ctx, ref, dir)
		var full *ipfs.DiskFullError
		if !errors.As(err, &full) || round == ipfsReclaimRounds || !m.reclaim(full.Need, SourceKey(source)) {
			return tree, err //nolint:wrapcheck // already names itself
		}
		// The reader needs an empty folder.
		if err := os.RemoveAll(dir); err != nil {
			return nil, fmt.Errorf("ipfs: emptying the staging folder: %w", err)
		}
		if err := os.Mkdir(dir, 0o700); err != nil {
			return nil, fmt.Errorf("ipfs: creating a staging folder: %w", err)
		}
	}
}

// reclaim evicts records until about need bytes are free again, and reports
// whether it evicted any.
func (m *DeviceLocalMaterializer) reclaim(need int64, keep string) bool {
	m.writeMu.Lock()
	defer m.writeMu.Unlock()
	m.mu.Lock()
	protected := m.protected
	m.mu.Unlock()
	evicted := false
	for _, r := range m.deviceLocalRecords() {
		if need <= 0 {
			break
		}
		if r.key == keep || protected[r.key] {
			continue
		}
		if err := m.evict(r.source); err != nil {
			m.logger.Warn("device-local: evicting a record to make room failed", zap.Error(err))
			break
		}
		m.logger.Info("device-local: evicted an older work to make room", zap.String("source", truncateSourceForLog(r.source)))
		need -= r.bytes
		evicted = true
	}
	return evicted
}

func ipfsResult(err error) string {
	switch {
	case err == nil:
		return "ready"
	case errors.Is(err, ipfs.ErrNotFound), errors.Is(err, errNothingToOpen):
		return "not_found"
	case errors.Is(err, ipfs.ErrTooLarge):
		return "too_large"
	case errors.Is(err, ipfs.ErrStalled):
		return "stalled"
	case errors.Is(err, ipfs.ErrDiskFull):
		return "disk_full"
	default:
		return "failed"
	}
}
