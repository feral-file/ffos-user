package statusform

import (
	"encoding/json"
	"testing"
	"time"
)

func TestSummary(t *testing.T) {
	cases := []struct {
		name string
		in   string
		want string
	}{
		{
			name: "drops the list members and keeps the rest",
			in:   `{"index":3,"items":[{"id":"a"}],"mediaHealth":[{"state":"ok"}],"playlist":{},"playlistSummary":{"itemCount":1},"currentItem":{"id":"a"},"currentItemHealth":{"state":"ok"},"isPaused":false}`,
			want: `{"currentItem":{"id":"a"},"currentItemHealth":{"state":"ok"},"index":3,"isPaused":false,"playlistSummary":{"itemCount":1}}`,
		},
		{
			name: "error envelope is unchanged",
			in:   `{"ok":false,"error":"boom"}`,
			want: `{"ok":false,"error":"boom"}`,
		},
		{
			name: "nothing playing is unchanged",
			in:   `{"index":null,"playlistSummary":null}`,
			want: `{"index":null,"playlistSummary":null}`,
		},
		{name: "null", in: `null`, want: `null`},
		{name: "empty", in: ``, want: ``},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := Summary(json.RawMessage(tc.in))
			if err != nil {
				t.Fatalf("Summary: %v", err)
			}
			if string(got) != tc.want {
				t.Fatalf("Summary = %s, want %s", got, tc.want)
			}
		})
	}
}

func TestSummary_MalformedObject(t *testing.T) {
	if _, err := Summary(json.RawMessage(`{"items":`)); err == nil {
		t.Fatal("Summary accepted a truncated object")
	}
}

func TestRegistry(t *testing.T) {
	now := time.Unix(1_700_000_000, 0)
	r := NewRegistry(func() time.Time { return now })

	if r.Summary("a") {
		t.Fatal("a controller that never opted in receives the summary form")
	}
	if ttl := r.Set("a", FormSummary); ttl != TTL {
		t.Fatalf("Set(summary) ttl = %v, want %v", ttl, TTL)
	}
	if !r.Summary("a") || r.Summary("b") {
		t.Fatal("opt-in is not per controller")
	}

	// Renewal pushes the expiry out from the renewal time.
	now = now.Add(TTL - time.Minute)
	r.Set("a", FormSummary)
	now = now.Add(TTL - time.Second)
	if !r.Summary("a") {
		t.Fatal("renewed opt-in lapsed early")
	}
	now = now.Add(time.Second)
	if r.Summary("a") {
		t.Fatal("opt-in held past its expiry")
	}

	// "full" cancels at once.
	r.Set("b", FormSummary)
	if ttl := r.Set("b", FormFull); ttl != 0 || r.Summary("b") {
		t.Fatalf("Set(full) ttl = %v, summary = %v", ttl, r.Summary("b"))
	}
}

func TestRegistry_PrunesExpired(t *testing.T) {
	now := time.Unix(1_700_000_000, 0)
	r := NewRegistry(func() time.Time { return now })
	r.Set("old", FormSummary)
	now = now.Add(TTL)
	r.Set("new", FormSummary)
	if _, ok := r.expiry["old"]; ok {
		t.Fatal("an expired opt-in was kept")
	}
}

func TestRegistry_NilAndEmpty(t *testing.T) {
	var r *Registry
	if r.Summary("a") || r.Set("a", FormSummary) != 0 {
		t.Fatal("a nil registry must answer full for everyone")
	}
	live := NewRegistry(nil)
	if live.Set("", FormSummary) != 0 || live.Summary("") {
		t.Fatal("an empty controller id must never opt in")
	}
}

// The bounds are pinned against real sealed output elsewhere (control's
// TestStatusFormBoundsFitOneMessage for notifications, controlgate's
// TestSealedReplyAtBoundFitsOneMessage for replies). Here only their order:
// a reply carries one more base64 layer than a notification.
func TestSealedBoundsOrder(t *testing.T) {
	if MaxSealedReplyBodyBytes >= MaxSealedNotificationBodyBytes {
		t.Fatalf("reply bound %d not below notification bound %d", MaxSealedReplyBodyBytes, MaxSealedNotificationBodyBytes)
	}
}
