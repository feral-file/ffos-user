package relayer

import (
	"context"
	"slices"
	"sync"
)

// sendSlot is one peer's one-message-at-a-time send slot. A relayed message is
// many chunks, and two messages to one peer must not interleave their chunks,
// so only the slot's holder sends to that peer.
//
// Replies go ahead of queued notifications (feral-file#3597 part E): with a
// status push every 5 s, a reply queued behind pushes waited for each of them
// in turn, and the phone saw the delay as a slow command. A reply never
// interrupts the message being sent, so the worst case is one push, not a
// queue of them. Within a priority, waiters are served in arrival order.
//
// Invariant: busy is false only while both queues are empty. release hands
// the slot straight to the next waiter (busy stays true), so a newcomer can
// never jump the queue between a release and the waiter waking.
type sendSlot struct {
	mu      sync.Mutex
	busy    bool
	replies []chan struct{}
	pushes  []chan struct{}
}

// acquire takes the slot, waiting behind earlier holders. reply selects the
// priority. On ctx or done, it returns the error and holds nothing.
func (q *sendSlot) acquire(ctx context.Context, done <-chan struct{}, reply bool) error {
	q.mu.Lock()
	if !q.busy {
		q.busy = true
		q.mu.Unlock()
		return nil
	}
	turn := make(chan struct{})
	if reply {
		q.replies = append(q.replies, turn)
	} else {
		q.pushes = append(q.pushes, turn)
	}
	q.mu.Unlock()

	var err error
	select {
	case <-turn:
		return nil
	case <-ctx.Done():
		err = ctx.Err()
	case <-done:
		err = ErrNotConnected
	}
	q.mu.Lock()
	removed := q.removeLocked(turn)
	q.mu.Unlock()
	if !removed {
		// release handed us the slot as we gave up: pass it on.
		q.release()
	}
	return err
}

// release hands the slot to the next waiter, replies first, or frees it.
func (q *sendSlot) release() {
	q.mu.Lock()
	defer q.mu.Unlock()
	var next chan struct{}
	switch {
	case len(q.replies) > 0:
		next, q.replies = q.replies[0], q.replies[1:]
	case len(q.pushes) > 0:
		next, q.pushes = q.pushes[0], q.pushes[1:]
	default:
		q.busy = false
		return
	}
	close(next)
}

// removeLocked drops a waiter that gave up; false means it was already
// handed the slot.
func (q *sendSlot) removeLocked(turn chan struct{}) bool {
	if i := slices.Index(q.replies, turn); i >= 0 {
		q.replies = slices.Delete(q.replies, i, i+1)
		return true
	}
	if i := slices.Index(q.pushes, turn); i >= 0 {
		q.pushes = slices.Delete(q.pushes, i, i+1)
		return true
	}
	return false
}
