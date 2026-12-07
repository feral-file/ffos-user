package web3

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"math/big"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"go.uber.org/zap"
)

// Endpoints maps an EIP-155 chain id to the public nodes read from it, in
// order of preference.
type Endpoints map[uint64][]string

// DefaultEndpoints are the nodes a device reads from when its config names
// none: the same Ethereum and Base nodes the onchfs reader uses, each of
// which was checked on 2026-11-13 by reading a whole work through it
// (onchfs.DefaultEndpoints, docs/onchfs.md §3).
//
// Only these two chains are listed. ERC-4804 URLs can name any chain, but a
// chain with no node the device has read a work through is a chain it cannot
// serve, and guessing a public RPC for one would ship an unmeasured host of
// exactly the kind feral-file#3599 is about. A URL naming another chain is
// refused with an error that says so.
//
// Privacy: a node learns which contracts the device calls, as a gateway would
// learn which files it fetched. Feral File's own node is first where one
// exists.
var DefaultEndpoints = Endpoints{
	1:    {"https://rpc.feralfile.com", "https://ethereum-rpc.publicnode.com", "https://eth.drpc.org"},
	8453: {"https://mainnet.base.org", "https://base-rpc.publicnode.com", "https://base.drpc.org"},
}

// pinDepth is how far below a node's head a read is pinned. Public endpoints
// balance across nodes that can lag one another by a block or two; a block
// the second node has not seen yet would fail the confirmation.
const pinDepth = 3

// maxHeadSpread is how far apart two nodes' heads may be when they are the
// only two that answered, before the pin is refused. Real lag between public
// nodes is a block or two; 64 also keeps the lower pin well inside the 128
// blocks of state a non-archive node keeps, so the higher node can still
// serve it.
const maxHeadSpread = 64

// defaultHeadBudget bounds the head survey that picks the pin (see pin). A
// reachable node answers eth_chainId and eth_blockNumber well inside it; a
// blocked one would otherwise hold the read for DefaultRequestTimeout.
const defaultHeadBudget = 3 * time.Second

// endpointCooldown is how long an endpoint that failed is moved to the back
// of its chain's list.
const endpointCooldown = time.Minute

// defaultConfirmBudget is all the time the second opinion gets, counted from the
// moment the first node has answered.
//
// It is sized against the display, not against the network: the opening work
// has 15 s before the kiosk gives up waiting (commandrouter's
// deviceLocalOpenWait), and the read itself has to fit inside that too. A
// node that is reachable answers confirm's three round trips (eth_chainId,
// resolveMode, eth_call) well inside five seconds; one that is blocked
// answers in DefaultRequestTimeout, 15 s, and there can be several of them.
// So the budget is what separates "the second opinion was not available" —
// an outcome the scheme already serves on — from "the work missed its own
// opening" (round 5 review, F2).
const defaultConfirmBudget = 5 * time.Second

// errWrongChain marks a node that answers for a chain other than the one it
// was configured for.
var errWrongChain = errors.New("web3: endpoint is on another chain")

// Resolver reads a web3:// work from the chain its URL names.
//
// A contract call has no content address, so unlike the onchfs resolver this
// one cannot tell a lying node from an honest one by checking the bytes. What
// it does instead:
//
//   - the whole read is pinned to one block, taken pinDepth below the median
//     of the heads every node reports, so every node is asked the same
//     question and no single node chooses it (see pin);
//   - once a node has answered, the next node in the list is asked the same
//     call at the same block. If it answers and the bytes differ, the read
//     fails with ErrDisagree rather than picking one.
//
// A second node that cannot answer — unreachable, or behind that block — is
// not a failure: the work still plays on one node, and a read that needed two
// would make every work on the device hostage to the second host being up,
// which is the failure feral-file#3599 exists to end. So the residual risk is
// a single node lying while the others are unreachable, and that is stated in
// docs/web3.md rather than hidden. "Unreachable" means it: a reachable honest
// node cannot be silenced by a lying node's head, because the pin is not that
// node's to choose (round 6 review, F19).
type Resolver struct {
	chains map[uint64]*chainReader
	logger *zap.Logger
}

