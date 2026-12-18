package ipfs

import (
	"bufio"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path"
	"strings"
	"sync"
	"time"

	"go.uber.org/zap"
)

// DefaultEndpoints are the gateways asked when the config names none. Both
// served CAR streams on 2026-12-16; the others tried did not (docs/ipfs.md).
var DefaultEndpoints = []string{"https://ipfs.filebase.io", "https://gateway.pinata.cloud"}

// DefaultStallTimeout is how long a gateway may send nothing before it is
// given up on. There is no timeout on the whole answer: a large work takes as
// long as it takes, inside the caller's deadline.
const DefaultStallTimeout = 60 * time.Second

const (
	// maxBlockBytes bounds one block of a CAR.
	maxBlockBytes = 4 << 20
	// carOverhead allows for CIDs, directory and file nodes on top of the
	// file bytes.
	carOverhead = 8 << 20
)

// errClaimedTooLarge is an answer that was too long before anything in it was
// verified, so another gateway is still asked.
var errClaimedTooLarge = fmt.Errorf("%w (as the gateway answers)", ErrTooLarge)

// Request names one work.
type Request struct {
	// CID is the binary CIDv1 (contentpath.DecodeCID).
	CID []byte
	// CIDString is CID as a gateway path segment.
	CIDString string
	// Path is the decoded path under the CID, no leading slash; a trailing
	// slash says it names a directory.
	Path string
	// OnStream, when set, is called at most once during Resolve if the work
	// is a single file that can start playing from what has arrived. A callee
	// that keeps the stream retains it.
	OnStream func(*Stream)
}

// Resolver reads ipfs works from trustless gateways, in order of preference.
type Resolver struct {
	endpoints []string
	client    *http.Client
	stall     time.Duration
	limits    Limits
	spill     string
	logger    *zap.Logger
	// kubo is the local node, asked before any gateway; nil when none is
	// configured.
	kubo *kubo
}

// File is one verified file, on disk until its Tree is closed.
type File struct {
	Path        string
	SHA256      string
	Size        int64
	ContentType string
}

// Tree is what one read produced, keyed by path under the CID.
type Tree struct {
	Files map[string]File
	dir   string
}

// Close removes the files.
func (t *Tree) Close() {
	if t != nil && t.dir != "" {
		_ = os.RemoveAll(t.dir)
	}
}

// NewResolver builds a resolver; a nil or empty endpoints means the defaults.
// spill is the directory works are read into; it is emptied here, since
// whatever is in it was left by a read that never finished. It must be on disk,
// not tmpfs.
func NewResolver(endpoints []string, spill string, stall time.Duration, logger *zap.Logger) *Resolver {
	if len(endpoints) == 0 {
		endpoints = DefaultEndpoints
	}
	if stall <= 0 {
		stall = DefaultStallTimeout
	}
	if logger == nil {
		logger = zap.NewNop()
	}
	if spill == "" {
		spill = os.TempDir() + "/ff-ipfs"
	}
	_ = os.RemoveAll(spill)
	return &Resolver{
		endpoints: endpoints, spill: spill,
		// No redirects: they would take the request to a host nobody
		// configured.
		client: &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }},
		stall:  stall, limits: DefaultLimits, logger: logger,
	}
}

// WithKubo makes the node whose API is on the unix socket the first source,
// ahead of the gateways. An empty socket leaves the gateways alone.
func (r *Resolver) WithKubo(socket string) *Resolver {
	if socket != "" {
		r.kubo = newKubo(socket)
	}
	return r
}

// Sources lists where a read is tried, in order.
func (r *Resolver) Sources() []string {
	var out []string
	if r.kubo != nil {
		out = append(out, kuboSource)
	}
	return append(out, r.endpoints...)
}

// Endpoints returns the gateways in use.
func (r *Resolver) Endpoints() []string { return r.endpoints }

