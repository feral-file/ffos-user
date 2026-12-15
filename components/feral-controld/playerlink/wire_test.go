package playerlink

import (
	"bytes"
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func TestSharedConformance(t *testing.T) {
	body, err := os.ReadFile("testdata/fixtures.json")
	if err != nil {
		t.Fatal(err)
	}
	var fixtures struct {
		Parse []struct {
			Name, Wire string
			Valid      bool
		}
		Frames []struct{ Name, Body, Hex, Error string }
	}
	if err := json.Unmarshal(body, &fixtures); err != nil {
		t.Fatal(err)
	}
	for _, fixture := range fixtures.Parse {
		t.Run(fixture.Name, func(t *testing.T) {
			if err := ValidateJSON([]byte(fixture.Wire)); (err == nil) != fixture.Valid {
				t.Fatalf("valid=%v: %v", fixture.Valid, err)
			}
		})
	}
	for _, fixture := range fixtures.Frames {
		t.Run(fixture.Name, func(t *testing.T) {
			wire, err := hex.DecodeString(fixture.Hex)
			if err != nil {
				t.Fatal(err)
			}
			var value any
			err = ReadFrame(bytes.NewReader(wire), &value)
			if (err != nil) != (fixture.Error != "") {
				t.Fatalf("frame result: %v", err)
			}
			if fixture.Error == "" {
				var output bytes.Buffer
				if err := WriteFrame(&output, value); err != nil {
					t.Fatal(err)
				}
				if !bytes.Equal(output.Bytes(), wire) {
					t.Fatal("frame bytes differ")
				}
			}
		})
	}
}

// This runs the real C++ host, with no protocol mock on either side. CI/build
// orchestration supplies the independently compiled executable explicitly.
func TestCPPInteroperability(t *testing.T) {
	socket := startCPPHost(t)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	client := New(socket)
	defer func() { _ = client.Close() }()
	var before Snapshot
	if err := client.Call(ctx, "state.get", nil, &before, nil); err != nil {
		t.Fatal(err)
	}
	testCPPPlayback(t, ctx, client, before)
	testCPPRequestFixtures(t, socket)
}

func startCPPHost(t *testing.T) string {
	t.Helper()
	directory, err := os.MkdirTemp("", "ff-interop-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(directory) })
	socket, _ := launchCPPHost(t, directory)
	return socket
}

func launchCPPHost(t *testing.T, directory string) (string, func()) {
	t.Helper()
	binary := os.Getenv("FF_NATIVE_CORE")
	if binary == "" {
		t.Skip("set FF_NATIVE_CORE to compiled ff-player-core for cross-language test")
	}
	socket := filepath.Join(directory, "player.sock")
	command := exec.Command(binary, filepath.Join(directory, "state.sqlite"), socket) //nolint:gosec // G204: explicit test executable supplied by the build, no shell or network input.
	var output bytes.Buffer
	command.Stdout, command.Stderr = &output, &output
	if err := command.Start(); err != nil {
		t.Fatal(err)
	}
	exited := make(chan struct{})
	var waitErr error
	go func() {
		waitErr = command.Wait()
		close(exited)
	}()
	stop := sync.OnceFunc(func() {
		_ = command.Process.Kill()
		<-exited
	})
	t.Cleanup(stop)

	// The socket is opened after the host initializes its store. Give a
	// loaded CI runner time to finish and surface any startup error here.
	const startupTimeout = 10 * time.Second
	deadline := time.NewTimer(startupTimeout)
	defer deadline.Stop()
	poll := time.NewTicker(10 * time.Millisecond)
	defer poll.Stop()
	for {
		if conn, err := net.DialTimeout("unix", socket, time.Millisecond*50); err == nil {
			_ = conn.Close()
			return socket, stop
		}
		select {
		case <-exited:
			t.Fatalf("native test host exited before listening on %s: %v\n%s", socket, waitErr, output.String())
		case <-deadline.C:
			stop()
			t.Fatalf("native test host did not listen on %s within %s\n%s", socket, startupTimeout, output.String())
		case <-poll.C:
		}
	}
}

func TestCPPHostRestart(t *testing.T) {
	directory, err := os.MkdirTemp("", "ff-restart-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(directory) })
	socket, stop := launchCPPHost(t, directory)
	client := New(socket)
	t.Cleanup(func() {
		if err := client.Close(); err != nil {
			t.Error(err)
		}
	})
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	before, err := client.Snapshot(ctx)
	if err != nil {
		t.Fatal(err)
	}
	list := map[string]any{"items": []any{map[string]any{"source": "https://example.org/restart"}}}
	if err := client.Call(ctx, "playback.replace", map[string]any{"playlist": list}, nil, nil); err != nil {
		t.Fatal(err)
	}
	stop()
	launchCPPHost(t, directory)
	restartCtx, cancelRestart := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancelRestart()
	// The first read may discover the closed stream. Reconcile with a fresh read.
	// The playlist content is checked, so read with documents filled in.
	after, err := client.SnapshotWithPlaylists(restartCtx)
	if err != nil {
		after, err = client.SnapshotWithPlaylists(restartCtx)
	}
	if err != nil || after.Instance == before.Instance || !bytes.Contains(after.Playlist, []byte("https://example.org/restart")) {
		t.Fatalf("restart lost the playlist or session: %v, %+v", err, after)
	}
}

func testCPPPlayback(t *testing.T, ctx context.Context, client *Client, before Snapshot) {
	t.Helper()
	playlist := map[string]any{"id": "interop", "title": "test", "items": []any{map[string]any{"source": "https://example.org/", "duration": 1}}}
	var accepted map[string]any
	precondition := &Preconditions{Instance: before.Instance, Generation: before.Generation, Key: "one-playback"}
	if err := client.Call(ctx, "playback.replace", map[string]any{"playlist": playlist}, &accepted, precondition); err != nil {
		t.Fatal(err)
	}
	if accepted["outcome"] != "accepted" {
		t.Fatalf("acceptance: %v", accepted)
	}
	var duplicate map[string]any
	if err := client.Call(ctx, "playback.replace", map[string]any{"playlist": playlist}, &duplicate, precondition); err != nil {
		t.Fatal(err)
	}
	if duplicate["occurrence"] != accepted["occurrence"] {
		t.Fatal("duplicate replayed")
	}
	var after Snapshot
	if err := client.Call(ctx, "state.get", nil, &after, nil); err != nil {
		t.Fatal(err)
	}
	if after.Generation <= before.Generation || after.Presented != nil {
		t.Fatalf("bad state: %+v", after)
	}
	precondition.Key = "stale"
	err := client.Call(ctx, "playback.stop", nil, nil, precondition)
	var remote *RemoteError
	if !errors.As(err, &remote) || remote.Code != "stale_generation" {
		t.Fatalf("stale operation: %v", err)
	}
}

func TestCPPWatchAndPersistentFence(t *testing.T) {
	socket := startCPPHost(t)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	client := New(socket)
	defer func() { _ = client.Close() }()
	watchCtx, stopWatch := context.WithCancel(ctx)
	deliveries := make(chan SnapshotDelivery, 8)
	finished := make(chan error, 1)
	go func() {
		finished <- client.Watch(watchCtx, func(delivery SnapshotDelivery) { deliveries <- delivery })
	}()
	next := func() SnapshotDelivery {
		t.Helper()
		select {
		case delivery := <-deliveries:
			return delivery
		case err := <-finished:
			t.Fatalf("watch ended: %v", err)
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		}
		return SnapshotDelivery{}
	}
	initial := next()
	if !initial.Initial || initial.Gap {
		t.Fatal("watch did not start with a clean snapshot")
	}
	var state Snapshot
	if err := client.Call(ctx, "state.get", nil, &state, nil); err != nil {
		t.Fatal(err)
	}
	connection := client.connection
	playlist := map[string]any{"items": []any{map[string]any{"source": "https://example.org/"}}}
	if err := client.Call(ctx, "playback.replace", map[string]any{"playlist": playlist}, nil, nil); err != nil {
		t.Fatal(err)
	}
	changed := next()
	if changed.Initial || changed.Gap || changed.Snapshot.Generation <= initial.Snapshot.Generation {
		t.Fatal("replacement event missing")
	}
	// The receipt advances the generation without a new negotiation or read.
	if err := client.Call(ctx, "playback.pause", map[string]any{"paused": true}, nil, nil); err != nil {
		t.Fatal(err)
	}
	if client.connection != connection {
		t.Fatal("commands did not reuse the connection")
	}
	paused := next()
	if !paused.Snapshot.Paused {
		t.Fatal("pause event missing")
	}
	other := New(socket)
	defer func() { _ = other.Close() }()
	if err := other.Call(ctx, "playback.replace", map[string]any{"playlist": playlist}, nil, nil); err != nil {
		t.Fatal(err)
	}
	_ = next()
	// A watch sees this replacement, but does not bless queued commands from
	// the old command lane. The caller must explicitly reconcile their intent.
	err := client.Call(ctx, "playback.pause", map[string]any{"paused": false}, nil, nil)
	var remote *RemoteError
	if !errors.As(err, &remote) || remote.Code != "stale_generation" {
		t.Fatalf("external change hidden: %v", err)
	}
	stopWatch()
	select {
	case err := <-finished:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("watch cancellation: %v", err)
		}
	case <-ctx.Done():
		t.Fatal("watch did not release connection on cancellation")
	}
	// A reconnect delivers current state, without requiring old event history.
	err = client.Watch(ctx, func(delivery SnapshotDelivery) {
		if !delivery.Initial || delivery.Snapshot.Generation <= paused.Snapshot.Generation {
			t.Error("reconnect lost current state")
		}
		cancel()
	})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("reconnected watch cancellation: %v", err)
	}
}

func testCPPRequestFixtures(t *testing.T, path string) {
	t.Helper()
	body, err := os.ReadFile("testdata/fixtures.json")
	if err != nil {
		t.Fatal(err)
	}
	var fixtures struct {
		Requests []struct {
			Name, Error string
			Overrides   map[string]any
		}
	}
	decoder := json.NewDecoder(bytes.NewReader(body))
	decoder.UseNumber()
	if err := decoder.Decode(&fixtures); err != nil {
		t.Fatal(err)
	}
	connection, err := net.DialTimeout("unix", path, time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = connection.Close() }()
	if err := connection.SetDeadline(time.Now().Add(10 * time.Second)); err != nil {
		t.Fatal(err)
	}
	var hello Hello
	if err := exchange(connection, Request{Version: 1, ID: "hello-fixtures", Method: "hello", Params: map[string]any{"client": "shared-fixtures", "versions": []int{1}}}, &hello); err != nil {
		t.Fatal(err)
	}
	for _, fixture := range fixtures.Requests {
		t.Run(fixture.Name, func(t *testing.T) {
			request := map[string]any{"v": 1, "id": "fixture", "method": "state.get", "params": map[string]any{},
				"instance": hello.Instance, "generation": hello.Snapshot.Generation, "deadlineMs": time.Now().Add(time.Second).UnixMilli(), "key": fixture.Name}
			for key, value := range fixture.Overrides {
				request[key] = value
			}
			if err := WriteFrame(connection, request); err != nil {
				t.Fatal(err)
			}
			var response Response
			if err := ReadFrame(connection, &response); err != nil {
				t.Fatal(err)
			}
			if response.Error == nil || response.Error.Code != fixture.Error {
				t.Fatalf("wanted %s, got %+v", fixture.Error, response)
			}
		})
	}
}

func TestWatchRejectsInconsistentHostState(t *testing.T) {
	type notification struct {
		Version          int    `json:"v"`
		Event            string `json:"event"`
		Previous, Cursor uint64
		Snapshot         Snapshot
	}
	good := Snapshot{Instance: "host", Generation: 1, Revision: 4, Host: "responsive"}
	for _, tc := range []struct {
		name    string
		hello   Hello
		initial Snapshot
		cursor  uint64
		event   *notification
		want    string
	}{
		{"version mismatch", Hello{Version: 3}, good, 4, nil, "negotiation mismatch"},
		{"initial identity", Hello{Version: 1, Instance: "host", Snapshot: good}, Snapshot{}, 4, nil, "invalid host identity"},
		{"subscribe cursor", Hello{Version: 1, Instance: "host", Snapshot: good}, good, 3, nil, "initial cursor mismatch"},
		{"repeated event", Hello{Version: 1, Instance: "host", Snapshot: good}, good, 4, &notification{Version: 1, Event: "state", Previous: 4, Cursor: 4, Snapshot: good}, "event identity/cursor mismatch"},
		{"invalid event", Hello{Version: 1, Instance: "host", Snapshot: good}, good, 4, &notification{Version: 1, Event: "state", Previous: 4, Cursor: 5, Snapshot: Snapshot{}}, "invalid host identity"},
		{"disconnected stream", Hello{Version: 1, Instance: "host", Snapshot: good}, good, 4, nil, "native watch:"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir, err := os.MkdirTemp("/tmp", "ff-watch-")
			require.NoError(t, err)
			defer func() { _ = os.RemoveAll(dir) }()
			path := filepath.Join(dir, "host.sock")
			l, err := net.Listen("unix", path)
			require.NoError(t, err)
			defer func() { _ = l.Close() }()
			done := make(chan struct{})
			go func() {
				defer close(done)
				conn, err := l.Accept()
				if err != nil {
					return
				}
				defer func() { _ = conn.Close() }()
				for _, v := range []any{tc.hello, map[string]any{"cursor": tc.cursor, "snapshot": tc.initial}} {
					var request Request
					if ReadFrame(conn, &request) != nil {
						return
					}
					if WriteFrame(conn, map[string]any{"v": Version, "id": request.ID, "result": v}) != nil {
						return
					}
				}
				if tc.event != nil {
					_ = WriteFrame(conn, tc.event)
				}
			}()
			client := New(path)
			deliveries := 0
			err = client.Watch(t.Context(), func(d SnapshotDelivery) { deliveries++; require.True(t, d.Initial) })
			require.ErrorContains(t, err, tc.want)
			if negotiable(tc.hello.Version) && tc.initial.Validate() == nil && tc.initial.Revision == tc.cursor {
				require.Equal(t, 1, deliveries)
			} else {
				require.Zero(t, deliveries)
			}
			<-done
		})
	}
}