// NewResolver builds a resolver over endpoints. Chains with no endpoints are
// skipped.
func NewResolver(endpoints Endpoints, client *http.Client, logger *zap.Logger) *Resolver {
	if client == nil {
		client = NewHTTPClient(DefaultRequestTimeout)
	}
	r := &Resolver{chains: map[uint64]*chainReader{}, logger: logger}
	for chain, eps := range endpoints {
		if len(eps) == 0 {
			continue
		}
		r.chains[chain] = &chainReader{
			chain:     chain,
			endpoints: append([]string(nil), eps...),
			client:    client,
			logger:    logger,
			cooling:   map[string]time.Time{},
			now:       time.Now,
			// A field, not the const read in place, so a test can spend
			// the budget in milliseconds rather than seconds, as c.now
			// lets one move the cooldown clock.
			confirmBudget: defaultConfirmBudget,
			headBudget:    defaultHeadBudget,
		}
	}
	return r
}

// Chains lists the chain ids this resolver reads, in ascending order.
func (r *Resolver) Chains() []uint64 {
	out := make([]uint64, 0, len(r.chains))
	for chain := range r.chains {
		out = append(out, chain)
	}
	for i := 1; i < len(out); i++ {
		for j := i; j > 0 && out[j] < out[j-1]; j-- {
			out[j], out[j-1] = out[j-1], out[j]
		}
	}
	return out
}

// Resolve reads the work req names.
//
// ErrNotFound means the contract answered that there is no work there (the
// call reverted or returned nothing); ErrUnsupported means the URL asks for
// something this reader does not do, and no node will change that. Any other
// error — ErrMalformedAnswer included, which every node returned — means the
// work could not be read now and may be readable later.
func (r *Resolver) Resolve(ctx context.Context, req Request) (*Work, error) {
	c, ok := r.chains[req.ChainID]
	if !ok {
		return nil, fmt.Errorf("%w: no configured node for chain eip155:%d", ErrUnsupported, req.ChainID)
	}
	return c.read(ctx, req)
}

// chainReader reads from one chain's nodes.
type chainReader struct {
	chain     uint64
	endpoints []string
	client    *http.Client
	logger    *zap.Logger
	now       func() time.Time
	// confirmBudget bounds confirm (see defaultConfirmBudget).
	confirmBudget time.Duration
	// headBudget bounds the head survey (see defaultHeadBudget).
	headBudget time.Duration

	mu      sync.Mutex
	cooling map[string]time.Time // endpoint -> until; guarded by mu
}

// read tries this chain's nodes in order until one answers, then asks the
// next one that can for the same call at the same block.
func (c *chainReader) read(ctx context.Context, req Request) (*Work, error) {
	order, block, err := c.pin(ctx)
	if err != nil {
		return nil, err
	}
	var last error
	for i, ep := range order {
		work, err := c.readFrom(ctx, ep, req, block)
		if err == nil {
			if err := c.confirm(ctx, order[i+1:], work); err != nil {
				return nil, err
			}
			return work, nil
		}
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		// An answer about the work, not about the node: another node would
		// say the same thing, so stop. ErrMalformedAnswer is deliberately
		// not here: an answer that will not decode is the node's, so the
		// loop cools it and asks the next one (round 6 review, F21).
		if errors.Is(err, ErrNotFound) || errors.Is(err, ErrTooLarge) || errors.Is(err, ErrUnsupported) {
			return nil, err
		}
		c.logger.Warn("web3: endpoint failed; trying the next",
			zap.Uint64("chain", c.chain), zap.String("endpoint", ep),
			zap.String("contract", req.Contract), zap.Error(err))
		c.cool(ep)
		last = err
	}
	if last == nil {
		last = fmt.Errorf("web3: chain eip155:%d has no endpoint", c.chain)
	}
	return nil, fmt.Errorf("web3: every eip155:%d endpoint failed: %w", c.chain, last)
}

