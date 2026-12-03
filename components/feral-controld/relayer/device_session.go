package relayer

import (
	"context"
	"encoding/json"
	"errors"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/gorilla/websocket"

	"github.com/feral-file/ffos-user/components/feral-controld/relaywire"
	"github.com/feral-file/ffos-user/components/feral-controld/wrapper"
)

type relaySourceKey struct{}
type relaySource struct {
	session *deviceSession
	peer    string
}
type relayPeer struct {
	sending  *sendSlot
	assembly relaywire.Assembler
}

// deviceSession owns routing for exactly one socket generation. Command replies
// carry that generation in context so reconnects never redirect an old response.
type deviceSession struct {
	conn    wrapper.WebSocketConn
	mu      sync.Mutex
	writeMu sync.Mutex
	// paceMu serializes paced writers (write) through their wait AND their
	// socket write, and guards nextWrite. The wait happens WITHOUT holding
	// writeMu, so an unpaced receipt (control) is never stuck behind another
	// frame's pacing delay. Lock order: paceMu, then writeMu.
	paceMu    sync.Mutex
	nextWrite time.Time
	// window is how many frames one transfer may have unacknowledged at a
	// relay recipient, from hello.limits (sendWindowFrom). Guarded by mu;
	// 0 (no hello seen) means 1.
	window       int
	peers        map[string]*relayPeer
	pending      map[string]chan error
	done         chan struct{}
	once         sync.Once
	onDisconnect func(Peer)
	// onDrop reports a request this session discarded; nil discards in silence.
	onDrop func(reason string, peer string)
}

func newDeviceSession(conn wrapper.WebSocketConn) *deviceSession {
	return &deviceSession{conn: conn, peers: map[string]*relayPeer{}, pending: map[string]chan error{}, done: make(chan struct{})}
}

func (s *deviceSession) close() {
	s.once.Do(func() {
		close(s.done)
		s.mu.Lock()
		ids := make([]string, 0, len(s.peers))
		for id := range s.peers {
			ids = append(ids, id)
		}
		unfinished := s.unfinishedLocked(ids)
		s.peers = make(map[string]*relayPeer)
		s.mu.Unlock()
		for _, id := range unfinished {
			s.dropped(dropUnfinished, id)
		}
		for _, id := range ids {
			s.disconnected(id)
		}
	})
}

// Reasons a v2 request is dropped before dispatch; see dropLog.
const (
	dropUnknownSource = "unknown source"
	dropBadFrame      = "malformed frame"
	dropBadChunk      = "malformed payload, or chunk out of order or expired"
	dropNotJSON       = "body is not JSON"
	dropReceiptFailed = "receipt could not be written"
	dropSessionClosed = "arrived as the connection closed"
	// The sender left, the socket closed, or the sender began another
	// transfer, with a chunked request part way in: what a page suspended
	// mid-send looks like from the device. A sender that stays connected and
	// sends nothing more is reported when it leaves, not when its transfer
	// expires.
	dropUnfinished = "chunked request left unfinished"
)

// unfinishedLocked lists the peers among ids holding a partial chunked
// request. The caller holds s.mu.
func (s *deviceSession) unfinishedLocked(ids []string) []string {
	var out []string
	for _, id := range ids {
		if peer := s.peers[id]; peer != nil {
			if _, _, partial := peer.assembly.Partial(); partial {
				out = append(out, id)
			}
		}
	}
	return out
}

func (s *deviceSession) dropped(reason, peer string) {
	if s.onDrop != nil {
		s.onDrop(reason, peer)
	}
}

func (s *deviceSession) disconnected(id string) {
	if s.onDisconnect != nil {
		s.onDisconnect(Peer{relaySource{s, id}})
	}
}

// write sends one relayed frame, paced below the relay's per-sender message
// and byte budgets (75% of 1 MiB/s, at most 50 frames/s) across every
// destination on this socket.
//
// Paced writers hold paceMu through their wait AND their socket write, and
// the next frame's earliest start is measured from when this write returned.
// Reserving start times up front and writing later is wrong: a slow socket
// write (kernel buffer full, or a receipt's write holding writeMu) lets the
// queued reservations expire, and the frames behind it then go out back to
// back once the socket frees, over the relay's shared budget, which refuses
// them with rate_limited and fails the transfer (sendParts). Frames of one
// transfer stay in order because one goroutine writes them one after another.
//
// A writer queued on paceMu cannot see s.done until it holds the lock; the
// wait in front of it is bounded by one pacing interval plus WRITE_WAIT.
func (s *deviceSession) write(kind int, body []byte) error {
	s.paceMu.Lock()
	defer s.paceMu.Unlock()
	if delay := time.Until(s.nextWrite); delay > 0 {
		timer := time.NewTimer(delay)
		defer timer.Stop()
		select {
		case <-timer.C:
		case <-s.done:
			return ErrNotConnected
		}
	}
	err := s.writeNow(kind, body)
	s.nextWrite = time.Now().Add(paceInterval(len(body)))
	return err
}

