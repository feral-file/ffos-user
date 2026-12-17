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
	"strconv"
	"strings"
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
}

// Reader reads works through one node.
type Reader struct {
	client *http.Client
	limits Limits
	free   func(dir string) (int64, error)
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
//   - A folder opens its index.html, as a gateway serves it.
func (r *Reader) Fetch(ctx context.Context, ref contentpath.IPFSRef, dir string) (*Tree, error) {
	ctx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	w := &watch{timer: time.AfterFunc(r.limits.Stall, func() { cancel(ErrStalled) }), stall: r.limits.Stall}
	defer w.timer.Stop()
	tree, err := r.fetch(ctx, w, ref, dir)
	// The HTTP client reports a canceled request, not why.
	if cause := context.Cause(ctx); err != nil && errors.Is(cause, ErrStalled) {
		return nil, fmt.Errorf("%w for %s", ErrStalled, r.limits.Stall)
	}
	return tree, err
}

func (r *Reader) fetch(ctx context.Context, w *watch, ref contentpath.IPFSRef, dir string) (*Tree, error) {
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
		return r.get(ctx, w, root, dir, true, "")
	}
	contentType, err := r.contentType(ctx, w, full, target)
	if err != nil {
		return nil, err
	}
	if target != "" && needsFolder(target, contentType) {
		return r.get(ctx, w, root, dir, true, "")
	}
	if st.Size > r.limits.MaxFileBytes {
		return nil, fmt.Errorf("%w: %d bytes", ErrTooLarge, st.Size)
	}
	return r.get(ctx, w, full, dir, false, target)
}

// needsFolder reports whether a file opens others beside it.
func needsFolder(name, contentType string) bool {
	base, _, _ := strings.Cut(contentType, ";")
	return base == "text/html" || base == "application/xhtml+xml" || strings.EqualFold(path.Ext(name), ".gltf")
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
func (r *Reader) get(ctx context.Context, w *watch, p, dir string, folder bool, key string) (*Tree, error) {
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
		f, err := r.store(tr, filepath.Join(dir, fmt.Sprintf("%d", paths)), name, h.Size)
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
func (r *Reader) store(src io.Reader, disk, name string, size int64) (File, error) {
	free, err := r.free(filepath.Dir(disk))
	if err != nil {
		return File{}, fmt.Errorf("ipfs: checking free space: %w", err)
	}
	// Twice: the offline store takes its own copy before this one goes.
	if free-2*size < r.limits.MinFreeBytes {
		return File{}, ErrDiskFull
	}
	out, err := os.OpenFile(disk, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600) //nolint:gosec // a name generated under our own directory
	if err != nil {
		return File{}, fmt.Errorf("ipfs: staging a file: %w", err)
	}
	head := &headWriter{}
	sum := sha256.New()
	n, err := io.Copy(io.MultiWriter(out, sum, head), src)
	if cerr := out.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return File{}, fmt.Errorf("ipfs: staging a file: %w", err)
	}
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
