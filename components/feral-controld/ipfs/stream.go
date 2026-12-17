package ipfs

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"strings"
	"sync"
)

// A Stream is a single-file work that can be read while the rest of it is
// still arriving. It holds only bytes the walk has taken out of verified
// blocks, in file order, so a reader can never see a byte the CID does not
// name. What it cannot give early is the check that the file is as long as it
// says, which only the end of the read makes.
type Stream struct {
	mu     sync.Mutex
	cond   *sync.Cond
	f      *os.File // unlinked; goes away with the last reference
	size   int64
	have   int64
	ctype  string
	name   string
	done   bool
	err    error
	refs   int
	told   bool
	never  bool // the content cannot start from a prefix
	notify func(*Stream)
}

const (
	// streamPrefix is how much of a file is on disk before it is offered to a
	// reader: enough for the player to draw its first frame at once, so the
	// previous work does not give way to a loading cover.
	streamPrefix = 8 << 20
	// streamAfterIndex is how much media follows an MP4 index in the prefix.
	streamAfterIndex = 4 << 20
)

// newStream returns a stream holding one reference, the caller's.
func newStream(dir, name string, size int64, notify func(*Stream)) (*Stream, error) {
	f, err := os.CreateTemp(dir, "stream-*")
	if err != nil {
		return nil, fmt.Errorf("ipfs: %w", err)
	}
	if err := os.Remove(f.Name()); err != nil {
		_ = f.Close()
		return nil, fmt.Errorf("ipfs: %w", err)
	}
	s := &Stream{f: f, size: size, name: name, refs: 1, notify: notify}
	s.cond = sync.NewCond(&s.mu)
	return s, nil
}

// Size is the file's length, as its verified root block says.
func (s *Stream) Size() int64 { return s.size }

// ContentType is set from the time the stream is offered.
func (s *Stream) ContentType() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.ctype
}

// Retain adds a reference.
func (s *Stream) Retain() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.refs++
}

// Release drops a reference; the last one frees the file.
func (s *Stream) Release() {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.refs--; s.refs == 0 {
		_ = s.f.Close()
	}
}

// ReadAt reads at off, waiting until at least one byte there has arrived. It
// returns io.EOF at the end of the file, and the read's error for bytes that
// will never arrive.
func (s *Stream) ReadAt(ctx context.Context, p []byte, off int64) (int, error) {
	if off < 0 {
		return 0, errors.New("ipfs: negative offset")
	}
	if off >= s.size {
		return 0, io.EOF
	}
	stop := context.AfterFunc(ctx, func() {
		s.mu.Lock()
		defer s.mu.Unlock()
		s.cond.Broadcast()
	})
	defer stop()
	s.mu.Lock()
	defer s.mu.Unlock()
	for off >= s.have && !s.done && ctx.Err() == nil {
		s.cond.Wait()
	}
	if off >= s.have {
		if err := ctx.Err(); err != nil {
			return 0, err
		}
		if s.err != nil {
			return 0, s.err
		}
		return 0, ErrIncomplete
	}
	n := int(min(int64(len(p)), s.have-off))
	return s.f.ReadAt(p[:n], off)
}

// finish records how the read ended.
func (s *Stream) finish(err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.done, s.err = true, err
	s.cond.Broadcast()
}

// writer takes the file's bytes from the start. Each gateway tried gets its
// own: what an earlier one already delivered is the same bytes, verified the
// same way, and is skipped.
func (s *Stream) writer() io.Writer { return &streamWriter{s: s} }

type streamWriter struct {
	s   *Stream
	off int64
}

func (w *streamWriter) Write(p []byte) (int, error) {
	s := w.s
	end := w.off + int64(len(p))
	if end > s.size {
		return 0, fmt.Errorf("%w: the file is longer than it says", ErrUnsupported)
	}
	s.mu.Lock()
	var offer func(*Stream)
	if end > s.have {
		if _, err := s.f.WriteAt(p[s.have-w.off:], s.have); err != nil {
			s.mu.Unlock()
			return 0, err
		}
		s.have = end
		s.cond.Broadcast()
		if s.startable() {
			s.told, offer = true, s.notify
		}
	}
	s.mu.Unlock()
	w.off = end
	if offer != nil {
		offer(s)
	}
	return len(p), nil
}