func TestNativeFrameTransportErrors(t *testing.T) {
	for _, input := range []string{"", `{"a":1}{}`, `{"a":`, `"\uZZZZ"`, `"\ud800\u0041"`, `"\u123`, `{"x":"` + string([]byte{255}) + `"}`} {
		require.Error(t, ValidateJSON([]byte(input)))
	}
	var output bytes.Buffer
	require.Error(t, WriteFrame(&output, make(chan int)))
	require.Error(t, WriteFrame(&output, strings.Repeat("x", MaxFrameBytes)))
	require.ErrorIs(t, WriteFrame(shortFrameWriter{io.ErrClosedPipe}, "a"), io.ErrClosedPipe)
	require.ErrorIs(t, WriteFrame(shortFrameWriter{}, "a"), io.ErrShortWrite)
	for _, frame := range [][]byte{{0}, {0, 0, 0, 2, 'x'}, {0, 0, 0, 1, '?'}, {0, 0, 0, 1, '1'}} {
		var target map[string]any
		require.Error(t, ReadFrame(bytes.NewReader(frame), &target))
	}
}

type shortFrameWriter struct{ err error }

func (w shortFrameWriter) Write([]byte) (int, error) { return 0, w.err }

func TestSnapshotRejectsInconsistentOccurrences(t *testing.T) {
	valid := Snapshot{Instance: "host", Host: "responsive", Revision: 2, Generation: 2}
	for _, tc := range []struct {
		name  string
		apply func(*Snapshot)
		want  string
	}{
		{"future selection", func(s *Snapshot) { s.Selected = &Occurrence{ID: "future", Generation: 3} }, "occurrence identity"},
		{"uncommitted presentation", func(s *Snapshot) { s.Presented = &Occurrence{ID: "work", Generation: 1, Stage: "presented"} }, "incomplete presentation"},
		{"orphaned composition", func(s *Snapshot) { s.Composition = &Composition{Occurrence: "other"} }, "composition identity"},
	} {
		t.Run(tc.name, func(t *testing.T) { s := valid; tc.apply(&s); require.ErrorContains(t, s.Validate(), tc.want) })
	}
}