// paceInterval is the gap a paced frame of n bytes reserves after it: the
// longer of the 50 frames/s cap and n bytes at 750,000 B/s.
func paceInterval(n int) time.Duration {
	return max(20*time.Millisecond, time.Duration(n)*time.Second/750000)
}

// writeNow writes one WebSocket message with no pacing. gorilla allows one
// concurrent writer, which writeMu provides.
func (s *deviceSession) writeNow(kind int, body []byte) error {
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	if err := s.conn.SetWriteDeadline(time.Now().Add(WRITE_WAIT)); err != nil {
		return err
	}
	return s.conn.WriteMessage(kind, body)
}

// control writes a transport control (a receipt) unpaced. The relay does not
// charge ACKs against a sender's budgets (ff-relayer docs/transport-v2.md),
// and pacing them only delayed the sender's next frame: a receipt queued
// behind an outgoing status push held the phone's request transfer for the
// push's whole pacing interval (feral-file#3597 part E). Receipts are bounded
// by the inbound frames they answer, which the relay itself rate-limits.
func (s *deviceSession) control(value any) error {
	body, err := json.Marshal(value)
	if err != nil {
		return err
	}
	return s.writeNow(websocket.TextMessage, body)
}

// receive handles transport controls separately from unchanged application JSON.
// The caller is the sole reader, including chunk assembly ownership.
func (s *deviceSession) receive(kind int, body []byte) ([]byte, string, error) {
	if kind == websocket.TextMessage {
		var event struct {
			Type         string   `json:"type"`
			ConnectionID string   `json:"connectionId"`
			Peers        []string `json:"peers"`
			ID           string   `json:"id"`
			From         string   `json:"from"`
			To           string   `json:"to"`
			Code         string   `json:"code"`
			Limits       struct {
				PerSourceMessages int `json:"perSourceMessages"`
			} `json:"limits"`
		}
		if err := json.Unmarshal(body, &event); err != nil {
			return nil, "", err
		}
		if event.Type == "peer_disconnected" {
			s.mu.Lock()
			unfinished := s.unfinishedLocked([]string{event.ConnectionID})
			delete(s.peers, event.ConnectionID)
			s.mu.Unlock()
			for _, id := range unfinished {
				s.dropped(dropUnfinished, id)
			}
			s.disconnected(event.ConnectionID)
			return nil, "", nil
		}
		s.mu.Lock()
		defer s.mu.Unlock()
		add := func(id string) {
			if id != "" && s.peers[id] == nil && len(s.peers) < 36 {
				s.peers[id] = &relayPeer{sending: &sendSlot{}}
			}
		}
		switch event.Type {
		case "hello":
			s.window = sendWindowFrom(event.Limits.PerSourceMessages)
			for _, id := range event.Peers {
				add(id)
			}
		case "peer_connected":
			add(event.ConnectionID)
		case "ack":
			if ch := s.pending[event.From+":"+event.ID]; ch != nil {
				select {
				case ch <- nil:
				default:
				}
			}
		case "error":
			if ch := s.pending[event.To+":"+event.ID]; ch != nil {
				select {
				case ch <- errors.New("relay: " + event.Code):
				default:
				}
			}
		}
		return nil, "", nil
	}
	h, payload, err := relaywire.Decode(body)
	if err != nil {
		s.dropped(dropBadFrame, "")
		return nil, "", err
	}
	// Receipt credit belongs to transport, even when application data is invalid.
	if err = s.control(map[string]string{"type": "ack", "from": h.From, "id": h.ID}); err != nil {
		s.dropped(dropReceiptFailed, h.From)
		return nil, "", err
	}
	// The peer is looked up after the receipt, and the assembly changed, under
	// s.mu: close and peer_disconnected clear s.peers and read assemblies from
	// other goroutines, and the receipt write can outlast either. A frame that
	// lost that race must not land in an assembly nobody reads again.
	s.mu.Lock()
	peer := s.peers[h.From]
	if peer == nil {
		s.mu.Unlock()
		select {
		case <-s.done:
			s.dropped(dropSessionClosed, h.From)
			return nil, "", ErrNotConnected
		default:
		}
		s.dropped(dropUnknownSource, h.From)
		return nil, "", errors.New("unknown relay source")
	}
	complete, err := peer.assembly.Add(payload, time.Now())
	replaced := peer.assembly.TakeReplaced()
	s.mu.Unlock()
	if replaced {
		s.dropped(dropUnfinished, h.From)
	}
	if err != nil {
		s.dropped(dropBadChunk, h.From)
		return nil, "", err
	}
	return complete, h.From, nil
}