// confirm asks the next reachable node the same call at the same block and
// compares the bytes, marking work confirmed on a match. A node that cannot
// answer is skipped and the read stands on one node's answer; a node that
// answers *differently* returns ErrDisagree, because with no content address
// there is nothing to decide between the two and showing either would be
// showing bytes the device cannot stand behind.
//
// "Differently" includes a revert. A node that reverts the call is not a node
// that could not answer: it is saying there is no work at that address, at
// the same block the first node returned bytes for.
//
// Confirmation runs on its own budget (defaultConfirmBudget), because it runs
// *inside* the read and the read runs inside the 15 s the display gives the
// work it is opening (Ensure -> start -> materialize -> resources -> Resolve
// -> read -> confirm). Without a budget, a chain whose other nodes are
// blocked rather than refused costs one HTTP timeout each
// (DefaultRequestTimeout, 15 s) before confirm gives up, so a device that
// can reach one of three nodes misses the open on the first web3 work of
// every chain — and misses it again for the next work, because confirm
// neither reads nor writes read()'s cooldown map. Spending the budget serves
// the work unconfirmed, which is already what "no second node answered"
// does; it just arrives in time to be displayed (round 5 review, F2).
func (c *chainReader) confirm(ctx context.Context, rest []string, work *Work) error {
	block, ok := new(big.Int).SetString(work.Block, 10)
	if !ok {
		return fmt.Errorf("web3: block %q is not a number", work.Block)
	}
	ctx, cancel := context.WithTimeout(ctx, c.confirmBudget)
	defer cancel()
	for _, ep := range rest {
		// The budget is spent: stop asking rather than letting each
		// remaining endpoint fail on the expired deadline in turn.
		if ctx.Err() != nil {
			break
		}
		caller := &RPCCaller{Endpoint: ep, Client: c.client}
		if err := c.checkChain(ctx, caller, ep); err != nil {
			continue
		}
		// The calldata was built from the first node's resolveMode() answer,
		// so confirming its bytes proves nothing about which entry point the
		// contract wants unless this node gives the same mode: a node that
		// lied about the mode could steer the read to a fallback document and
		// have an honest node "confirm" it (round 6 review, F11). A node that
		// answers a *different* mode this reader knows is a disagreement. A
		// node that cannot answer resolveMode() at all is "no opinion", like
		// any other transport failure — and so is one whose answer names no
		// mode this reader knows (ErrMalformedAnswer): that answer steers no
		// read, and read() already treats it as the node's own failure, so
		// calling it a disagreement here would make a work play when the
		// broken node is tried first and refuse when it is asked second
		// (round 6 review, F21).
		mode, merr := resolveMode(ctx, caller, work.Contract, block)
		if merr != nil {
			continue
		}
		if mode != work.Mode {
			c.logger.Error("web3: nodes disagree on the resolve mode; the work is not shown",
				zap.Uint64("chain", c.chain), zap.String("contract", work.Contract),
				zap.String("first", work.ReadFrom), zap.String("second", ep),
				zap.String("block", work.Block), zap.String("mode", work.Mode))
			return fmt.Errorf("%w: %s read resolve mode %q at block %s where %s did not",
				ErrDisagree, work.ReadFrom, work.Mode, work.Block, ep)
		}
		out, err := caller.Call(ctx, work.Contract, work.Calldata, block)
		if errors.Is(err, errReverted) {
			// Not silence: this node, reachable and on the right chain, has
			// affirmatively answered "there is no work at that address" at
			// the very block the first node returned bytes for. That is the
			// strongest disagreement there is, and treating it as "no
			// opinion" is what let one dishonest node serve fabricated
			// bytes while an honest one said the work did not exist
			// (round 3 review, F-A).
			c.logger.Error("web3: a node reverted the call another node answered; the work is not shown",
				zap.Uint64("chain", c.chain), zap.String("contract", work.Contract),
				zap.String("answered", work.ReadFrom), zap.String("reverted", ep),
				zap.String("block", work.Block))
			return fmt.Errorf("%w: %s returned %d bytes at block %s where %s reverted",
				ErrDisagree, work.ReadFrom, len(work.Body), work.Block, ep)
		}
		if err != nil {
			// Unreachable, or behind that block: no second opinion to be
			// had from this node. Every error but a revert stays here on
			// purpose (the boundary the review's recommendation drew): a
			// revert is the node answering, while a transport failure or an
			// over-cap answer is ambiguous between a node's own bug and an
			// attack, and failing the read on those would let one flaky
			// endpoint make a work unplayable.
			continue
		}
		body, err := work.plan.Decode(out)
		if errors.Is(err, ErrNotFound) {
			// An empty return is an answer, not silence: ErrNotFound's own
			// doc is "the call reverted, or returned nothing: there is no
			// work at that address", and read() stops its endpoint loop on
			// it for that reason. A reachable node on the right chain that
			// returned nothing at the block the first node returned bytes
			// for is the same disagreement as a revert (round 5 review,
			// F7).
			c.logger.Error("web3: a node returned nothing for a call another node answered; the work is not shown",
				zap.Uint64("chain", c.chain), zap.String("contract", work.Contract),
				zap.String("answered", work.ReadFrom), zap.String("empty", ep),
				zap.String("block", work.Block))
			return fmt.Errorf("%w: %s returned %d bytes at block %s where %s returned nothing",
				ErrDisagree, work.ReadFrom, len(work.Body), work.Block, ep)
		}
		if err != nil {
			// Same boundary: a non-empty answer that will not decode is not
			// a second opinion about the work's bytes.
			continue
		}
		if bytes.Equal(body, work.Body) {
			work.Confirmed, work.ConfirmedBy = true, ep
			return nil
		}
		c.logger.Error("web3: nodes disagree on a contract call; the work is not shown",
			zap.Uint64("chain", c.chain), zap.String("contract", work.Contract),
			zap.String("first", work.ReadFrom), zap.String("second", ep),
			zap.String("block", work.Block))
		return fmt.Errorf("%w: %s and %s differ at block %s (sha256 %s vs %s)",
			ErrDisagree, work.ReadFrom, ep, work.Block,
			shortDigest(work.Body), shortDigest(body))
	}
	// budget_spent tells the two reasons apart in the field: every other
	// node refused or could not answer, against the budget running out
	// before they could be asked. Both serve the same bytes, but only the
	// second means the device is being slowed by hosts it cannot reach.
	c.logger.Info("web3: no second node confirmed the call; serving one node's answer",
		zap.Uint64("chain", c.chain), zap.String("contract", work.Contract),
		zap.String("endpoint", work.ReadFrom), zap.String("block", work.Block),
		zap.Bool("budget_spent", ctx.Err() != nil))
	return nil
}

