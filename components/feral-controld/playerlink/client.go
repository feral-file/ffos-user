package playerlink

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net"
	"slices"
	"sync/atomic"
	"time"

	"github.com/google/uuid"
)

// Client orders operations from this controld instance. Each operation has a
// persistent connection and bounded handshake. Keeping the connection alive
// preserves held input across commands; disconnect releases it in the host.
// A transport timeout discards the stream and is never an automatic replay.
type ArtworkSources struct {
	BundleRoot   string   `json:"bundleRoot"`
	GatewayHosts []string `json:"gatewayHosts,omitempty"`
	UserAgent    string   `json:"userAgent,omitempty"`
	// Gateways are the ordered IPFS gateways (uarewrite.Policy.Gateways):
	// GatewayHosts' CID paths go to the first, and the player falls back
	// through the rest when one refuses a work.
	Gateways []string `json:"gateways,omitempty"`
}

type Client struct {
	// Sources is configured before starting the connectivity reconciler.
	Sources      *ArtworkSources
	Path         string
	Name         string
	lane         chan struct{}
	connection   net.Conn // protected by lane
	instance     string
	generation   uint64
	capabilities []string
	// frameLimit is what this connection may send: the player's maxFrameBytes
	// from hello, within MaxFrameBytes. Protected by lane.
	frameLimit int
	// limits is what the player last reported in hello, or ReleasedLimits. It
	// is read from other goroutines (the advertised status), hence atomic.
	limits atomic.Pointer[PlayerLimits]
	// versions overrides what hello offers. Nil means offeredVersions; tests
	// set it to speak as a released, version 1 only, controld.
	versions []int
	// documents caches what playlist.get returned, by digest. It has its own
	// lock because Snapshot reads it after the lane is released.
	documents documentCache
}

func New(path string) *Client {
	return &Client{Path: path, Name: "controld-" + uuid.NewString(), lane: make(chan struct{}, 1)}
}

type Hello struct {
	Version      int      `json:"version"`
	Instance     string   `json:"instance"`
	Snapshot     Snapshot `json:"snapshot"`
	Capabilities []string `json:"capabilities"`
	// MaxFrameBytes and Limits are what the player accepts (feral-file#3597
	// step 3). A player that predates step 3 reports a 4 MiB frame and no
	// limits; see frameLimitOf and limitsOf.
	MaxFrameBytes int           `json:"maxFrameBytes"`
	Limits        *PlayerLimits `json:"limits"`
}

// frameLimitOf is what a connection may send to the player that answered
// hello: its limit, never above this build's own.
func frameLimitOf(hello Hello) int {
	if hello.MaxFrameBytes <= 0 {
		return ReleasedFrameBytes
	}
	return min(hello.MaxFrameBytes, MaxFrameBytes)
}

// limitsOf is the player's caps, or the released ones when it reports none
// or nonsense.
func limitsOf(hello Hello) PlayerLimits {
	if hello.Limits == nil || hello.Limits.PlaylistItems <= 0 || hello.Limits.PlaylistBytes <= 0 {
		return ReleasedLimits
	}
	return *hello.Limits
}

// Limits returns the playlist caps of the player this client last negotiated
// with, and the released caps before any negotiation: until the player says
// otherwise, nothing larger may be promised to a sender.
func (c *Client) Limits() PlayerLimits {
	if limits := c.limits.Load(); limits != nil {
		return *limits
	}
	return ReleasedLimits
}

// Preconditions binds a mutation to the state on which the caller made its
// decision. Without it, mutations use the last generation observed by this
// command connection. A watch delivery does not silently update that fence.
type Preconditions struct {
	Instance           string
	Generation         uint64
	Revision           *uint64
	Key                string
	RequiredCapability string
}

func (c *Client) Call(ctx context.Context, method string, params, result any, expected *Preconditions) error {
	return c.exchangeAll(ctx, method, []any{params}, result, expected)
}

