// Package ipfs reads a work by its content address through the device's own
// IPFS node (feral-ipfs, users/feralfile/systemd-services).
//
// The node finds who holds the content, fetches it from peers, and checks
// every block against its hash before it hands a byte over, so what arrives
// here is the content the address names. No gateway is involved and no host
// is configured (feral-file#3599). This package decides what a work needs,
// bounds it, and lands it in files, because a work can be far larger than
// memory.
package ipfs

import (
	"archive/tar"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/gabriel-vasile/mimetype"

	"github.com/feral-file/ffos-user/components/feral-controld/contentpath"
)

// The outcomes a caller treats differently. Any other error means the work
// could not be read now and may be readable later.
var (
	// ErrNotFound: the content was read and holds nothing to open at the path.
	ErrNotFound = errors.New("ipfs: nothing to open at this address")
	// ErrTooLarge: the work is past the limits.
	ErrTooLarge = errors.New("ipfs: the work is too large")
	// ErrStalled: no byte arrived for Limits.Stall. Usually nobody reachable
	// holds the content right now.
	ErrStalled = errors.New("ipfs: no data arrived")
	// ErrDiskFull: fetching on would take the space the device keeps free.
	ErrDiskFull = errors.New("ipfs: not enough free space")
)

// DiskFullError is ErrDiskFull with how much more room the work needs.
type DiskFullError struct{ Need int64 }

func (e *DiskFullError) Error() string {
	return fmt.Sprintf("%s: %d more bytes needed", ErrDiskFull, e.Need)
}

// Is makes errors.Is(err, ErrDiskFull) hold.
func (e *DiskFullError) Is(target error) bool { return target == ErrDiskFull }

// Limits bound one work. The address is untrusted input: without them one
// playlist item could fill the disk.
type Limits struct {
	MaxFileBytes int64 // a work that is one file
	MaxTreeBytes int64 // a work that is a folder
	MaxPaths     int
	MaxDepth     int
	// Stall ends a fetch that receives nothing. There is no overall
	// deadline: on the office FF1 a healthy 240 MB work took 171 s, and a
	// slow holder that keeps sending is still the only one there may be.
	Stall time.Duration
	// MinFreeBytes is what the staging volume keeps free.
	MinFreeBytes int64
}

// DefaultLimits are the limits a device reads with.
var DefaultLimits = Limits{
	MaxFileBytes: 4 << 30,
	MaxTreeBytes: 1 << 30,
	MaxPaths:     8192,
	MaxDepth:     16,
	Stall:        60 * time.Second,
	MinFreeBytes: 5 << 30,
}

// DefaultSocketPath is where feral-ipfs.service serves its API.
func DefaultSocketPath() string {
	runtime := os.Getenv("XDG_RUNTIME_DIR")
	if runtime == "" {
		runtime = filepath.Join("/run/user", strconv.Itoa(os.Getuid()))
	}
	return filepath.Join(runtime, "feral-ipfs", "api.sock")
}

// File is one fetched file.
type File struct {
	Disk        string // where its bytes are
	Size        int64
	SHA256      string // hex
	ContentType string
}

// Tree is a fetched work: its files by path under the CID, or one file keyed
// "" when the CID itself is a file.
type Tree struct {
	Files map[string]File
	// release gives back the room held for the store's copy.
	release func()
}

// Release says the files have been taken or are no longer wanted. Until then
// their room counts as used for every other fetch.
func (t *Tree) Release() {
	if t != nil && t.release != nil {
		t.release()
		t.release = nil
	}
}

// Reader reads works through one node.
type Reader struct {
	client *http.Client
	limits Limits
	free   func(dir string) (int64, error)

	// claimed is room promised to fetches that is not yet on the disk, over
	// every fetch in flight: free space alone would admit them all against
	// the same bytes.
	mu      sync.Mutex
	claimed int64
}

// claim is one fetch's share of Reader.claimed.
type claim struct {
	r *Reader
	n int64
}

// add claims n bytes, or reports how many are missing.
func (c *claim) add(dir string, n int64) error {
	c.r.mu.Lock()
	defer c.r.mu.Unlock()
	free, err := c.r.free(dir)
	if err != nil {
		return fmt.Errorf("ipfs: checking free space: %w", err)
	}
	if short := c.r.limits.MinFreeBytes + c.r.claimed + n - free; short > 0 {
		return &DiskFullError{Need: short}
	}
	c.r.claimed += n
	c.n += n
	return nil
}