// startable reports, once, that the prefix on disk is enough to start playing.
// Video whose index is ahead of the media starts from a prefix; anything else
// needs its whole file. GIF is left out on purpose: the player draws nothing
// until it has all of one, and shows a loading cover meanwhile. Caller holds
// s.mu.
func (s *Stream) startable() bool {
	if s.told || s.never || s.notify == nil || s.have < min(streamPrefix, s.size) || s.have == s.size {
		return false
	}
	if s.ctype == "" {
		head := make([]byte, 512)
		n, _ := s.f.ReadAt(head, 0)
		s.ctype = contentType(s.name, head[:n])
		// Sniffing knows only some MP4 brands, and a file named by its CID
		// has no extension. What has no moov atom is turned down below.
		if s.ctype == "application/octet-stream" && n >= 8 && string(head[4:8]) == "ftyp" {
			s.ctype = "video/mp4"
		}
	}
	switch {
	case s.ctype == "video/webm", strings.HasPrefix(s.ctype, "video/x-matroska"):
		return true
	case s.ctype == "video/mp4", s.ctype == "video/quicktime":
		return s.indexAhead()
	}
	s.never = true
	return false
}

// indexAhead walks the top-level atoms of an MP4 or QuickTime file: the moov
// index must come before the media, and be on disk with some media after it.
func (s *Stream) indexAhead() bool {
	var h [16]byte
	for pos := int64(0); pos+8 <= s.have; {
		if _, err := s.f.ReadAt(h[:8], pos); err != nil {
			return false
		}
		n, header := int64(binary.BigEndian.Uint32(h[:4])), int64(8)
		if n == 1 {
			if pos+16 > s.have {
				return false
			}
			if _, err := s.f.ReadAt(h[8:], pos+8); err != nil {
				return false
			}
			large := binary.BigEndian.Uint64(h[8:])
			if large > uint64(s.size) { // #nosec G115 -- size is not negative
				large = uint64(s.size) + 1 // #nosec G115
			}
			n, header = int64(large), 16 // #nosec G115 -- clamped above
		}
		switch string(h[4:8]) {
		case "moov":
			return s.have >= min(pos+n+streamAfterIndex, s.size)
		case "mdat":
			s.never = true
			return false
		}
		if n < header || n > s.size-pos {
			s.never = true
			return false
		}
		pos += n
	}
	return false
}

// streamFile feeds out from the blocks of one gateway's answer as they arrive,
// when the path asked for is a file.
func (r *Resolver) streamFile(bs *blocks, root cid, filePath string, out **Stream, notify func(*Stream)) {
	w := &walker{blocks: bs, limits: r.limits, wait: true}
	at, depth := root, 0
	if filePath != "" {
		for _, name := range strings.Split(filePath, "/") {
			nd, err := w.visit(at, depth)
			if err != nil {
				return
			}
			if at, err = w.lookup(nd, depth, name); err != nil {
				return
			}
			depth++
		}
	}
	nd, err := w.visit(at, depth)
	if err != nil {
		return
	}
	var size uint64
	switch {
	case nd.kind == typeRawBlock:
		size = uint64(len(nd.data))
	case (nd.kind == typeFile || nd.kind == typeRaw) && nd.hasSize:
		size = nd.filesize
	case nd.kind == typeFile || nd.kind == typeRaw:
		// The size the walk holds the blocks to (walker.file).
		size = uint64(len(nd.data))
		for _, n := range nd.blocksizes {
			size += n
		}
	default:
		return
	}
	if size > uint64(r.limits.Bytes) || size <= streamPrefix { // #nosec G115 -- a positive limit
		return
	}
	if *out == nil {
		name := ""
		if filePath != "" {
			name = path.Base(filePath)
		}
		if *out, err = newStream(r.spill, name, int64(size), notify); err != nil { // #nosec G115 -- under the limit
			return
		}
	}
	// A failure here is the read's own failure, which the walk after the
	// download reports.
	_, _ = w.file((*out).writer(), nd, depth)
}