// CallEach sends one request per entry of params and then reads the replies
// in order, on one connection turn. The host handles up to eight buffered
// requests of a connection in one pass of its loop and replies only once a
// pass, so a gesture sent this way costs one pass rather than one per event:
// measured on an FF1, a pressed drag of eight events took 2 ms this way and
// 45 ms as eight calls, against a phone that sends a batch every 58 ms.
// Order is the host's read order. The first error ends the turn and always
// closes the connection, which releases any held key or button.
func (c *Client) CallEach(ctx context.Context, method string, params []any, expected *Preconditions) error {
	if len(params) == 0 {
		return nil
	}
	return c.exchangeAll(ctx, method, params, nil, expected)
}

// exchangeAll is one turn on the command connection. result receives the
// last reply; only Call, which sends a single request, passes one.
func (c *Client) exchangeAll(ctx context.Context, method string, all []any, result any, expected *Preconditions) (callErr error) {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	select {
	case c.lane <- struct{}{}:
		defer func() { <-c.lane }()
	case <-ctx.Done():
		return ctx.Err()
	}
	if c.connection == nil {
		dialer := net.Dialer{}
		connection, err := dialer.DialContext(ctx, "unix", c.Path)
		if err != nil {
			return fmt.Errorf("native player dial: %w", err)
		}
		if err := validatePeer(connection); err != nil {
			_ = connection.Close()
			return err
		}
		c.connection = connection
	}
	connection := c.connection
	defer func() {
		// After several requests an error can leave replies unread, so the
		// connection never survives one.
		if callErr != nil && (len(all) > 1 || !keepsConnection(callErr)) {
			_ = connection.Close()
			c.connection = nil
			c.instance = ""
		}
	}()
	deadline, _ := ctx.Deadline()
	if err := connection.SetDeadline(deadline); err != nil {
		return err
	}
	closed := make(chan struct{})
	stop := context.AfterFunc(ctx, func() { _ = connection.Close(); close(closed) })
	defer func() {
		// Wait for a cancellation callback already running before releasing the
		// lane; it must not close a connection after a later call has begun.
		if !stop() {
			<-closed
			c.connection = nil
			c.instance = ""
		}
	}()
	if c.instance == "" {
		var hello Hello
		if err := exchange(connection, Request{Version: Version, ID: uuid.NewString(), Method: "hello", Params: map[string]any{"client": c.Name, "versions": c.offered()}}, &hello); err != nil {
			return fmt.Errorf("native player negotiation: %w", err)
		}
		if !negotiable(hello.Version) || hello.Instance == "" || hello.Instance != hello.Snapshot.Instance || hello.Snapshot.Generation == 0 {
			return errors.New("native player returned inconsistent negotiation")
		}
		c.instance, c.generation = hello.Instance, hello.Snapshot.Generation
		c.capabilities = hello.Capabilities
		c.frameLimit = frameLimitOf(hello)
		limits := limitsOf(hello)
		c.limits.Store(&limits)
	}
	if expected != nil && expected.RequiredCapability != "" && !slices.Contains(c.capabilities, expected.RequiredCapability) {
		return &RemoteError{Code: "unsupported", Message: "native player lacks " + expected.RequiredCapability}
	}
	requests := make([]Request, 0, len(all))
	for _, params := range all {
		// Negotiate on this connection, including after a player restart.
		if p, ok := params.(map[string]any); ok && p["playbackPlan"] != nil && !slices.Contains(c.capabilities, "playback.plan.v1") {
			legacy := maps.Clone(p)
			delete(legacy, "playbackPlan")
			params = legacy
		}
		if method == "overlay.set" {
			if p, ok := params.(map[string]any); ok && p["owner"] == "setup" && !slices.Contains(c.capabilities, "overlay.setup.v1") {
				return &RemoteError{Code: "unsupported", Message: "native player lacks overlay.setup.v1"}
			}
		}
		if params == nil {
			params = map[string]any{}
		}
		request := Request{Version: Version, ID: uuid.NewString(), Method: method, Params: params, DeadlineMS: deadline.UnixMilli()}
		if !readOnly(method) {
			request.Instance = c.instance
			generation := c.generation
			request.Generation = &generation
			request.Key = uuid.NewString()
			if expected != nil {
				request.Instance, request.Generation, request.Revision = expected.Instance, &expected.Generation, expected.Revision
				// A caller's key names one request; a second would be its replay.
				if expected.Key != "" && len(all) == 1 {
					request.Key = expected.Key
				}
			}
		}
		requests = append(requests, request)
	}
	// Encode every request before writing any: one the player's frame limit
	// cannot carry is refused with nothing on the wire, so the connection, and
	// any input it holds, survives.
	bodies := make([][]byte, 0, len(requests))
	for _, request := range requests {
		body, err := marshalFrame(request)
		if err != nil {
			return fmt.Errorf("native player write: %w", err)
		}
		// Over the player's frame, or over this build's own: either way a
		// known refusal with nothing written, so the connection survives.
		if len(body) > c.frameLimit || len(body) > MaxFrameBytes {
			return ErrRequestTooLarge
		}
		bodies = append(bodies, body)
	}
	for _, body := range bodies {
		if err := writeFrame(connection, body); err != nil {
			return fmt.Errorf("native player write: %w", err)
		}
	}
	var raw json.RawMessage
	for _, request := range requests {
		raw = nil
		if err := readReply(connection, request, &raw); err != nil {
			return err
		}
		// A successful snapshot or mutation receipt advances the observed fence.
		// Other clients can still replace playback: stale_generation is surfaced to
		// the caller, never hidden by an automatic re-read and replay.
		var stamp struct {
			Instance   string  `json:"instance"`
			Generation *uint64 `json:"generation"`
		}
		if err := json.Unmarshal(raw, &stamp); err != nil {
			return err
		}
		if stamp.Instance != "" && stamp.Instance != c.instance {
			return errors.New("native player identity changed on a live connection")
		}
		if stamp.Generation != nil {
			if *stamp.Generation == 0 {
				return errors.New("native player returned an invalid generation")
			}
			c.generation = *stamp.Generation
		}
	}
	if result == nil {
		return nil
	}
	if err := json.Unmarshal(raw, result); err != nil {
		return err
	}
	if snapshot, ok := result.(*Snapshot); ok {
		snapshot.PlaybackPlanV1 = slices.Contains(c.capabilities, "playback.plan.v1")
	}
	return nil
}