// send requires explicit source context; notifications use verified Peer
// bindings. Everything sent this way answers a request, so it takes the
// peer's send slot as a reply. Transport ACKs release bounded credit, not
// command success.
func (s *deviceSession) send(ctx context.Context, body []byte) error {
	if source, ok := ctx.Value(relaySourceKey{}).(relaySource); ok {
		if source.session != s {
			return errors.New("relay connection changed")
		}
		return s.sendPeer(ctx, source.peer, body, true)
	}
	return errors.New("v2 send requires an explicit peer")
}

// sendPeer sends one application message to one peer, split into relay
// chunks. reply selects the send slot's priority: see sendSlot.
func (s *deviceSession) sendPeer(parent context.Context, to string, body []byte, reply bool) error {
	budget := 30 * time.Second
	if len(body) > relaywire.ChunkBytes {
		budget = 180 * time.Second
	}
	ctx, cancel := context.WithTimeout(parent, budget)
	defer cancel()
	s.mu.Lock()
	peer := s.peers[to]
	window := max(1, s.window)
	s.mu.Unlock()
	if peer == nil {
		return errors.New("relay peer disconnected")
	}
	if err := peer.sending.acquire(ctx, s.done, reply); err != nil {
		return err
	}
	defer peer.sending.release()
	parts, err := relaywire.Split(uuid.NewString(), body)
	if err != nil {
		return err
	}
	return s.sendParts(ctx, to, parts, window)
}

// sendWindowFrom is how many chunks of one transfer the device keeps
// unacknowledged at a recipient: min(2, hello.limits.perSourceMessages)
// (feral-file#3597 part F). The relay refuses a source's frame with
// `backpressure` once perSourceMessages of its frames to that recipient are
// unacknowledged, so the window never exceeds what the relay announced. A
// hello without limits (an older relay) keeps the one-at-a-time send that
// was always safe. Two, not perSourceMessages: the recipient's shared
// pendingMessages/pendingBytes window also serves other sources, and two
// frames already hide one round trip, which is the whole gain.
func sendWindowFrom(perSourceMessages int) int {
	return max(1, min(2, perSourceMessages))
}

// inflightFrame is one written chunk awaiting its relay receipt.
type inflightFrame struct {
	key      string
	ack      chan error
	deadline time.Time
}

// sendParts writes parts in order with at most window of them unacknowledged.
// Any refusal or timeout fails the whole transfer: the recipient's assembler
// drops the partial message, and the caller sees an error as it always did.
// Order holds because one goroutine writes every part and the relay keeps
// per-source order to one recipient.
func (s *deviceSession) sendParts(ctx context.Context, to string, parts [][]byte, window int) error {
	inflight := make([]inflightFrame, 0, window)
	defer func() {
		s.mu.Lock()
		for _, f := range inflight {
			delete(s.pending, f.key)
		}
		s.mu.Unlock()
	}()
	for _, part := range parts {
		if len(inflight) == window {
			if err := s.awaitReceipt(ctx, inflight[0]); err != nil {
				return err
			}
			inflight = inflight[1:]
		}
		f, err := s.writeFrame(to, part)
		if f.key != "" {
			inflight = append(inflight, f)
		}
		if err != nil {
			return err
		}
	}
	for len(inflight) > 0 {
		if err := s.awaitReceipt(ctx, inflight[0]); err != nil {
			return err
		}
		inflight = inflight[1:]
	}
	return nil
}

// writeFrame registers a receipt slot for one chunk and writes it. A frame
// with a key is registered even when the write fails, so the caller's cleanup
// removes it.
func (s *deviceSession) writeFrame(to string, body []byte) (inflightFrame, error) {
	id := uuid.NewString()
	frame, err := relaywire.Encode(relaywire.Header{Version: 2, ID: id, To: to}, body)
	if err != nil {
		return inflightFrame{}, err
	}
	f := inflightFrame{key: to + ":" + id, ack: make(chan error, 1)}
	s.mu.Lock()
	s.pending[f.key] = f.ack
	s.mu.Unlock()
	if err = s.write(websocket.BinaryMessage, frame); err != nil {
		return f, err
	}
	f.deadline = time.Now().Add(5 * time.Second)
	return f, nil
}

// awaitReceipt waits for one frame's relay ACK, or its refusal, until five
// seconds after the frame was written. Its receipt slot is released either
// way; sendParts releases only the frames never awaited.
func (s *deviceSession) awaitReceipt(ctx context.Context, f inflightFrame) error {
	defer func() { s.mu.Lock(); delete(s.pending, f.key); s.mu.Unlock() }()
	timer := time.NewTimer(time.Until(f.deadline))
	defer timer.Stop()
	select {
	case err := <-f.ack:
		return err
	case <-ctx.Done():
		return ctx.Err()
	case <-s.done:
		return ErrNotConnected
	case <-timer.C:
		return errors.New("relay receipt timeout")
	}
}