// Resolve reads the files a source needs, verified, keyed by their decoded
// path under the CID ("" when the CID is itself the file). That is the path
// asked for; for a web page, everything in its directory.
func (r *Resolver) Resolve(ctx context.Context, req Request) (*Tree, error) {
	root, n, err := readCID(req.CID)
	if err != nil || n != len(req.CID) {
		return nil, fmt.Errorf("%w: the CID does not decode", ErrUnsupported)
	}
	if err := root.supported(); err != nil {
		return nil, err
	}
	// A page's relative URLs reach its siblings, so its directory is read.
	dir := strings.TrimSuffix(req.Path, "/")
	switch strings.ToLower(path.Ext(dir)) {
	case ".html", ".htm":
		if dir = path.Dir(dir); dir == "." {
			dir = ""
		}
	}
	var errs []error
	var stream *Stream
	outcome := ErrIncomplete
	defer func() {
		if stream != nil {
			stream.finish(outcome)
			stream.Release()
		}
	}()
	tooLarge, notFound := 0, 0
	for _, endpoint := range r.Sources() {
		tree, err := r.readFrom(ctx, endpoint, req, root, dir, &stream)
		if err == nil {
			outcome = nil
			return tree, nil
		}
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		switch {
		case errors.Is(err, errClaimedTooLarge):
			tooLarge++
		case errors.Is(err, ErrTooLarge), errors.Is(err, ErrUnsupported), errors.Is(err, ErrNotFound) && !errors.Is(err, errGatewayMissing):
			// Read out of verified blocks: the same on every gateway.
			return nil, err
		case errors.Is(err, errGatewayMissing):
			notFound++
		default:
			r.logger.Warn("ipfs: gateway failed", zap.String("endpoint", endpoint), zap.String("cid", req.CIDString), zap.Error(err))
		}
		errs = append(errs, fmt.Errorf("%s: %w", endpoint, err))
	}
	switch {
	case tooLarge > 0 && tooLarge+notFound == len(errs):
		return nil, fmt.Errorf("%w: %w", ErrTooLarge, errors.Join(errs...))
	case notFound == len(errs):
		return nil, fmt.Errorf("%w: %w", ErrNotFound, errors.Join(errs...))
	}
	return nil, fmt.Errorf("ipfs: every gateway failed: %w", errors.Join(errs...))
}

// errGatewayMissing is one gateway saying it does not have the content.
var errGatewayMissing = fmt.Errorf("%w: the gateway answers 404", ErrNotFound)

func (r *Resolver) readFrom(ctx context.Context, endpoint string, req Request, root cid, dir string, stream **Stream) (*Tree, error) {
	if err := os.MkdirAll(r.spill, 0o700); err != nil {
		return nil, fmt.Errorf("ipfs: %w", err)
	}
	work, err := os.MkdirTemp(r.spill, "work-*")
	if err != nil {
		return nil, fmt.Errorf("ipfs: %w", err)
	}
	tree := &Tree{Files: map[string]File{}, dir: work}
	bs, err := newBlocks(work)
	if err == nil {
		defer bs.close()
		var streaming sync.WaitGroup
		if req.OnStream != nil && !strings.HasSuffix(req.Path, "/") {
			streaming.Add(1)
			go func() {
				defer streaming.Done()
				r.streamFile(bs, root, req.Path, stream, req.OnStream)
			}()
		}
		if endpoint == kuboSource {
			err = r.fetchKubo(ctx, bs, root, req.CIDString, dir)
		} else {
			err = r.fetch(ctx, bs, endpoint, req.CIDString, dir)
		}
		bs.finish()
		streaming.Wait()
		if err == nil {
			err = buildTree(&walker{blocks: bs, limits: r.limits}, tree, root, dir)
		}
	}
	if err != nil {
		tree.Close()
		return nil, err
	}
	return tree, nil
}

// buildTree walks verified blocks from root along dir and collects every file
// below that point.
func buildTree(w *walker, tree *Tree, root cid, dir string) error {
	at, depth := root, 0
	if dir != "" {
		for _, name := range strings.Split(dir, "/") {
			nd, err := w.visit(at, depth)
			if err != nil {
				return err
			}
			if at, err = w.lookup(nd, depth, name); err != nil {
				return err
			}
			depth++
		}
	}
	var collect func(at cid, p string, depth int) error
	collect = func(at cid, p string, depth int) error {
		nd, err := w.visit(at, depth)
		if err != nil {
			return err
		}
		switch nd.kind {
		case typeDirectory, typeShard:
			return w.entries(nd, depth, false, func(name string, to cid) error {
				return collect(to, path.Join(p, name), depth+1)
			})
		case typeSymlink:
			return fmt.Errorf("%w: a symlink", ErrUnsupported)
		}
		if len(tree.Files) >= w.limits.Files {
			return fmt.Errorf("%w: over %d files", ErrTooLarge, w.limits.Files)
		}
		f, err := w.writeFile(tree.dir, p, nd, depth)
		if err != nil {
			return err
		}
		tree.Files[p] = f
		return nil
	}
	if err := collect(at, dir, depth); err != nil {
		return err
	}
	if len(tree.Files) == 0 {
		return fmt.Errorf("%w: an empty directory", ErrNotFound)
	}
	return nil
}

// writeFile assembles the file at nd into dir, hashing it on the way.
func (w *walker) writeFile(dir, name string, nd *node, depth int) (File, error) {
	out, err := os.CreateTemp(dir, "file-*")
	if err != nil {
		return File{}, fmt.Errorf("ipfs: %w", err)
	}
	defer func() { _ = out.Close() }()
	sum := sha256.New()
	head := &headWriter{}
	n, err := w.file(io.MultiWriter(out, sum, head), nd, depth)
	if err != nil {
		return File{}, err
	}
	if err := out.Close(); err != nil {
		return File{}, fmt.Errorf("ipfs: %w", err)
	}
	return File{
		Path: out.Name(), SHA256: hex.EncodeToString(sum.Sum(nil)),
		Size: int64(n), ContentType: contentType(name, head.b), // #nosec G115 -- under Limits.Bytes
	}, nil
}

