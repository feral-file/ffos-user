package playerlink

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net"
	"os"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

// Protocol version 2 (feral-file/feral-file#3597, step 1): the player names
// its playlists by digest; controld fetches each document once and caches it.

func digestOf(document string) string {
	sum := sha256.Sum256([]byte(document))
	return hex.EncodeToString(sum[:])
}

// fakeHost answers a command connection from a script: a version to select
// in hello, the state.get snapshots to return in order (the last repeats),
// and the documents playlist.get knows.
type fakeHost struct {
	version   int
	snapshots []map[string]any
	documents map[string]string
	// tamper replaces the document playlist.get returns for a digest.
	tamper map[string]string
	// hello adds members to the hello result (maxFrameBytes, limits).
	hello map[string]any

	mu       sync.Mutex
	calls    map[string]int
	offered  []int
	stateGet int
}

func (h *fakeHost) count(method string) int {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.calls[method]
}

func (h *fakeHost) serve(t *testing.T, connection net.Conn) {
	t.Helper()
	for {
		var request Request
		if ReadFrame(connection, &request) != nil {
			return
		}
		h.mu.Lock()
		if h.calls == nil {
			h.calls = map[string]int{}
		}
		h.calls[request.Method]++
		h.mu.Unlock()
		reply := map[string]any{"v": Version, "id": request.ID}
		params, _ := request.Params.(map[string]any)
		switch request.Method {
		case "hello":
			h.mu.Lock()
			h.offered = h.offered[:0]
			for _, v := range params["versions"].([]any) {
				h.offered = append(h.offered, int(v.(float64)))
			}
			h.mu.Unlock()
			result := map[string]any{"version": h.version, "instance": "host", "snapshot": map[string]any{"instance": "host", "generation": 1, "revision": 1, "host": "responsive"}}
			for key, value := range h.hello {
				result[key] = value
			}
			reply["result"] = result
		case "playback.replace":
			reply["result"] = map[string]any{"outcome": "accepted", "generation": 2}
		case "state.get":
			h.mu.Lock()
			index := min(h.stateGet, len(h.snapshots)-1)
			h.stateGet++
			h.mu.Unlock()
			reply["result"] = h.snapshots[index]
		case "playlist.get":
			digest, _ := params["digest"].(string)
			document, ok := h.documents[digest]
			if replaced, tampered := h.tamper[digest]; tampered {
				document, ok = replaced, true
			}
			if !ok {
				reply["error"] = map[string]any{"code": "unknown_playlist", "message": "No held playlist has this digest"}
				break
			}
			reply["result"] = map[string]any{"digest": digest, "playlist": json.RawMessage(document)}
		default:
			reply["error"] = map[string]any{"code": "unsupported", "message": request.Method}
		}
		if WriteFrame(connection, reply) != nil {
			return
		}
	}
}

// connect returns a client whose command connection is served by host. A
// remote error closes the connection (Client.Call), so each dial gets a new
// pipe served by the same script.
func connect(t *testing.T, host *fakeHost) *Client {
	t.Helper()
	// Not t.TempDir(): its path carries the test name, and a Unix socket
	// path is limited to about 100 bytes.
	directory, err := os.MkdirTemp("", "ffp")
	require.NoError(t, err)
	t.Cleanup(func() { _ = os.RemoveAll(directory) })
	path := directory + "/p.sock"
	listener, err := net.Listen("unix", path)
	require.NoError(t, err)
	t.Cleanup(func() { _ = listener.Close() })
	go func() {
		for {
			connection, err := listener.Accept()
			if err != nil {
				return
			}
			go func() {
				defer func() { _ = connection.Close() }()
				host.serve(t, connection)
			}()
		}
	}()
	client := New(path)
	t.Cleanup(func() { _ = client.Close() })
	return client
}

func baseSnapshot() map[string]any {
	return map[string]any{"instance": "host", "generation": 1, "revision": 2, "host": "responsive"}
}

func ref(document string, id string, items int) map[string]any {
	return map[string]any{"digest": digestOf(document), "id": id, "itemCount": items, "bytes": len(document)}
}

func testContext(t *testing.T) context.Context {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	t.Cleanup(cancel)
	return ctx
}

const (
	documentA = `{"id":"a","items":[{"duration":1,"source":"https://example.org/a"}]}`
	documentB = `{"id":"b","items":[{"duration":1,"source":"https://example.org/b"},{"duration":1,"source":"https://example.org/c"}]}`
)