func shortDigest(b []byte) string {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:8])
}

// pin surveys every node's head in parallel and picks the block the whole read
// is asked at: pinDepth below the lower median of the heads that came back. It
// returns the nodes that answered, in preference order — the only ones worth
// reading from or confirming with.
//
// Why the median and not the first node's head: when the first node chose
// the pin, a lying node that reported a head far above the chain (or far
// below what an honest non-archive node still holds) put the read at a block
// no honest node could serve, and confirm reads "header not found" as no
// opinion — so one reachable liar manufactured the "every other node is
// unreachable" condition it needs to be believed (round 6 review, F19). With
// three or more answers, one lying head sits at an end of the sorted list
// and the lower median lies between two honest heads. With exactly two there
// is no majority: the lower head is taken, and if the two are further apart
// than maxHeadSpread the read is refused with ErrDisagree — one of them is
// lying, or far out of sync, and there is no telling which. With one, that
// node's head is the pin: the residual risk docs/web3.md states.
//
// A node that fails the survey is cooled like any failed read. The survey
// has its own budget (headBudget), so a blocked node costs that, not a whole
// request timeout. Nodes already cooling are left out of the survey while at
// least two ready nodes answer, so a known-bad node stops costing every read
// a headBudget (round 7 local review, F1). Fewer than two is where one liar
// could stand alone — every honest node merely cooling off a transient
// failure — so the cooling nodes are surveyed too before the pin is taken.
func (c *chainReader) pin(ctx context.Context) ([]string, *big.Int, error) {
	ready, cooling := c.split()
	if len(ready)+len(cooling) == 0 {
		return nil, nil, fmt.Errorf("web3: chain eip155:%d has no endpoint", c.chain)
	}
	live, heads, last := c.survey(ctx, ready)
	if len(live) < 2 && len(cooling) > 0 && ctx.Err() == nil {
		more, moreHeads, err := c.survey(ctx, cooling)
		live, heads = append(live, more...), append(heads, moreHeads...)
		if err != nil {
			last = err
		}
	}
	if ctx.Err() != nil {
		return nil, nil, ctx.Err()
	}
	if len(live) == 0 {
		return nil, nil, fmt.Errorf("web3: every eip155:%d endpoint failed: %w", c.chain, last)
	}

	sorted := append([]*big.Int(nil), heads...)
	sort.Slice(sorted, func(i, j int) bool { return sorted[i].Cmp(sorted[j]) < 0 })
	if len(sorted) == 2 {
		spread := new(big.Int).Sub(sorted[1], sorted[0])
		if spread.Cmp(big.NewInt(maxHeadSpread)) > 0 {
			c.logger.Error("web3: the only two nodes disagree on the chain head; the work is not shown",
				zap.Uint64("chain", c.chain), zap.Strings("endpoints", live),
				zap.String("low", sorted[0].String()), zap.String("high", sorted[1].String()))
			return nil, nil, fmt.Errorf("%w: the two reachable eip155:%d nodes report heads %s and %s, more than %d blocks apart",
				ErrDisagree, c.chain, sorted[0], sorted[1], maxHeadSpread)
		}
	}
	block := new(big.Int).Sub(sorted[(len(sorted)-1)/2], big.NewInt(pinDepth))
	if block.Sign() < 0 {
		block.SetInt64(0)
	}
	return live, block, nil
}

