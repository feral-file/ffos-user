package relayer

import (
	"context"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gorilla/websocket"

	"github.com/feral-file/ffos-user/components/feral-controld/relaywire"
)

// feral-file#3597 part E: a reply takes the per-peer slot ahead of queued
// notifications, never ahead of the holder; within a priority, arrival order.
func TestSendSlotRepliesGoFirst(t *testing.T) {
	var q sendSlot
	ctx := context.Background()
	done := make(chan struct{})
	if err := q.acquire(ctx, done, false); err != nil { // a push is being sent
		t.Fatal(err)
	}
	order := make(chan string, 3)
	start := func(name string, reply bool) {
		queued := make(chan struct{})
		go func() {
			go func() { time.Sleep(20 * time.Millisecond); close(queued) }()
			if err := q.acquire(ctx, done, reply); err != nil {
				t.Error(err)
				return
			}
			order <- name
			q.release()
		}()
		<-queued
	}
	start("push-1", false)
	start("push-2", false)
	start("reply", true)
	q.release()
	for _, want := range []string{"reply", "push-1", "push-2"} {
		select {
		case got := <-order:
			if got != want {
				t.Fatalf("got %s, want %s", got, want)
			}
		case <-time.After(2 * time.Second):
			t.Fatalf("waiting for %s", want)
		}
	}
	// Free again: the next caller takes it at once.
	if err := q.acquire(ctx, done, false); err != nil {
		t.Fatal(err)
	}
	q.release()
}

// A waiter that gives up holds nothing, and the slot still reaches the next.
func TestSendSlotCanceledWaiterPassesOn(t *testing.T) {
	var q sendSlot
	done := make(chan struct{})
	if err := q.acquire(context.Background(), done, false); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	gaveUp := make(chan error, 1)
	go func() { gaveUp <- q.acquire(ctx, done, true) }()
	time.Sleep(20 * time.Millisecond)
	cancel()
	if err := <-gaveUp; err == nil {
		t.Fatal("canceled waiter got the slot")
	}
	got := make(chan error, 1)
	go func() { got <- q.acquire(context.Background(), done, false) }()
	time.Sleep(20 * time.Millisecond)
	q.release()
	select {
	case err := <-got:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("slot lost after a canceled waiter")
	}
}

// feral-file#3597 part F: the window is min(2, hello.limits.perSourceMessages),
// and one when the relay announced nothing.
func TestSendWindowFrom(t *testing.T) {
	for in, want := range map[int]int{-1: 1, 0: 1, 1: 1, 2: 2, 8: 2} {
		if got := sendWindowFrom(in); got != want {
			t.Errorf("sendWindowFrom(%d) = %d, want %d", in, got, want)
		}
	}
}

// windowRig is a session with one peer whose written frames a test reads and
// acknowledges by hand.
type windowRig struct {
	t    *testing.T
	s    *deviceSession
	conn *fakeShedConn
	seen int
}

func newWindowRig(t *testing.T, hello string) *windowRig {
	t.Helper()
	conn := &fakeShedConn{onWrite: make(chan struct{}, 64)}
	s := newDeviceSession(conn)
	t.Cleanup(s.close)
	if _, _, err := s.receive(websocket.TextMessage, []byte(hello)); err != nil {
		t.Fatal(err)
	}
	return &windowRig{t: t, s: s, conn: conn}
}

// nextFrame waits for the next binary frame and returns its relay id.
func (r *windowRig) nextFrame() string {
	r.t.Helper()
	deadline := time.After(3 * time.Second)
	for {
		if r.seen < r.conn.writeCount() {
			body := r.conn.writeAt(r.seen)
			r.seen++
			h, _, err := relaywire.Decode(body)
			if err != nil {
				continue // a receipt (text) the session wrote
			}
			return h.ID
		}
		select {
		case <-r.conn.onWrite:
		case <-deadline:
			r.t.Fatal("no frame written")
		}
	}
}

// noFrame asserts nothing more is written for a while: the window is full.
func (r *windowRig) noFrame() {
	r.t.Helper()
	time.Sleep(250 * time.Millisecond)
	if r.seen != r.conn.writeCount() {
		r.t.Fatal("a frame was written past the window")
	}
}

func (r *windowRig) event(json string) {
	r.t.Helper()
	if _, _, err := r.s.receive(websocket.TextMessage, []byte(json)); err != nil {
		r.t.Fatal(err)
	}
}

func (r *windowRig) send(reply bool) chan error {
	done := make(chan error, 1)
	// Four chunks.
	body := []byte(`{"m":"` + strings.Repeat("x", 3*relaywire.ChunkBytes) + `"}`)
	go func() { done <- r.s.sendPeer(context.Background(), "controller-a", body, reply) }()
	return done
}

