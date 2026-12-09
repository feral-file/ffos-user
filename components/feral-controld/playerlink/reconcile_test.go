package playerlink

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"go.uber.org/zap"
)

type watchFeed struct{ updates chan SnapshotDelivery }

func (w *watchFeed) Watch(ctx context.Context, send func(SnapshotDelivery)) error {
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case d := <-w.updates:
			send(d)
		}
	}
}
func TestReconcileOnlyRuntimeChangesAndJoinsWatch(t *testing.T) {
	w := &watchFeed{updates: make(chan SnapshotDelivery)}
	r := &Reconciler{Source: w, Logger: zap.NewNop()}
	steps := make(chan uint64, 4)
	r.RegisterReconciler("device-intent", func(context.Context) { steps <- r.Generation() })
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { r.Run(ctx); close(done) }()
	defer cancel()
	send := func(instance string, generation uint64) {
		w.updates <- SnapshotDelivery{Snapshot: Snapshot{Instance: instance, Generation: generation, Revision: 1, Host: "responsive"}}
	}
	send("one", 1)
	select {
	case n := <-steps:
		require.Equal(t, uint64(1), n)
	case <-time.After(time.Second):
		t.Fatal("missing initial reconcile")
	}
	send("one", 2)
	send("one", 3)
	select {
	case <-steps:
		t.Fatal("artwork changes must not reconcile playback")
	case <-time.After(20 * time.Millisecond):
	}
	send("two", 1)
	select {
	case n := <-steps:
		require.Equal(t, uint64(2), n)
	case <-time.After(time.Second):
		t.Fatal("missing restart reconcile")
	}
	cancel()
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("watch did not stop")
	}
}

// The presented hook is the status poller's cue that the work on screen
// changed. It must follow presentation only: an unrelated revision is not news
// for a controller, and a new instance is already covered by the steps.
func TestReconcilerPresentedHook(t *testing.T) {
	type delivery struct {
		instance  string
		presented string
		invalid   bool
		fires     bool
	}
	tests := []struct {
		name       string
		deliveries []delivery
	}{
		{name: "first snapshot of an instance is the steps' job", deliveries: []delivery{{instance: "one", presented: "a"}}},
		{name: "same work on new revisions", deliveries: []delivery{{instance: "one", presented: "a"}, {instance: "one", presented: "a"}}},
		{name: "next work presented", deliveries: []delivery{{instance: "one", presented: "a"}, {instance: "one", presented: "b", fires: true}, {instance: "one", presented: "b"}}},
		{name: "first presentation after an idle start", deliveries: []delivery{{instance: "one"}, {instance: "one", presented: "a", fires: true}}},
		{name: "presentation removed", deliveries: []delivery{{instance: "one", presented: "a"}, {instance: "one", fires: true}}},
		{name: "host restart with another work", deliveries: []delivery{{instance: "one", presented: "a"}, {instance: "two", presented: "b"}}},
		{name: "invalid snapshot is ignored", deliveries: []delivery{{instance: "one", presented: "a"}, {instance: "one", presented: "b", invalid: true}, {instance: "one", presented: "a"}}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			w := &watchFeed{updates: make(chan SnapshotDelivery)}
			r := &Reconciler{Source: w, Logger: zap.NewNop()}
			fired := make(chan struct{}, len(tt.deliveries))
			r.SetPresentedHook(func() { fired <- struct{}{} })
			ctx, cancel := context.WithCancel(context.Background())
			done := make(chan struct{})
			go func() { r.Run(ctx); close(done) }()
			defer func() { cancel(); <-done }()
			for i, d := range tt.deliveries {
				s := Snapshot{Instance: d.instance, Generation: 1, Revision: 1, Host: "responsive"}
				if d.presented != "" {
					s.Presented = &Occurrence{ID: d.presented, Generation: 1, Stage: "presented", NavigationCommitted: true}
					s.PresentedPlaylist = []byte(`{}`)
				}
				if d.invalid {
					s.Host = "unresponsive"
				}
				require.Equal(t, !d.invalid, s.Validate() == nil)
				w.updates <- SnapshotDelivery{Snapshot: s}
				// One delivery at a time: Run keeps only the newest pending
				// snapshot, so the outcome is awaited before the next is sent.
				select {
				case <-fired:
					require.True(t, d.fires, "delivery %d must not report a presentation change", i)
				case <-time.After(waitFor(d.fires)):
					require.False(t, d.fires, "delivery %d must report a presentation change", i)
				}
			}
		})
	}
}

func waitFor(expected bool) time.Duration {
	if expected {
		return time.Second
	}
	return 20 * time.Millisecond
}

// The host owns the displayAt clock; controld learns a cohort switched from a
// new schedule execution, once per execution, across host restarts.
func TestReconcilerScheduleHook(t *testing.T) {
	w := &watchFeed{updates: make(chan SnapshotDelivery)}
	r := &Reconciler{Source: w, Logger: zap.NewNop()}
	fired := make(chan struct{}, 4)
	r.SetScheduleHook(func() { fired <- struct{}{} })
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { r.Run(ctx); close(done) }()
	defer func() { cancel(); <-done }()

	for i, step := range []struct {
		instance, execution string
		fires               bool
	}{
		{"one", "", false},
		{"one", "midnight", true},
		{"one", "midnight", false},
		{"two", "midnight", false},
		{"two", "next-midnight", true},
	} {
		snapshot := Snapshot{Instance: step.instance, Generation: uint64(i + 1), Revision: 1, Host: "responsive"}
		if step.execution != "" {
			snapshot.ScheduleOutcome = &ScheduleOutcome{ID: step.execution}
		}
		w.updates <- SnapshotDelivery{Snapshot: snapshot}
		select {
		case <-fired:
			require.True(t, step.fires, "step %d fired", i)
		case <-time.After(50 * time.Millisecond):
			require.False(t, step.fires, "step %d did not fire", i)
		}
	}
}

// The execution arrives while the outgoing work can still be on screen, where a
// refresh refuses to act, so the hook runs again once the new cast owns it.
func TestReconcilerScheduleHookRetriesWhenTheNewCastIsPresented(t *testing.T) {
	w := &watchFeed{updates: make(chan SnapshotDelivery)}
	r := &Reconciler{Source: w, Logger: zap.NewNop()}
	fired := make(chan struct{}, 4)
	r.SetScheduleHook(func() { fired <- struct{}{} })
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { r.Run(ctx); close(done) }()
	defer func() { cancel(); <-done }()

	outgoing, incoming := false, true
	for i, step := range []struct {
		execution string
		owns      *bool
		fires     bool
	}{
		{"midnight", &outgoing, true},
		{"midnight", &outgoing, false},
		{"midnight", &incoming, true},
		{"midnight", &incoming, false},
		{"next-midnight", &incoming, true},
		{"next-midnight", &incoming, false},
	} {
		w.updates <- SnapshotDelivery{Snapshot: Snapshot{Instance: "one", Generation: 1, Revision: 1, Host: "responsive",
			Presented:         &Occurrence{ID: "work", Generation: 1, Stage: "presented", NavigationCommitted: true},
			PresentedPlaylist: json.RawMessage(`{}`), PresentedOwnsCast: step.owns,
			ScheduleOutcome: &ScheduleOutcome{ID: step.execution}}}
		select {
		case <-fired:
			require.True(t, step.fires, "step %d fired", i)
		case <-time.After(waitFor(step.fires)):
			require.False(t, step.fires, "step %d did not fire", i)
		}
	}
}