// survey asks each of eps for its chain id and head, in parallel and within
// headBudget, and returns the nodes that answered (in the order given) with
// their heads. A node that fails is cooled; the last failure is returned so
// an all-failed read can say why.
func (c *chainReader) survey(ctx context.Context, eps []string) ([]string, []*big.Int, error) {
	if len(eps) == 0 {
		return nil, nil, nil
	}
	sctx, cancel := context.WithTimeout(ctx, c.headBudget)
	defer cancel()
	type answer struct {
		head *big.Int
		err  error
	}
	answers := make([]answer, len(eps))
	var wg sync.WaitGroup
	for i, ep := range eps {
		wg.Add(1)
		go func(i int, ep string) {
			defer wg.Done()
			caller := &RPCCaller{Endpoint: ep, Client: c.client}
			if err := c.checkChain(sctx, caller, ep); err != nil {
				answers[i].err = err
				return
			}
			answers[i].head, answers[i].err = caller.BlockNumber(sctx)
		}(i, ep)
	}
	wg.Wait()
	// The caller gave up: every answer still in flight failed on that, not on
	// its node, so nothing is cooled — the same rule read() keeps (round 7
	// local review, pass 2 F1). Covers both surveys pin makes.
	if ctx.Err() != nil {
		return nil, nil, ctx.Err()
	}

	var live []string
	var heads []*big.Int
	var last error
	for i, ep := range eps {
		if a := answers[i]; a.err != nil {
			c.logger.Warn("web3: endpoint did not report its head; leaving it out of this read",
				zap.Uint64("chain", c.chain), zap.String("endpoint", ep), zap.Error(a.err))
			c.cool(ep)
			last = a.err
			continue
		}
		live = append(live, ep)
		heads = append(heads, answers[i].head)
	}
	return live, heads, last
}

// readFrom reads the work from one node at block: ask resolveMode(), then
// make the call. The node's chain was checked when pin surveyed it.
func (c *chainReader) readFrom(ctx context.Context, endpoint string, req Request, block *big.Int) (*Work, error) {
	caller := &RPCCaller{Endpoint: endpoint, Client: c.client}
	mode, err := resolveMode(ctx, caller, req.Contract, block)
	if err != nil {
		return nil, err
	}
	plan, err := NewPlan(req, mode)
	if err != nil {
		return nil, err
	}
	out, err := caller.Call(ctx, req.Contract, plan.Calldata, block)
	if err != nil {
		if errors.Is(err, errReverted) {
			return nil, fmt.Errorf("%w: %s reverted %s", ErrNotFound, req.Contract, plan.Mode)
		}
		return nil, err
	}
	body, err := plan.Decode(out)
	if err != nil {
		return nil, err
	}
	if len(body) > MaxWorkBytes {
		return nil, fmt.Errorf("%w: %d bytes, over %d", ErrTooLarge, len(body), MaxWorkBytes)
	}
	return &Work{
		Contract:    req.Contract,
		ChainID:     req.ChainID,
		Block:       block.String(),
		Mode:        plan.Mode,
		Calldata:    plan.Calldata,
		Body:        body,
		ContentType: plan.ContentType,
		ReadFrom:    endpoint,
		plan:        plan,
	}, nil
}