func TestClientOffersBothVersionsNewestFirst(t *testing.T) {
	host := &fakeHost{version: 1, snapshots: []map[string]any{baseSnapshot()}}
	client := connect(t, host)
	_, err := client.SnapshotWithPlaylists(testContext(t))
	require.NoError(t, err)
	host.mu.Lock()
	defer host.mu.Unlock()
	require.Equal(t, []int{ReferenceVersion, Version}, host.offered)
}

func TestVersion1SnapshotKeepsItsDocuments(t *testing.T) {
	// A released player selects version 1 and sends documents; nothing is
	// fetched and the documents arrive exactly as sent.
	snapshot := baseSnapshot()
	snapshot["playlist"] = json.RawMessage(documentA)
	host := &fakeHost{version: 1, snapshots: []map[string]any{snapshot}}
	client := connect(t, host)

	state, err := client.SnapshotWithPlaylists(testContext(t))
	require.NoError(t, err)
	require.JSONEq(t, documentA, string(state.Playlist))
	require.Nil(t, state.PlaylistRef)
	require.Zero(t, host.count("playlist.get"))
}

func TestVersion2SnapshotFetchesEachDocumentOnce(t *testing.T) {
	snapshot := baseSnapshot()
	snapshot["playlistRef"] = ref(documentA, "a", 1)
	snapshot["presentedPlaylistRef"] = ref(documentA, "a", 1)
	snapshot["presented"] = map[string]any{"id": "occ", "generation": 1, "index": 0, "stage": "presented", "navigationCommitted": true}
	host := &fakeHost{version: 2, snapshots: []map[string]any{snapshot}, documents: map[string]string{digestOf(documentA): documentA}}
	client := connect(t, host)
	ctx := testContext(t)

	for range 3 {
		state, err := client.SnapshotWithPlaylists(ctx)
		require.NoError(t, err)
		// Readers see the documents as on version 1, byte for byte.
		require.Equal(t, documentA, string(state.Playlist))
		require.Equal(t, documentA, string(state.PresentedPlaylist))
		require.Equal(t, digestOf(documentA), state.PlaylistRef.Digest)
		require.Equal(t, 1, state.PlaylistRef.ItemCount)
	}
	require.Equal(t, 3, host.count("state.get"))
	require.Equal(t, 1, host.count("playlist.get"), "one fetch per digest, however many snapshots name it")
}

func TestConcurrentSnapshotsShareOneFetch(t *testing.T) {
	snapshot := baseSnapshot()
	snapshot["playlistRef"] = ref(documentA, "a", 1)
	host := &fakeHost{version: 2, snapshots: []map[string]any{snapshot}, documents: map[string]string{digestOf(documentA): documentA}}
	client := connect(t, host)
	ctx := testContext(t)

	var wait sync.WaitGroup
	for range 8 {
		wait.Add(1)
		go func() {
			defer wait.Done()
			state, err := client.SnapshotWithPlaylists(ctx)
			if err != nil || string(state.Playlist) != documentA {
				t.Errorf("snapshot: %v", err)
			}
		}()
	}
	wait.Wait()
	require.Equal(t, 1, host.count("playlist.get"))
}

func TestSnapshotNeverFetchesDocuments(t *testing.T) {
	// Fences, readiness, input and controls read Snapshot. On version 2 it
	// returns the references as sent, with no playlist.get: a document fetch
	// that fails must not block a command (feral-file/feral-file#3597 review).
	snapshot := baseSnapshot()
	snapshot["playlistRef"] = ref(documentA, "a", 1)
	host := &fakeHost{version: 2, snapshots: []map[string]any{snapshot}}
	client := connect(t, host)

	state, err := client.Snapshot(testContext(t))
	require.NoError(t, err)
	require.Equal(t, digestOf(documentA), state.PlaylistRef.Digest)
	require.Empty(t, state.Playlist)
	require.Zero(t, host.count("playlist.get"))
}

func TestUnknownPlaylistKeepsTheConnection(t *testing.T) {
	// The miss is an ordinary race with a complete reply. Renegotiating for
	// it would also release input held on that connection.
	stale, fresh := baseSnapshot(), baseSnapshot()
	stale["playlistRef"] = ref(documentA, "a", 1)
	fresh["playlistRef"] = ref(documentB, "b", 2)
	host := &fakeHost{version: 2, snapshots: []map[string]any{stale, fresh}, documents: map[string]string{digestOf(documentB): documentB}}
	client := connect(t, host)

	_, err := client.SnapshotWithPlaylists(testContext(t))
	require.NoError(t, err)
	require.Equal(t, 1, host.count("hello"), "one negotiation for the whole exchange")
}