// headWriter keeps the first bytes of a file, for its type.
type headWriter struct{ b []byte }

func (h *headWriter) Write(p []byte) (int, error) {
	if room := 512 - len(h.b); room > 0 {
		h.b = append(h.b, p[:min(room, len(p))]...)
	}
	return len(p), nil
}

// fetch reads the CAR of dir under cidString and returns its blocks, each
// keyed by the hash computed here.
func (r *Resolver) fetch(ctx context.Context, bs *blocks, endpoint, cidString, dir string) error {
	u := strings.TrimSuffix(endpoint, "/") + "/ipfs/" + cidString
	if dir != "" {
		u += (&url.URL{Path: "/" + dir}).EscapedPath()
	}
	u += "?format=car&dag-scope=all"
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	stall := time.AfterFunc(r.stall, cancel)
	defer stall.Stop()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return err
	}
	req.Header.Set("Accept", "application/vnd.ipld.car")
	resp, err := r.client.Do(req)
	if err != nil {
		return fmt.Errorf("ipfs: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()
	switch {
	case resp.StatusCode == http.StatusNotFound:
		return errGatewayMissing
	case resp.StatusCode != http.StatusOK:
		return fmt.Errorf("ipfs: %s: HTTP %d", u, resp.StatusCode)
	}
	return readCAR(bs, &progressReader{r: resp.Body, timer: stall, stall: r.stall}, r.limits.Bytes+carOverhead)
}

// fetchKubo reads the work from the local node. The directories on the way to
// dir are asked for one block at a time (a few small blocks), so that the walk
// to the target is done here, over blocks hashed here; the target's own DAG is
// then exported as a CAR. Kubo checks what it fetches too, but nothing is
// taken on its word.
func (r *Resolver) fetchKubo(ctx context.Context, bs *blocks, root cid, cidString, dir string) error {
	target := cidString
	if dir != "" {
		bs.setFetch(func(c cid) ([]byte, error) { return r.kubo.block(ctx, c.String(), r.stall) })
		w := &walker{blocks: bs, limits: r.limits}
		at, depth := root, 0
		for _, name := range strings.Split(dir, "/") {
			nd, err := w.visit(at, depth)
			if err != nil {
				bs.setFetch(nil)
				return err
			}
			if at, err = w.lookup(nd, depth, name); err != nil {
				bs.setFetch(nil)
				return err
			}
			depth++
		}
		bs.setFetch(nil)
		target = at.String()
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	stall := time.AfterFunc(r.stall, cancel)
	defer stall.Stop()
	body, err := r.kubo.export(ctx, target)
	if err != nil {
		return err
	}
	defer func() { _ = body.Close() }()
	return readCAR(bs, &progressReader{r: body, timer: stall, stall: r.stall}, r.limits.Bytes+carOverhead)
}

// progressReader pushes the stall deadline back each time bytes arrive.
type progressReader struct {
	r     io.Reader
	timer *time.Timer
	stall time.Duration
}

func (p *progressReader) Read(b []byte) (int, error) {
	n, err := p.r.Read(b)
	if n > 0 {
		p.timer.Reset(p.stall)
	}
	return n, err
}

// readCAR reads a CARv1 stream of at most limit bytes. The header is skipped:
// its roots are the gateway's word, and the walk starts from the CID asked
// for. Each section's CID is skipped too; blocks are keyed by their own hash.
func readCAR(bs *blocks, r io.Reader, limit int64) error {
	br := bufio.NewReader(r)
	var total int64
	section := func() ([]byte, error) {
		size, err := binary.ReadUvarint(br)
		if err != nil {
			return nil, err
		}
		if size == 0 || size > maxBlockBytes {
			return nil, fmt.Errorf("%w: a CAR section of %d bytes", ErrIncomplete, size)
		}
		if total += int64(size); total > limit {
			return nil, fmt.Errorf("%w: over %d bytes of blocks", errClaimedTooLarge, limit)
		}
		b := make([]byte, size)
		if _, err := io.ReadFull(br, b); err != nil {
			return nil, fmt.Errorf("%w: the CAR is cut short: %w", ErrIncomplete, err)
		}
		return b, nil
	}
	if _, err := section(); err != nil {
		return fmt.Errorf("ipfs: CAR header: %w", err)
	}
	for {
		s, err := section()
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return fmt.Errorf("ipfs: CAR: %w", err)
		}
		_, n, err := readCID(s)
		if err != nil {
			return err
		}
		if err := bs.add(s[n:]); err != nil {
			return err
		}
	}
}