func (c *chainReader) checkChain(ctx context.Context, caller *RPCCaller, endpoint string) error {
	got, err := caller.ChainID(ctx)
	if err != nil {
		return err
	}
	if got != c.chain {
		// rpc.feralfile.com answers Base calls from Ethereum, so this check
		// is necessary and not a formality (docs/onchfs.md §3).
		return fmt.Errorf("%w: %s answers for eip155:%d", errWrongChain, endpoint, got)
	}
	return nil
}

// resolveMode asks the contract which mode ERC-6860 should read it in. A
// contract without resolveMode() reverts, returns nothing, or returns an
// empty word; all three mean auto, which is what both measured works are.
func resolveMode(ctx context.Context, caller Caller, contract string, block *big.Int) (string, error) {
	out, err := caller.Call(ctx, contract, selector("resolveMode()"), block)
	if err != nil {
		if errors.Is(err, errReverted) {
			return ModeAuto, nil
		}
		return "", err
	}
	if len(out) < wordBytes {
		return ModeAuto, nil
	}
	// The answer is a bytes32 holding a short ASCII name, NUL-padded.
	switch name := string(bytes.TrimRight(out[:wordBytes], "\x00")); name {
	case "", ModeAuto:
		return ModeAuto, nil
	case ModeManual:
		return ModeManual, nil
	default:
		// A name the node returned, not one the URL asked for: the read
		// fails over rather than ending (ErrMalformedAnswer).
		return "", fmt.Errorf("%w: resolve mode %q", ErrMalformedAnswer, name)
	}
}

// split partitions the endpoints into those ready to be asked and those
// cooling after a failure, each in configured order. pin surveys the ready
// ones first and the cooling ones only when too few ready ones answer, so a
// node that just failed is still tried when nothing else is left.
func (c *chainReader) split() (ready, cooling []string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	now := c.now()
	for _, ep := range c.endpoints {
		if until, ok := c.cooling[ep]; ok && now.Before(until) {
			cooling = append(cooling, ep)
			continue
		}
		ready = append(ready, ep)
	}
	return ready, cooling
}

func (c *chainReader) cool(ep string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.cooling[ep] = c.now().Add(endpointCooldown)
}

// MergeEndpoints returns DefaultEndpoints with overrides applied: a chain in
// overrides replaces that chain's nodes, any other chain keeps its defaults.
// A chain the defaults do not know is added, so an operator can serve a chain
// the device does not ship a node for.
//
// Operator input is salvaged, not rejected whole (the same rule as
// onchfs.MergeEndpoints): each node must be an https URL with a host and no
// userinfo, query or fragment, and anything else is dropped and logged while
// the rest of the list still applies. A chain whose list salvages to nothing
// keeps its defaults rather than going dark.
func MergeEndpoints(overrides map[uint64][]string, logger *zap.Logger) Endpoints {
	out := Endpoints{}
	for chain, eps := range DefaultEndpoints {
		out[chain] = append([]string(nil), eps...)
	}
	for chain, eps := range overrides {
		if chain == 0 {
			logger.Error("web3: config names chain 0; ignored")
			continue
		}
		var kept []string
		for _, ep := range eps {
			if reason := endpointProblem(ep); reason != "" {
				logger.Error("web3: config node dropped",
					zap.Uint64("chain", chain), zap.String("endpoint", ep), zap.String("reason", reason))
				continue
			}
			kept = append(kept, strings.TrimSuffix(ep, "/"))
		}
		if len(kept) == 0 {
			logger.Error("web3: no usable configured node for chain; keeping defaults", zap.Uint64("chain", chain))
			continue
		}
		out[chain] = kept
	}
	return out
}

func endpointProblem(ep string) string {
	u, err := url.Parse(ep)
	switch {
	case err != nil:
		return "not a URL"
	case u.Scheme != "https":
		return "not https"
	case u.Host == "" || u.Hostname() == "":
		return "no host"
	case u.User != nil:
		return "carries credentials in userinfo"
	case u.RawQuery != "" || u.Fragment != "":
		return "carries a query or fragment"
	}
	return ""
}

// ChainIDFromString parses a decimal chain id, for config keys.
func ChainIDFromString(s string) (uint64, bool) {
	id, err := strconv.ParseUint(strings.TrimPrefix(strings.TrimSpace(s), "eip155:"), 10, 64)
	return id, err == nil && id != 0
}