// sub gives back n bytes, which are on the disk now or not needed.
func (c *claim) sub(n int64) {
	c.r.mu.Lock()
	c.r.claimed -= n
	c.n -= n
	c.r.mu.Unlock()
}

// spaceCheckBytes is how often a write looks at the disk again: the node and
// the rest of the device write too, and no claim covers them.
const spaceCheckBytes = 32 << 20

// guardedWriter stops a write that reaches the space the device keeps free.
type guardedWriter struct {
	w     io.Writer
	r     *Reader
	dir   string
	since int64
}

func (g *guardedWriter) Write(b []byte) (int, error) {
	if g.since += int64(len(b)); g.since >= spaceCheckBytes {
		g.since = 0
		free, err := g.r.free(g.dir)
		if err != nil {
			return 0, fmt.Errorf("checking free space: %w", err)
		}
		if short := g.r.limits.MinFreeBytes - free; short > 0 {
			return 0, &DiskFullError{Need: short + spaceCheckBytes}
		}
	}
	return g.w.Write(b) //nolint:wrapcheck // io.Writer passes the error through
}

// NewReader returns a reader over the node's API socket.
func NewReader(socket string, limits Limits) *Reader {
	return newReader(func(ctx context.Context, _, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, "unix", socket)
	}, limits)
}

func newReader(dial func(ctx context.Context, network, addr string) (net.Conn, error), limits Limits) *Reader {
	return &Reader{client: &http.Client{Transport: &http.Transport{DialContext: dial}}, limits: limits, free: freeBytes}
}

// Fetch reads the work ref names into dir, which must exist and be empty.
//
//   - A file that stands alone (an image, a video, a model) is read by
//     itself, even from inside a huge folder.
//   - A document is read with the whole folder under its CID, because the
//     files it loads are there and nothing lists them.
//   - An SVG stands alone unless it names another file. Collections keep
//     thousands of them in one folder, so the folder is not fetched blindly.
//   - A folder opens its index.html, as a gateway serves it.
func (r *Reader) Fetch(ctx context.Context, ref contentpath.IPFSRef, dir string) (*Tree, error) {
	ctx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	w := &watch{timer: time.AfterFunc(r.limits.Stall, func() { cancel(ErrStalled) }), stall: r.limits.Stall}
	defer w.timer.Stop()
	room := &claim{r: r}
	tree, err := r.fetch(ctx, w, room, ref, dir)
	if err != nil {
		room.sub(room.n)
	} else {
		tree.release = func() { room.sub(room.n) }
	}
	// The HTTP client reports a canceled request, not why.
	if cause := context.Cause(ctx); err != nil && errors.Is(cause, ErrStalled) {
		return nil, fmt.Errorf("%w for %s", ErrStalled, r.limits.Stall)
	}
	return tree, err
}

func (r *Reader) fetch(ctx context.Context, w *watch, room *claim, ref contentpath.IPFSRef, dir string) (*Tree, error) {
	target, err := url.PathUnescape(ref.Path)
	if err != nil {
		return nil, fmt.Errorf("%w: path %q", ErrNotFound, ref.Path)
	}
	target = strings.TrimSuffix(target, "/")
	root := "/ipfs/" + ref.CID
	full := path.Join(root, target)
	st, err := r.stat(ctx, w, full)
	if err != nil {
		return nil, err
	}
	if st.Type == "directory" {
		// Before the folder, so one with nothing to open costs one block.
		if _, err := r.stat(ctx, w, path.Join(full, "index.html")); err != nil {
			return nil, err
		}
		return r.get(ctx, w, room, root, dir, true, "")
	}
	contentType, err := r.contentType(ctx, w, full, target)
	if err != nil {
		return nil, err
	}
	if target != "" && strings.HasPrefix(contentType, "image/svg+xml") {
		names, err := r.svgNamesFiles(ctx, w, full)
		if err != nil {
			return nil, err
		}
		if names {
			tree, err := r.get(ctx, w, room, root, dir, true, "")
			if !errors.Is(err, ErrTooLarge) {
				return tree, err
			}
			// What the drawing names is a guess, and it can sit in a folder
			// of thousands: rather it alone than not at all.
			room.sub(room.n)
			if err := empty(dir); err != nil {
				return nil, err
			}
		}
	}
	if target != "" && needsFolder(target, contentType) {
		return r.get(ctx, w, room, root, dir, true, "")
	}
	if st.Size > r.limits.MaxFileBytes {
		return nil, fmt.Errorf("%w: %d bytes", ErrTooLarge, st.Size)
	}
	return r.get(ctx, w, room, full, dir, false, target)
}

