package arweave

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"sync"
	"time"

	"go.uber.org/zap"
)

// DefaultEndpoints are the nodes a device reads from when its config names
// none, fastest first as measured on 2026-12-16 (docs/arweave.md "Measured
// endpoints"): both answer all three verification endpoints. The order is a
// preference, not a trust ranking: a node cannot mislead the reader, only fail
// to answer (see the package comment). arweave.net is kept because it is the
// one gateway the device already knows (contentpath.Arweave). ar-io.dev
// answered the same endpoints on that day and is left out of the defaults only
// because it was dropped from the gateway fallback on 2026-11-06 (whole-file
// requests answered 402); it can be added through config.
var DefaultEndpoints = []string{"https://turbo-gateway.com", "https://arweave.net"}

// endpointCooldown is how long a node that failed is moved to the back.
const endpointCooldown = time.Minute

// Resolver reads ar:// works from a list of nodes, in order of preference.
type Resolver struct {
	nodes  []Node
	logger *zap.Logger

	mu      sync.Mutex
	cooling map[string]time.Time
	now     func() time.Time
}

// NewResolver builds a resolver over HTTP endpoints.
func NewResolver(endpoints []string, client *http.Client, logger *zap.Logger) *Resolver {
	if client == nil {
		client = NewHTTPClient(DefaultRequestTimeout)
	}
	nodes := make([]Node, 0, len(endpoints))
	for _, e := range endpoints {
		nodes = append(nodes, &HTTPNode{Base: e, Client: client})
	}
	return NewResolverFromNodes(nodes, logger)
}

// NewResolverFromNodes builds a resolver over any Nodes; tests use fakes.
func NewResolverFromNodes(nodes []Node, logger *zap.Logger) *Resolver {
	if logger == nil {
		logger = zap.NewNop()
	}
	return &Resolver{nodes: nodes, logger: logger, cooling: map[string]time.Time{}, now: time.Now}
}

// MergeEndpoints returns override when it names any node, else the defaults.
func MergeEndpoints(override []string, logger *zap.Logger) []string {
	if len(override) > 0 {
		return override
	}
	return DefaultEndpoints
}

// order puts nodes that are not cooling down first, otherwise in list order.
func (r *Resolver) order() []Node {
	r.mu.Lock()
	defer r.mu.Unlock()
	now := r.now()
	var warm, cold []Node
	for _, n := range r.nodes {
		if until, ok := r.cooling[n.Endpoint()]; ok && now.Before(until) {
			cold = append(cold, n)
		} else {
			warm = append(warm, n)
		}
	}
	return append(warm, cold...)
}

func (r *Resolver) cool(n Node) {
	r.mu.Lock()
	r.cooling[n.Endpoint()] = r.now().Add(endpointCooldown)
	r.mu.Unlock()
}

// Resolve reads and verifies one transaction. Answers about the work
// (ErrNotFound from every node that answered, ErrTooLarge, ErrUnsupported)
// end the read; a node that fails or fails verification is cooled and the
// next is tried. A node that serves a bad proof is logged as such: it is
// evidence, not just an outage.
func (r *Resolver) Resolve(ctx context.Context, req Request) (*Work, error) {
	if len(r.nodes) == 0 {
		return nil, fmt.Errorf("%w: no node configured", ErrUnsupported)
	}
	var errs []error
	notFound, tooLarge := 0, 0
	for _, n := range r.order() {
		work, err := r.readFrom(ctx, n, req)
		if err == nil {
			return work, nil
		}
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		switch {
		case errors.Is(err, errClaimedTooLarge):
			tooLarge++
		case errors.Is(err, ErrTooLarge), errors.Is(err, ErrUnsupported):
			// A fact about the (verified) header, true on every node.
			return nil, err
		case errors.Is(err, errMissing):
			notFound++
		case errors.Is(err, ErrBadProof):
			r.logger.Warn("arweave: node served bytes that do not verify; not used",
				zap.String("endpoint", n.Endpoint()), zap.String("tx", req.TxID), zap.Error(err))
			r.cool(n)
		default:
			r.cool(n)
		}
		errs = append(errs, fmt.Errorf("%s: %w", n.Endpoint(), err))
	}
	if tooLarge > 0 && tooLarge+notFound == len(errs) {
		return nil, fmt.Errorf("%w: %w", ErrTooLarge, errors.Join(errs...))
	}
	if notFound == len(errs) {
		return nil, fmt.Errorf("%w (neither a layer-1 transaction nor an indexed data item): %w", ErrNotFound, errors.Join(errs...))
	}
	return nil, fmt.Errorf("arweave: every node failed: %w", errors.Join(errs...))
}