func TestVersion2ResolvesTheWaitingSource(t *testing.T) {
	snapshot := baseSnapshot()
	snapshot["waitingSource"] = map[string]any{"playlistRef": ref(documentB, "b", 2), "playlistUrl": "https://example.org/b.json", "context": "curated"}
	host := &fakeHost{version: 2, snapshots: []map[string]any{snapshot}, documents: map[string]string{digestOf(documentB): documentB}}
	client := connect(t, host)

	state, err := client.SnapshotWithPlaylists(testContext(t))
	require.NoError(t, err)
	require.Equal(t, documentB, string(state.WaitingSource.Playlist))
	require.Empty(t, state.Playlist)
}

func TestCacheFollowsTheSnapshot(t *testing.T) {
	// The cast changes from A to B and back. A is fetched again: the cache
	// holds only what the current snapshot names.
	withA, withB := baseSnapshot(), baseSnapshot()
	withA["playlistRef"] = ref(documentA, "a", 1)
	withB["playlistRef"] = ref(documentB, "b", 2)
	host := &fakeHost{version: 2, snapshots: []map[string]any{withA, withB, withA},
		documents: map[string]string{digestOf(documentA): documentA, digestOf(documentB): documentB}}
	client := connect(t, host)
	ctx := testContext(t)

	for _, want := range []string{documentA, documentB, documentA} {
		state, err := client.SnapshotWithPlaylists(ctx)
		require.NoError(t, err)
		require.Equal(t, want, string(state.Playlist))
	}
	require.Equal(t, 3, host.count("playlist.get"))
	_, held := client.documents.get(digestOf(documentB))
	require.False(t, held, "a document no snapshot names is dropped")
}

func TestUnknownPlaylistReadsAFreshSnapshotOnce(t *testing.T) {
	// The first snapshot names a document the player has already replaced.
	stale, fresh := baseSnapshot(), baseSnapshot()
	stale["playlistRef"] = ref(documentA, "a", 1)
	fresh["playlistRef"] = ref(documentB, "b", 2)
	host := &fakeHost{version: 2, snapshots: []map[string]any{stale, fresh}, documents: map[string]string{digestOf(documentB): documentB}}
	client := connect(t, host)

	state, err := client.SnapshotWithPlaylists(testContext(t))
	require.NoError(t, err)
	require.Equal(t, documentB, string(state.Playlist))
	require.Equal(t, 2, host.count("state.get"))
}

func TestUnknownPlaylistTwiceIsAnError(t *testing.T) {
	stale := baseSnapshot()
	stale["playlistRef"] = ref(documentA, "a", 1)
	host := &fakeHost{version: 2, snapshots: []map[string]any{stale}}
	client := connect(t, host)

	_, err := client.SnapshotWithPlaylists(testContext(t))
	var remote *RemoteError
	require.ErrorAs(t, err, &remote)
	require.Equal(t, "unknown_playlist", remote.Code)
	require.Equal(t, 2, host.count("state.get"), "exactly one retry")
}

func TestDocumentThatDoesNotMatchItsDigestIsRefused(t *testing.T) {
	snapshot := baseSnapshot()
	snapshot["playlistRef"] = ref(documentA, "a", 1)
	host := &fakeHost{version: 2, snapshots: []map[string]any{snapshot}, tamper: map[string]string{digestOf(documentA): documentB}}
	client := connect(t, host)

	_, err := client.SnapshotWithPlaylists(testContext(t))
	require.ErrorContains(t, err, "does not match its digest")
	_, held := client.documents.get(digestOf(documentA))
	require.False(t, held, "a mismatched document is never cached under the digest")
}

func TestInvalidReferenceIsRefused(t *testing.T) {
	snapshot := baseSnapshot()
	snapshot["playlistRef"] = map[string]any{"digest": "not-a-digest", "id": "a", "itemCount": 1, "bytes": 1}
	host := &fakeHost{version: 2, snapshots: []map[string]any{snapshot}}
	client := connect(t, host)

	_, err := client.SnapshotWithPlaylists(testContext(t))
	require.ErrorContains(t, err, "invalid playlist reference")
	require.Zero(t, host.count("playlist.get"))
}