// needsFolder reports whether a file opens others beside it.
func needsFolder(name, contentType string) bool {
	base, _, _ := strings.Cut(contentType, ";")
	return base == "text/html" || base == "application/xhtml+xml" || strings.EqualFold(path.Ext(name), ".gltf")
}

// maxSVGScan is how much of an SVG is searched for other files; a larger one
// is taken to name some.
const maxSVGScan = 8 << 20

// svgReference finds what an SVG can load another file with: a script, which
// can load anything and captures nothing, an @import, an href or src, or a CSS
// url(). References
// inside the file (#id), inlined (data:) and to other hosts are not siblings.
var svgReference = regexp.MustCompile(`(?i)<script|@import\s+(?:url\(\s*)?["']?\s*([^"')\s;]+)|(?:href|src)\s*=\s*["']\s*([^"'#\s][^"']*)|url\(\s*["']?\s*([^"'#)\s][^"')]*)`)

// hasHost matches a reference that names its own scheme or host.
var hasHost = regexp.MustCompile(`(?i)^(?:[a-z][a-z0-9+.-]*:|//)`)

func (r *Reader) svgNamesFiles(ctx context.Context, w *watch, p string) (bool, error) {
	body, err := r.call(ctx, w, "cat", url.Values{"arg": {p}, "length": {strconv.Itoa(maxSVGScan)}})
	if err != nil {
		return false, err
	}
	defer body.Close() //nolint:errcheck // read-only
	b, err := io.ReadAll(io.LimitReader(&progressReader{r: body, w: w}, maxSVGScan))
	if err != nil {
		return false, fmt.Errorf("ipfs: reading the drawing: %w", err)
	}
	if len(b) == maxSVGScan {
		return true, nil
	}
	for _, m := range svgReference.FindAllSubmatch(b, -1) {
		if ref := slices.Concat(m[1:]...); len(ref) == 0 || !hasHost.Match(ref) {
			return true, nil
		}
	}
	return false, nil
}

// empty removes what a fetch left in dir.
func empty(dir string) error {
	entries, err := os.ReadDir(dir)
	for _, e := range entries {
		err = errors.Join(err, os.Remove(filepath.Join(dir, e.Name())))
	}
	if err != nil {
		return fmt.Errorf("ipfs: emptying the staging folder: %w", err)
	}
	return nil
}

type stat struct {
	Type string
	Size int64
}

func (r *Reader) stat(ctx context.Context, w *watch, p string) (stat, error) {
	var st stat
	body, err := r.call(ctx, w, "files/stat", url.Values{"arg": {p}})
	if err != nil {
		return st, err
	}
	defer body.Close() //nolint:errcheck // read-only
	if err := json.NewDecoder(io.LimitReader(body, 64<<10)).Decode(&st); err != nil {
		return st, fmt.Errorf("ipfs: reading the node's answer: %w", err)
	}
	return st, nil
}

// contentType types a file the way an IPFS gateway does, extension first and
// then the leading bytes, because that is how its artist saw it served.
func (r *Reader) contentType(ctx context.Context, w *watch, p, name string) (string, error) {
	if t := typeByExtension(name); t != "" {
		return t, nil
	}
	body, err := r.call(ctx, w, "cat", url.Values{"arg": {p}, "length": {"3072"}})
	if err != nil {
		return "", err
	}
	defer body.Close() //nolint:errcheck // read-only
	head, err := io.ReadAll(io.LimitReader(body, 3072))
	if err != nil {
		return "", fmt.Errorf("ipfs: reading the first bytes: %w", err)
	}
	return sniff(head), nil
}

