package status

import (
	"encoding/json"
	"testing"

	"go.uber.org/zap"
)

// feral-file#3597 part E: the send-on-change hash ignores runtime.media, so a
// status whose only change is the native host's sample times is not pushed
// again; any other change still is. The payload itself keeps media.
func TestComputeStatusHashIgnoresRuntimeMedia(t *testing.T) {
	s := &poller{logger: zap.NewNop()}
	idx0, idx1 := 0, 1
	status := func(index *int, media string) *PlayerStatus {
		ps := &PlayerStatus{Index: index, Runtime: &RuntimeStatus{Instance: "a", Host: "h"}}
		if media != "" {
			ps.Runtime.Media = json.RawMessage(media)
		}
		return ps
	}
	hash := func(v any) string {
		t.Helper()
		h, err := s.computeStatusHash(v)
		if err != nil {
			t.Fatal(err)
		}
		return h
	}

	base := status(&idx0, `{"t":1}`)
	if hash(base) != hash(status(&idx0, `{"t":2,"frames":9}`)) {
		t.Fatal("a media-only change changed the hash")
	}
	if hash(base) != hash(status(&idx0, "")) {
		t.Fatal("media appearing changed the hash")
	}
	if hash(base) == hash(status(&idx1, `{"t":1}`)) {
		t.Fatal("an index change did not change the hash")
	}
	changedRuntime := status(&idx0, `{"t":1}`)
	changedRuntime.Runtime.Instance = "b"
	if hash(base) == hash(changedRuntime) {
		t.Fatal("a change elsewhere in runtime did not change the hash")
	}
	// Hashing never edits what is sent.
	if string(base.Runtime.Media) != `{"t":1}` {
		t.Fatalf("payload media changed: %s", base.Runtime.Media)
	}
	// Other payload types hash as they are.
	if hash(map[string]any{"a": 1}) == hash(map[string]any{"a": 2}) {
		t.Fatal("non-player payloads must hash by content")
	}
}