func TestCommandClientRejectsInvalidHostReplies(t *testing.T) {
	good := Hello{Version: 1, Instance: "host", Snapshot: Snapshot{Instance: "host", Generation: 3}}
	for _, tc := range []struct {
		name   string
		hello  Hello
		method string
		params map[string]any
		fence  *Preconditions
		reply  any
		want   string
	}{
		{"wrong handshake version", Hello{Version: 3, Instance: "host", Snapshot: Snapshot{Instance: "host", Generation: 3}}, "state.get", nil, nil, nil, "inconsistent negotiation"},
		{"capsule unavailable", good, "playback.replace", nil, &Preconditions{RequiredCapability: "offlineCapsule.v1"}, nil, "unsupported"},
		{"setup overlay unavailable", good, "overlay.set", map[string]any{"owner": "setup"}, nil, nil, "unsupported"},
		{"host switched", good, "state.get", nil, nil, map[string]any{"instance": "other"}, "identity changed"},
		{"invalid generation", good, "state.get", nil, nil, map[string]any{"generation": 0}, "generation"},
		{"invalid result type", good, "state.get", nil, nil, []int{5}, "unmarshal"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// A connected pipe isolates negotiation and receipt handling from filesystem setup.
			client := New("")
			c, server := net.Pipe()
			client.connection = c
			done := make(chan struct{})
			go func() {
				defer close(done)
				defer func() { _ = server.Close() }()
				for _, result := range []any{tc.hello, tc.reply} {
					var req Request
					if ReadFrame(server, &req) != nil {
						return
					}
					if WriteFrame(server, map[string]any{"v": Version, "id": req.ID, "result": result}) != nil {
						return
					}
				}
			}()
			err := client.Call(t.Context(), tc.method, tc.params, nil, tc.fence)
			require.ErrorContains(t, err, tc.want)
			require.Nil(t, client.connection)
			require.Empty(t, client.instance)
			<-done
		})
	}
}