// readItem reads and verifies one ANS-104 data item from one node. The data
// size GraphQL states is untrusted and only saves a pointless download; the
// cap is enforced on the bytes actually read.
func (r *Resolver) readItem(ctx context.Context, n Node, req Request) (*Work, error) {
	raw, err := n.Item(ctx, req.TxID)
	if err != nil {
		return nil, err
	}
	f, err := parseItemFields(raw)
	if err != nil {
		return nil, err
	}
	if size, err := strconv.ParseInt(f.Data.Size, 10, 64); err == nil && size > MaxWorkBytes {
		return nil, fmt.Errorf("%w: %d bytes, over %d", errClaimedTooLarge, size, MaxWorkBytes)
	}
	data, err := n.Data(ctx, req.TxID, MaxWorkBytes)
	if err != nil {
		return nil, err
	}
	if int64(len(data)) > MaxWorkBytes {
		return nil, fmt.Errorf("%w: over %d bytes", errClaimedTooLarge, MaxWorkBytes)
	}
	tags, err := VerifyItem(req.TxID, f, data)
	if err != nil {
		return nil, err
	}
	if err := refusedByTags(tags); err != nil {
		return nil, err
	}
	if len(data) == 0 {
		return nil, fmt.Errorf("%w: the item carries no data", ErrNotFound)
	}
	return &Work{TxID: req.TxID, Body: data, ContentType: ContentTypeFromTags(tags), ReadFrom: n.Endpoint()}, nil
}

// errClaimedTooLarge is a node's unverified word that an item is over the cap.
// Unlike a signed data_size it does not end the read: the next node is asked,
// without cooling this one, and only if none does better is it ErrTooLarge.
var errClaimedTooLarge = fmt.Errorf("%w (as the node says)", ErrTooLarge)

// readFrom reads and verifies the whole transaction from one node.
func (r *Resolver) readFrom(ctx context.Context, n Node, req Request) (*Work, error) {
	raw, err := n.Header(ctx, req.TxID)
	if errors.Is(err, errMissing) {
		// Not a layer-1 transaction: most likely a bundled data item.
		return r.readItem(ctx, n, req)
	}
	if err != nil {
		return nil, err
	}
	h, err := VerifyHeader(req.TxID, raw)
	if err != nil {
		return nil, err
	}
	if err := refusedByTags(h.Tags); err != nil {
		return nil, err
	}
	if h.DataSize == 0 {
		return nil, fmt.Errorf("%w: the transaction carries no data", ErrNotFound)
	}
	// The size is signed, so it is checked before a single chunk is fetched.
	if h.DataSize > MaxWorkBytes {
		return nil, fmt.Errorf("%w: %d bytes, over %d", ErrTooLarge, h.DataSize, MaxWorkBytes)
	}
	end, size, err := n.Offset(ctx, req.TxID)
	if err != nil {
		return nil, err
	}
	if size != h.DataSize {
		return nil, fmt.Errorf("%w: offset says %d bytes, the signed header %d", ErrBadProof, size, h.DataSize)
	}
	start := end - size + 1
	body := make([]byte, 0, h.DataSize)
	for cur := int64(0); cur < h.DataSize; {
		path, chunk, err := n.Chunk(ctx, start+cur)
		if err != nil {
			return nil, fmt.Errorf("chunk at %d: %w", cur, err)
		}
		p, err := VerifyChunk(h, cur, path, chunk)
		if err != nil {
			return nil, fmt.Errorf("chunk at %d: %w", cur, err)
		}
		body = append(body, chunk...)
		cur = p.Right
	}
	return &Work{TxID: req.TxID, Body: body, ContentType: ContentTypeFromTags(h.Tags), ReadFrom: n.Endpoint()}, nil
}