func TestDeviceSessionSendsTwoChunksInFlight(t *testing.T) {
	r := newWindowRig(t, `{"type":"hello","peers":["controller-a"],"limits":{"perSourceMessages":2}}`)
	done := r.send(false)
	first, second := r.nextFrame(), r.nextFrame()
	r.noFrame()
	r.event(`{"type":"ack","from":"controller-a","id":"` + first + `"}`)
	third := r.nextFrame()
	r.noFrame()
	r.event(`{"type":"ack","from":"controller-a","id":"` + second + `"}`)
	fourth := r.nextFrame()
	r.event(`{"type":"ack","from":"controller-a","id":"` + third + `"}`)
	r.event(`{"type":"ack","from":"controller-a","id":"` + fourth + `"}`)
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	r.s.mu.Lock()
	defer r.s.mu.Unlock()
	if n := len(r.s.pending); n != 0 {
		t.Fatalf("%d receipt slots left registered", n)
	}
}

// A relay without limits in hello (older ff-relayer) keeps one in flight.
func TestDeviceSessionWithoutLimitsSendsOneChunkAtATime(t *testing.T) {
	r := newWindowRig(t, `{"type":"hello","peers":["controller-a"]}`)
	done := r.send(true)
	first := r.nextFrame()
	r.noFrame()
	r.event(`{"type":"ack","from":"controller-a","id":"` + first + `"}`)
	for range 3 {
		r.event(`{"type":"ack","from":"controller-a","id":"` + r.nextFrame() + `"}`)
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}

// A refused chunk fails the whole transfer, even with another in flight, and
// leaves no receipt slot behind.
func TestDeviceSessionRefusedChunkFailsTransfer(t *testing.T) {
	r := newWindowRig(t, `{"type":"hello","peers":["controller-a"],"limits":{"perSourceMessages":2}}`)
	done := r.send(false)
	first, _ := r.nextFrame(), r.nextFrame()
	r.event(`{"type":"error","code":"backpressure","id":"` + first + `","to":"controller-a"}`)
	select {
	case err := <-done:
		if err == nil || !strings.Contains(err.Error(), "backpressure") {
			t.Fatalf("err = %v, want the relay's refusal", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("transfer did not fail")
	}
	r.s.mu.Lock()
	defer r.s.mu.Unlock()
	if n := len(r.s.pending); n != 0 {
		t.Fatalf("%d receipt slots left registered", n)
	}
}

// feral-file#3597 part E: a receipt is written at once, not after the pacing
// delay an outgoing frame reserved.
func TestDeviceSessionReceiptsAreNotPaced(t *testing.T) {
	r := newWindowRig(t, `{"type":"hello","peers":["controller-a"]}`)
	r.s.paceMu.Lock()
	r.s.nextWrite = time.Now().Add(time.Hour)
	r.s.paceMu.Unlock()
	start := time.Now()
	if err := r.s.control(map[string]string{"type": "ack", "from": "controller-a", "id": "x"}); err != nil {
		t.Fatal(err)
	}
	if waited := time.Since(start); waited > time.Second {
		t.Fatalf("receipt waited %v behind pacing", waited)
	}
}

// stallConn stalls its first write, as a full kernel send buffer would, and
// records when each write reached the socket.
type stallConn struct {
	fakeShedConn
	stall time.Duration
	tmu   sync.Mutex
	at    []time.Time
}

func (c *stallConn) WriteMessage(kind int, data []byte) error {
	c.tmu.Lock()
	first := len(c.at) == 0
	c.at = append(c.at, time.Now())
	c.tmu.Unlock()
	if first {
		time.Sleep(c.stall)
	}
	return c.fakeShedConn.WriteMessage(kind, data)
}

// PR #520 review: a stalled socket write must not let the paced frames
// queued behind it burst once it frees. Every paced frame after the stall
// starts at least one pacing interval after the previous write returned.
func TestDeviceSessionPacingSurvivesStalledWrite(t *testing.T) {
	conn := &stallConn{stall: 300 * time.Millisecond}
	s := newDeviceSession(conn)
	body := make([]byte, 64<<10)
	interval := paceInterval(len(body))

	const writers = 4
	var wg sync.WaitGroup
	for range writers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if err := s.write(websocket.BinaryMessage, body); err != nil {
				t.Error(err)
			}
		}()
	}
	wg.Wait()

	conn.tmu.Lock()
	defer conn.tmu.Unlock()
	if len(conn.at) != writers {
		t.Fatalf("wrote %d frames, want %d", len(conn.at), writers)
	}
	// The first write returned after the stall; each later write follows the
	// previous one's return by at least the interval.
	prevEnd := conn.at[0].Add(conn.stall)
	for i, at := range conn.at[1:] {
		if gap := at.Sub(prevEnd); gap < interval-5*time.Millisecond {
			t.Fatalf("frame %d started %v after the previous write returned, want >= %v", i+1, gap, interval)
		}
		prevEnd = at
	}
}