// get reads p as a tar stream, which carries one file or a whole folder in a
// single request, and writes each file into dir under a generated name: the
// names in the content are untrusted and never reach the file system.
func (r *Reader) get(ctx context.Context, w *watch, room *claim, p, dir string, folder bool, key string) (*Tree, error) {
	resp, err := r.request(ctx, w, "get", url.Values{"arg": {p}, "archive": {"true"}})
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close() //nolint:errcheck // read-only
	tree := &Tree{Files: map[string]File{}}
	left := r.limits.MaxFileBytes
	if folder {
		left = r.limits.MaxTreeBytes
	}
	body := &progressReader{r: resp.Body, w: w}
	tr := tar.NewReader(body)
	for paths := 0; ; paths++ {
		h, err := tr.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil, fmt.Errorf("ipfs: reading the content: %w", err)
		}
		if paths > r.limits.MaxPaths {
			return nil, fmt.Errorf("%w: more than %d paths", ErrTooLarge, r.limits.MaxPaths)
		}
		if h.Typeflag == tar.TypeDir {
			continue
		}
		if h.Typeflag != tar.TypeReg {
			continue // a symlink could only name something outside this work
		}
		name := key
		if folder {
			// The archive's first segment is the CID.
			_, name, _ = strings.Cut(h.Name, "/")
			if name == "" || path.Clean("/"+name) != "/"+name {
				return nil, fmt.Errorf("ipfs: refused a file named %q", h.Name)
			}
			if strings.Count(name, "/") >= r.limits.MaxDepth {
				return nil, fmt.Errorf("%w: deeper than %d folders", ErrTooLarge, r.limits.MaxDepth)
			}
		}
		if h.Size > left {
			return nil, fmt.Errorf("%w: past %d bytes", ErrTooLarge, left)
		}
		left -= h.Size
		f, err := r.store(tr, room, filepath.Join(dir, fmt.Sprintf("%d", paths)), name, h.Size)
		if err != nil {
			return nil, err
		}
		tree.Files[name] = f
	}
	// The node can only report a failure this late in a trailer, which is
	// filled in once the body has been read to its end.
	if _, err := io.Copy(io.Discard, body); err != nil {
		return nil, fmt.Errorf("ipfs: reading the content: %w", err)
	}
	if msg := resp.Trailer.Get("X-Stream-Error"); msg != "" {
		return nil, fmt.Errorf("ipfs: reading the content: %s", msg)
	}
	if len(tree.Files) == 0 {
		return nil, fmt.Errorf("%w: no files", ErrNotFound)
	}
	return tree, nil
}

// store writes one file, hashing it as the offline store will name it.
func (r *Reader) store(src io.Reader, room *claim, disk, name string, size int64) (File, error) {
	dir := filepath.Dir(disk)
	// Twice: the offline store takes its own copy before this one goes.
	if err := room.add(dir, 2*size); err != nil {
		return File{}, err
	}
	out, err := os.OpenFile(disk, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600) //nolint:gosec // a name generated under our own directory
	if err != nil {
		return File{}, fmt.Errorf("ipfs: staging a file: %w", err)
	}
	head := &headWriter{}
	sum := sha256.New()
	n, err := io.Copy(io.MultiWriter(&guardedWriter{w: out, r: r, dir: dir}, sum, head), src)
	if cerr := out.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return File{}, fmt.Errorf("ipfs: staging a file: %w", err)
	}
	room.sub(size) // this copy is on the disk now
	t := typeByExtension(name)
	if t == "" {
		t = sniff(head.b)
	}
	return File{Disk: disk, Size: n, SHA256: hex.EncodeToString(sum.Sum(nil)), ContentType: t}, nil
}

func (r *Reader) call(ctx context.Context, w *watch, method string, q url.Values) (io.ReadCloser, error) {
	resp, err := r.request(ctx, w, method, q)
	if err != nil {
		return nil, err
	}
	return resp.Body, nil
}