func TestValidateAcceptsAPresentedReference(t *testing.T) {
	presented := &Occurrence{ID: "occ", Generation: 1, Stage: "presented", NavigationCommitted: true}
	base := Snapshot{Instance: "host", Generation: 1, Revision: 1, Host: "responsive", Presented: presented}

	require.Error(t, base.Validate(), "a presented occurrence needs its playlist in one form")

	withDocument := base
	withDocument.PresentedPlaylist = json.RawMessage(documentA)
	require.NoError(t, withDocument.Validate())

	withReference := base
	withReference.PresentedPlaylistRef = &PlaylistRef{Digest: digestOf(documentA)}
	require.NoError(t, withReference.Validate())

	malformed := base
	malformed.PresentedPlaylistRef = &PlaylistRef{Digest: "short"}
	require.Error(t, malformed.Validate())
}

// Against the real player core (FF_NATIVE_CORE): the two implementations
// agree on the digest of a document, and a subscription carries no document.
func TestCPPPlaylistReferences(t *testing.T) {
	client := New(startCPPHost(t))
	t.Cleanup(func() { _ = client.Close() })
	ctx := testContext(t)

	before, err := client.Snapshot(ctx)
	require.NoError(t, err)
	require.Nil(t, before.PlaylistRef, "no playlist yet")

	items := make([]any, 0, 200)
	for i := range 200 {
		items = append(items, map[string]any{"id": "work-" + hex.EncodeToString([]byte{byte(i)}), "source": "https://example.org/", "duration": 60, "title": "Ünïcode \"quoted\" title"})
	}
	playlist := map[string]any{"id": "refs", "title": "References", "items": items}
	require.NoError(t, client.Call(ctx, "playback.replace", map[string]any{"playlist": playlist}, nil, before.Preconditions()))

	state, err := client.SnapshotWithPlaylists(ctx)
	require.NoError(t, err)
	require.NotNil(t, state.PlaylistRef)
	require.Equal(t, "refs", state.PlaylistRef.ID)
	require.Equal(t, 200, state.PlaylistRef.ItemCount)
	require.Len(t, state.Playlist, state.PlaylistRef.Bytes)
	require.Equal(t, state.PlaylistRef.Digest, digestOf(string(state.Playlist)), "Go and C++ hash the same bytes")
	var decoded struct {
		Items []struct {
			Title string `json:"title"`
		} `json:"items"`
	}
	require.NoError(t, json.Unmarshal(state.Playlist, &decoded))
	require.Len(t, decoded.Items, 200)
	require.Equal(t, "Ünïcode \"quoted\" title", decoded.Items[0].Title)

	// A released controld (version 1 only) on the same player reads the same
	// bytes from the snapshot itself.
	released := New(client.Path)
	released.versions = []int{Version}
	t.Cleanup(func() { _ = released.Close() })
	old, err := released.SnapshotWithPlaylists(ctx)
	require.NoError(t, err)
	require.Nil(t, old.PlaylistRef)
	require.Equal(t, string(state.Playlist), string(old.Playlist), "both versions hand readers the same document bytes")

	watchCtx, stop := context.WithCancel(ctx)
	defer stop()
	delivered := make(chan Snapshot, 1)
	go func() {
		_ = client.Watch(watchCtx, func(d SnapshotDelivery) {
			select {
			case delivered <- d.Snapshot:
			default:
			}
		})
	}()
	select {
	case watched := <-delivered:
		require.Equal(t, state.PlaylistRef.Digest, watched.PlaylistRef.Digest)
		require.Empty(t, watched.Playlist, "a subscription delivers the reference, never the document")
	case <-ctx.Done():
		t.Fatal("no watch delivery")
	}
}

func TestSnapshotPlanTrustComesOnlyFromHello(t *testing.T) {
	for _, supported := range []bool{false, true} {
		state := baseSnapshot()
		state["playbackPlanV1"] = !supported
		host := &fakeHost{version: 2, snapshots: []map[string]any{state}}
		if supported {
			host.hello = map[string]any{"capabilities": []string{"playback.plan.v1"}}
		}
		snapshot, err := connect(t, host).SnapshotWithPlaylists(t.Context())
		require.NoError(t, err)
		require.Equal(t, supported, snapshot.PlaybackPlanV1)
	}
}