func (c *Client) offered() []int {
	if c.versions != nil {
		return c.versions
	}
	return offeredVersions
}

// Close releases any held input and closes the connection after in-flight work.
func (c *Client) Close() error {
	c.lane <- struct{}{}
	defer func() { <-c.lane }()
	if c.connection == nil {
		return nil
	}
	err := c.connection.Close()
	c.connection = nil
	c.instance = ""
	return err
}

// keepsConnection reports a failure that leaves the stream usable. A
// playlist.get for a document the player has just replaced is an ordinary
// race, answered with a complete reply; closing the connection for it would
// force a renegotiation and, on a connection that holds input, release it.
func keepsConnection(err error) bool {
	// Refused locally before anything was written.
	if errors.Is(err, ErrRequestTooLarge) {
		return true
	}
	var remote *RemoteError
	return errors.As(err, &remote) && remote.Code == "unknown_playlist"
}

func readOnly(method string) bool {
	switch method {
	case "state.get", "health.get", "artworkPermissions.get", "policy.get", "history.list", "history.resolve", "playlist.get":
		return true
	default:
		return false
	}
}

func exchange(connection net.Conn, request Request, result any) error {
	if err := WriteFrame(connection, request); err != nil {
		return fmt.Errorf("native player write: %w", err)
	}
	return readReply(connection, request, result)
}

func readReply(connection net.Conn, request Request, result any) error {
	var response Response
	if err := ReadFrame(connection, &response); err != nil {
		return fmt.Errorf("native player read (outcome may be unknown): %w", err)
	}
	if response.Version != Version || response.ID != request.ID || (response.Error == nil) == (len(response.Result) == 0) {
		return errors.New("native player response envelope mismatch")
	}
	if response.Error != nil {
		return response.Error
	}
	if result == nil {
		return nil
	}
	return json.Unmarshal(response.Result, result)
}