func TestCPPPlaybackPlanContract(t *testing.T) {
	dir, err := os.MkdirTemp("", "ff-card-")
	require.NoError(t, err)
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	socket, stop := launchCPPHost(t, dir)
	client := New(socket)
	defer func() { _ = client.Close() }()
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	work := map[string]any{"source": "https://example.org/work", "title": "Publisher"}
	list := map[string]any{"items": []any{work, work}}
	card := func(title string) map[string]any {
		return map[string]any{"title": title, "artists": "", "showExhibition": false, "duration": 7, "display": map[string]any{"userOverrides": false, "overridePermissions": map[string]any{"margin": true}, "scaling": "fill"}}
	}
	original := map[string]any{"id": "original", "sha256": strings.Repeat("b", 64), "verification": "valid"}
	plan := map[string]any{"version": 1, "original": original, "items": []any{card("First"), card("Second")}, "exhibition": "", "qrUrl": ""}
	params := map[string]any{"playlist": list, "playbackPlan": plan}
	require.NoError(t, client.Call(ctx, "playback.replace", params, nil, nil))
	check := func() Snapshot {
		state, err := client.SnapshotWithPlaylists(ctx)
		require.NoError(t, err)
		require.True(t, state.PlaybackPlanV1)
		require.Equal(t, "fill", state.Selected.Display.Scaling)
		require.False(t, state.Selected.Display.UserOverrides)
		var saved struct {
			Plan  json.RawMessage `json:"ffPlanV1"`
			Items []struct {
				Card struct{ Title string } `json:"ffWorkV1"`
			}
		}
		require.NoError(t, json.Unmarshal(state.Playlist, &saved))
		require.Equal(t, "valid", PlanOriginal(saved.Plan).Verification)
		require.Len(t, saved.Items, 2)
		require.Equal(t, "First", saved.Items[0].Card.Title)
		require.Equal(t, "Second", saved.Items[1].Card.Title)
		return state
	}
	before := check()
	badPermission := card("bad")
	badPermission["display"] = map[string]any{"userOverrides": false, "overridePermissions": map[string]any{"margin": 1}}
	badDuration := card("bad")
	badDuration["duration"] = -1
	for _, bad := range []any{[]any{card("one")}, []any{nil, card("two")}, []any{badPermission, card("two")}, []any{badDuration, card("two")}} {
		plan["items"] = bad
		require.Error(t, client.Call(ctx, "playback.replace", params, nil, nil))
		require.Equal(t, before.Generation, check().Generation)
	}
	stop()
	launchCPPHost(t, dir)
	require.NoError(t, client.Close())
	check()
}

func TestLegacyHostOmitsPlaybackPlan(t *testing.T) {
	client := New("")
	c, server := net.Pipe()
	client.connection = c
	defer func() { _ = client.Close() }()
	got := make(chan Request, 1)
	go func() {
		defer func() { _ = server.Close() }()
		defer close(got)
		hello := Hello{Version: 1, Instance: "host", Snapshot: Snapshot{Instance: "host", Generation: 3}}
		for _, result := range []any{hello, Receipt{Outcome: "accepted"}} {
			var request Request
			if ReadFrame(server, &request) != nil {
				return
			}
			if request.Method == "playback.replace" {
				got <- request
			}
			if WriteFrame(server, map[string]any{"v": Version, "id": request.ID, "result": result}) != nil {
				return
			}
		}
	}()
	params := map[string]any{"playlist": map[string]any{"title": "Work"}, "playbackPlan": map[string]any{"version": 1}}
	require.NoError(t, client.Call(t.Context(), "playback.replace", params, nil, nil))
	require.Equal(t, map[string]any{"playlist": params["playlist"]}, (<-got).Params)
	require.Contains(t, params, "playbackPlan")
}
