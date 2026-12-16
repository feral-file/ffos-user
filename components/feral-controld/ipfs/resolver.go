package ipfs

import (
	"bufio"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"path"
	"strings"
	"time"

	"go.uber.org/zap"

	"github.com/feral-file/ffos-user/components/feral-controld/onchfs"
)

// DefaultEndpoints are the gateways asked when the config names none. Both
// served CAR streams on 2026-12-16; the others tried did not (docs/ipfs.md).
var DefaultEndpoints = []string{"https://ipfs.filebase.io", "https://gateway.pinata.cloud"}

// DefaultStallTimeout is how long a gateway may send nothing before it is
// given up on. There is no timeout on the whole answer: a large work takes as
// long as it takes, inside the caller's deadline.
const DefaultStallTimeout = 20 * time.Second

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
}

// Resolver reads ipfs works from trustless gateways, in order of preference.
type Resolver struct {
	endpoints []string
	client    *http.Client
	stall     time.Duration
	limits    Limits
	logger    *zap.Logger
}

// NewResolver builds a resolver; a nil or empty endpoints means the defaults.
func NewResolver(endpoints []string, stall time.Duration, logger *zap.Logger) *Resolver {
	if len(endpoints) == 0 {
		endpoints = DefaultEndpoints
	}
	if stall <= 0 {
		stall = DefaultStallTimeout
	}
	if logger == nil {
		logger = zap.NewNop()
	}
	return &Resolver{
		endpoints: endpoints,
		// No redirects: they would take the request to a host nobody
		// configured.
		client: &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }},
		stall:  stall, limits: DefaultLimits, logger: logger,
	}
}

// Endpoints returns the gateways in use.
func (r *Resolver) Endpoints() []string { return r.endpoints }

// Resolve reads the files a source needs, verified, keyed by their decoded
// path under the CID ("" when the CID is itself the file). That is the path
// asked for; for a web page, everything in its directory.
func (r *Resolver) Resolve(ctx context.Context, req Request) (*onchfs.Tree, error) {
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
	tooLarge, notFound := 0, 0
	for _, endpoint := range r.endpoints {
		tree, err := r.readFrom(ctx, endpoint, req.CIDString, root, dir)
		if err == nil {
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

func (r *Resolver) readFrom(ctx context.Context, endpoint, cidString string, root cid, dir string) (*onchfs.Tree, error) {
	bs, err := r.fetch(ctx, endpoint, cidString, dir)
	if err != nil {
		return nil, err
	}
	return buildTree(&walker{blocks: bs, limits: r.limits}, root, dir)
}

// buildTree walks verified blocks from root along dir and collects every file
// below that point.
func buildTree(w *walker, root cid, dir string) (*onchfs.Tree, error) {
	at, depth := root, 0
	if dir != "" {
		for _, name := range strings.Split(dir, "/") {
			nd, err := w.visit(at, depth)
			if err != nil {
				return nil, err
			}
			if at, err = w.lookup(nd, depth, name); err != nil {
				return nil, err
			}
			depth++
		}
	}
	tree := &onchfs.Tree{Files: map[string]*onchfs.File{}}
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
		body, err := w.file(make([]byte, 0, min(nd.filesize, uint64(w.limits.Bytes))), nd, depth) // #nosec G115 -- a positive limit
		if err != nil {
			return err
		}
		tree.Files[p] = &onchfs.File{Plain: body, ContentType: contentType(p, body)}
		return nil
	}
	if err := collect(at, dir, depth); err != nil {
		return nil, err
	}
	if len(tree.Files) == 0 {
		return nil, fmt.Errorf("%w: an empty directory", ErrNotFound)
	}
	return tree, nil
}

// fetch reads the CAR of dir under cidString and returns its blocks, each
// keyed by the hash computed here.
func (r *Resolver) fetch(ctx context.Context, endpoint, cidString, dir string) (blocks, error) {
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
		return nil, err
	}
	req.Header.Set("Accept", "application/vnd.ipld.car")
	resp, err := r.client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("ipfs: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()
	switch {
	case resp.StatusCode == http.StatusNotFound:
		return nil, errGatewayMissing
	case resp.StatusCode != http.StatusOK:
		return nil, fmt.Errorf("ipfs: %s: HTTP %d", u, resp.StatusCode)
	}
	return readCAR(&progressReader{r: resp.Body, timer: stall, stall: r.stall}, r.limits.Bytes+carOverhead)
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
func readCAR(r io.Reader, limit int64) (blocks, error) {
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
		return nil, fmt.Errorf("ipfs: CAR header: %w", err)
	}
	bs := blocks{}
	for {
		s, err := section()
		if errors.Is(err, io.EOF) {
			return bs, nil
		}
		if err != nil {
			return nil, fmt.Errorf("ipfs: CAR: %w", err)
		}
		_, n, err := readCID(s)
		if err != nil {
			return nil, err
		}
		bs.add(s[n:])
	}
}