func (r *Reader) request(ctx context.Context, w *watch, method string, q url.Values) (*http.Response, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://feral-ipfs/api/v0/"+method+"?"+q.Encode(), nil)
	if err != nil {
		return nil, fmt.Errorf("ipfs: %w", err)
	}
	resp, err := r.client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("ipfs: asking the node: %w", err)
	}
	w.progress()
	if resp.StatusCode == http.StatusOK {
		return resp, nil
	}
	defer resp.Body.Close() //nolint:errcheck // read-only
	var answer struct{ Message string }
	b, _ := io.ReadAll(io.LimitReader(resp.Body, 4<<10))
	if json.Unmarshal(b, &answer) != nil || answer.Message == "" {
		answer.Message = resp.Status
	}
	// Both are answers about verified content, not a failure to reach it.
	if strings.Contains(answer.Message, "no link named") || strings.Contains(answer.Message, "file does not exist") {
		return nil, fmt.Errorf("%w: %s", ErrNotFound, answer.Message)
	}
	return nil, fmt.Errorf("ipfs: the node answered: %s", answer.Message)
}

// watch ends a fetch that stops receiving.
type watch struct {
	timer *time.Timer
	stall time.Duration
	last  atomic.Int64 // unix nanoseconds
}

func (w *watch) progress() {
	// At most once a second: this runs on every read.
	now := time.Now().UnixNano()
	if last := w.last.Load(); now-last >= int64(min(time.Second, w.stall/4)) {
		w.last.Store(now)
		w.timer.Reset(w.stall)
	}
}

type progressReader struct {
	r io.Reader
	w *watch
}

func (p *progressReader) Read(b []byte) (int, error) {
	n, err := p.r.Read(b)
	if n > 0 {
		p.w.progress()
	}
	return n, err //nolint:wrapcheck // io.Reader passes io.EOF through
}

// headWriter keeps the first bytes of a stream, for sniff.
type headWriter struct{ b []byte }

func (h *headWriter) Write(p []byte) (int, error) {
	if room := 3072 - len(h.b); room > 0 {
		h.b = append(h.b, p[:min(room, len(p))]...)
	}
	return len(p), nil
}

// types are the extensions artworks use. A table, not mime.TypeByExtension:
// that one reads the host's database, and a library typed differently on the
// next image is a work that stops running.
var types = map[string]string{
	".html": "text/html", ".htm": "text/html", ".xhtml": "application/xhtml+xml",
	".js": "text/javascript; charset=utf-8", ".mjs": "text/javascript; charset=utf-8",
	".css": "text/css; charset=utf-8", ".json": "application/json", ".map": "application/json",
	".wasm": "application/wasm", ".txt": "text/plain; charset=utf-8", ".csv": "text/csv; charset=utf-8",
	".xml": "text/xml; charset=utf-8", ".svg": "image/svg+xml", ".pdf": "application/pdf",
	".png": "image/png", ".apng": "image/apng", ".jpg": "image/jpeg", ".jpeg": "image/jpeg",
	".gif": "image/gif", ".webp": "image/webp", ".avif": "image/avif", ".bmp": "image/bmp",
	".ico": "image/x-icon", ".tif": "image/tiff", ".tiff": "image/tiff",
	".mp4": "video/mp4", ".m4v": "video/mp4", ".mov": "video/quicktime", ".webm": "video/webm",
	".mp3": "audio/mpeg", ".wav": "audio/wav", ".ogg": "audio/ogg", ".oga": "audio/ogg",
	".flac": "audio/flac", ".m4a": "audio/mp4", ".aac": "audio/aac",
	".glb": "model/gltf-binary", ".gltf": "model/gltf+json",
	".woff": "font/woff", ".woff2": "font/woff2", ".ttf": "font/ttf", ".otf": "font/otf",
}

func typeByExtension(name string) string { return types[strings.ToLower(path.Ext(name))] }

func sniff(head []byte) string {
	t := mimetype.Detect(head).String()
	// The declared charset of a page is the page's to state (Kubo's gateway
	// drops it for the same reason).
	if strings.HasPrefix(t, "text/html;") {
		return "text/html"
	}
	return t
}

func freeBytes(dir string) (int64, error) {
	var st syscall.Statfs_t
	if err := syscall.Statfs(dir, &st); err != nil {
		return 0, fmt.Errorf("statfs %s: %w", dir, err)
	}
	return int64(st.Bavail) * int64(st.Bsize), nil //nolint:gosec,unconvert // the field types differ per platform
}
