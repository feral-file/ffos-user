package ipfs

import (
	"crypto/sha256"
	"encoding/binary"
	"fmt"
	"io"
	"math/bits"
	"os"
	"strconv"
	"strings"
	"sync"

	"google.golang.org/protobuf/encoding/protowire"
)

const (
	codecRaw   = 0x55
	codecDagPB = 0x70

	hashIdentity = 0x00
	hashSHA256   = 0x12

	// maxDepth bounds the tree walk; maxNodes the blocks visited, so a tree
	// that names one block over and over cannot run for ever.
	maxDepth = 32
	maxNodes = 1 << 17
)

// cid is a parsed binary CIDv1 (or CIDv0, read as dag-pb).
type cid struct {
	codec  uint64
	hash   uint64
	digest string
}

// readCID parses the binary CID at the start of b and returns its length.
func readCID(b []byte) (cid, int, error) {
	// CIDv0 is a bare sha2-256 multihash.
	if len(b) >= 34 && b[0] == hashSHA256 && b[1] == sha256.Size {
		return cid{codecDagPB, hashSHA256, string(b[2:34])}, 34, nil
	}
	n := 0
	next := func() (uint64, bool) {
		v, k := binary.Uvarint(b[n:])
		if k <= 0 {
			return 0, false
		}
		n += k
		return v, true
	}
	version, ok1 := next()
	codec, ok2 := next()
	hash, ok3 := next()
	size, ok4 := next()
	if !ok1 || !ok2 || !ok3 || !ok4 || version != 1 || size > uint64(len(b)-n) {
		return cid{}, 0, fmt.Errorf("%w: a CID does not decode", ErrIncomplete)
	}
	end := n + int(size) // #nosec G115 -- size <= len(b)-n, checked above
	return cid{codec, hash, string(b[n:end])}, end, nil
}

// supported refuses the CIDs this reader cannot verify or decode.
func (c cid) supported() error {
	if c.codec != codecRaw && c.codec != codecDagPB {
		return fmt.Errorf("%w: codec 0x%x", ErrUnsupported, c.codec)
	}
	if c.hash != hashIdentity && (c.hash != hashSHA256 || len(c.digest) != sha256.Size) {
		return fmt.Errorf("%w: hash function 0x%x", ErrUnsupported, c.hash)
	}
	return nil
}

// blocks holds the blocks of one answer in a file on disk, keyed by the
// sha2-256 the reader computed itself; that key is the whole verification.
// Only the index is in memory, so a work's size is bounded by disk.
type blocks struct {
	f *os.File
	// mu lets a streaming walk read blocks while the download adds them.
	mu       sync.Mutex
	cond     *sync.Cond
	off      int64
	index    map[string]span
	finished bool
	// fetch, when set, supplies a block the answer does not carry. What it
	// returns is hashed here like any other block.
	fetch func(c cid) ([]byte, error)
}

type span struct {
	off int64
	n   int
}

func newBlocks(dir string) (*blocks, error) {
	f, err := os.CreateTemp(dir, "blocks-*")
	if err != nil {
		return nil, fmt.Errorf("ipfs: %w", err)
	}
	bs := &blocks{f: f, index: map[string]span{}}
	bs.cond = sync.NewCond(&bs.mu)
	return bs, nil
}

func (bs *blocks) close() {
	_ = bs.f.Close()
	_ = os.Remove(bs.f.Name())
}

func (bs *blocks) add(data []byte) error {
	sum := sha256.Sum256(data)
	key := string(sum[:])
	bs.mu.Lock()
	defer bs.mu.Unlock()
	if _, have := bs.index[key]; have {
		return nil
	}
	if _, err := bs.f.WriteAt(data, bs.off); err != nil {
		return fmt.Errorf("ipfs: writing a block: %w", err)
	}
	bs.index[key] = span{bs.off, len(data)}
	bs.off += int64(len(data))
	bs.cond.Broadcast()
	return nil
}

// setFetch sets or clears the supplier of blocks the answer lacks.
func (bs *blocks) setFetch(fn func(c cid) ([]byte, error)) {
	bs.mu.Lock()
	defer bs.mu.Unlock()
	bs.fetch = fn
}

// canFetch says whether a missing block can still be supplied.
func (bs *blocks) canFetch() bool {
	bs.mu.Lock()
	defer bs.mu.Unlock()
	return bs.fetch != nil
}

// has says whether the block is here.
func (bs *blocks) has(c cid) bool {
	bs.mu.Lock()
	defer bs.mu.Unlock()
	_, ok := bs.index[c.digest]
	return ok
}

// finish says no more blocks are coming.
func (bs *blocks) finish() {
	bs.mu.Lock()
	defer bs.mu.Unlock()
	bs.finished = true
	bs.cond.Broadcast()
}

// await blocks until c is here or no more blocks are coming.
func (bs *blocks) await(c cid) {
	if c.hash != hashSHA256 {
		return
	}
	bs.mu.Lock()
	defer bs.mu.Unlock()
	for {
		if _, have := bs.index[c.digest]; have || bs.finished {
			return
		}
		bs.cond.Wait()
	}
}

func (bs *blocks) get(c cid) ([]byte, error) {
	if err := c.supported(); err != nil {
		return nil, err
	}
	if c.hash == hashIdentity {
		return []byte(c.digest), nil
	}
	bs.mu.Lock()
	at, ok := bs.index[c.digest]
	fetch := bs.fetch
	bs.mu.Unlock()
	if !ok && fetch != nil {
		raw, err := fetch(c)
		if err != nil {
			return nil, err
		}
		if err := bs.add(raw); err != nil {
			return nil, err
		}
		bs.mu.Lock()
		at, ok = bs.index[c.digest]
		bs.mu.Unlock()
	}
	if !ok {
		return nil, ErrIncomplete
	}
	data := make([]byte, at.n)
	if _, err := bs.f.ReadAt(data, at.off); err != nil {
		return nil, fmt.Errorf("ipfs: reading a block back: %w", err)
	}
	return data, nil
}

type link struct {
	name string
	to   cid
}

// UnixFS Data.Type values.
const (
	typeRaw       = 0
	typeDirectory = 1
	typeFile      = 2
	typeSymlink   = 4
	typeShard     = 5
	// typeRawBlock marks a raw-codec block, which has no UnixFS envelope.
	typeRawBlock = -1
)

type node struct {
	kind       int
	data       []byte
	links      []link
	filesize   uint64
	hasSize    bool
	blocksizes []uint64
	fanout     uint64
}

func (bs *blocks) node(c cid) (*node, error) {
	raw, err := bs.get(c)
	if err != nil {
		return nil, err
	}
	if c.codec == codecRaw {
		return &node{kind: typeRawBlock, data: raw}, nil
	}
	return parseNode(raw)
}

// fields calls fn for every field of a protobuf message: v for a varint, b for
// a length-delimited one.
func fields(msg []byte, fn func(num protowire.Number, v uint64, b []byte) error) error {
	for len(msg) > 0 {
		num, typ, n := protowire.ConsumeTag(msg)
		if n < 0 {
			return fmt.Errorf("%w: a block is not protobuf", ErrUnsupported)
		}
		msg = msg[n:]
		var v uint64
		var b []byte
		switch typ {
		case protowire.VarintType:
			v, n = protowire.ConsumeVarint(msg)
		case protowire.BytesType:
			b, n = protowire.ConsumeBytes(msg)
		default:
			n = protowire.ConsumeFieldValue(num, typ, msg)
		}
		if n < 0 {
			return fmt.Errorf("%w: a block is not protobuf", ErrUnsupported)
		}
		msg = msg[n:]
		if err := fn(num, v, b); err != nil {
			return err
		}
	}
	return nil
}

// parseNode decodes a dag-pb block holding UnixFS data. Both field orders of
// PBNode are accepted.
func parseNode(raw []byte) (*node, error) {
	nd := &node{}
	var unixfs []byte
	err := fields(raw, func(num protowire.Number, _ uint64, b []byte) error {
		switch num {
		case 1:
			unixfs = b
		case 2:
			var l link
			var hash []byte
			if err := fields(b, func(num protowire.Number, _ uint64, b []byte) error {
				switch num {
				case 1:
					hash = b
				case 2:
					l.name = string(b)
				}
				return nil
			}); err != nil {
				return err
			}
			c, n, err := readCID(hash)
			if err != nil || n != len(hash) {
				return fmt.Errorf("%w: a link's CID does not decode", ErrUnsupported)
			}
			l.to = c
			nd.links = append(nd.links, l)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	if unixfs == nil {
		return nil, fmt.Errorf("%w: dag-pb block with no UnixFS data", ErrUnsupported)
	}
	hasType := false
	err = fields(unixfs, func(num protowire.Number, v uint64, b []byte) error {
		switch num {
		case 1:
			nd.kind, hasType = int(min(v, 1<<16)), true // #nosec G115 -- capped
		case 2:
			nd.data = b
		case 3:
			nd.filesize, nd.hasSize = v, true
		case 4:
			if b == nil {
				nd.blocksizes = append(nd.blocksizes, v)
				return nil
			}
			for len(b) > 0 { // packed spelling
				x, n := protowire.ConsumeVarint(b)
				if n < 0 {
					return fmt.Errorf("%w: blocksizes", ErrUnsupported)
				}
				nd.blocksizes, b = append(nd.blocksizes, x), b[n:]
			}
		case 6:
			nd.fanout = v
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	if !hasType {
		return nil, fmt.Errorf("%w: UnixFS data with no type", ErrUnsupported)
	}
	return nd, nil
}

// walker reads files and directories out of one answer's blocks, within limits.
type walker struct {
	blocks *blocks
	limits Limits
	bytes  int64
	nodes  int
	// wait makes visit wait for a block still to be downloaded.
	wait bool
}

func (w *walker) visit(c cid, depth int) (*node, error) {
	w.nodes++
	if depth > maxDepth || w.nodes > maxNodes {
		return nil, fmt.Errorf("%w: the tree is too deep or has too many blocks", ErrTooLarge)
	}
	if w.wait {
		w.blocks.await(c)
	}
	return w.blocks.node(c)
}

// file writes the bytes of the file at nd to dst and returns how many,
// counting them against the limit.
func (w *walker) file(dst io.Writer, nd *node, depth int) (uint64, error) {
	switch nd.kind {
	case typeRawBlock, typeRaw, typeFile:
	default:
		return 0, fmt.Errorf("%w: UnixFS type %d inside a file", ErrUnsupported, nd.kind)
	}
	w.bytes += int64(len(nd.data))
	if w.bytes > w.limits.Bytes {
		return 0, fmt.Errorf("%w: over %d bytes", ErrTooLarge, w.limits.Bytes)
	}
	if nd.kind == typeFile && len(nd.links) != len(nd.blocksizes) {
		return 0, fmt.Errorf("%w: links and blocksizes disagree", ErrUnsupported)
	}
	k, err := dst.Write(nd.data)
	if err != nil {
		return 0, fmt.Errorf("ipfs: writing a file: %w", err)
	}
	n := uint64(k) // #nosec G115 -- a write count is not negative
	for i, l := range nd.links {
		child, err := w.visit(l.to, depth+1)
		if err != nil {
			return 0, err
		}
		m, err := w.file(dst, child, depth+1)
		if err != nil {
			return 0, err
		}
		if nd.kind == typeFile && m != nd.blocksizes[i] {
			return 0, fmt.Errorf("%w: a block is not the size its parent says", ErrUnsupported)
		}
		n += m
	}
	if nd.hasSize && n != nd.filesize {
		return 0, fmt.Errorf("%w: the file is not the size it says", ErrUnsupported)
	}
	return n, nil
}

// shardPrefix is the length of the hex bucket prefix on a HAMT link name.
func shardPrefix(fanout uint64) (int, error) {
	if fanout < 8 || fanout > 1024 || bits.OnesCount64(fanout) != 1 {
		return 0, fmt.Errorf("%w: HAMT fanout %d", ErrUnsupported, fanout)
	}
	return len(strconv.FormatUint(fanout-1, 16)), nil
}

func checkName(name string) error {
	if name == "" || name == "." || name == ".." || strings.Contains(name, "/") {
		return fmt.Errorf("%w: directory entry name %q", ErrUnsupported, name)
	}
	return nil
}

// entries calls fn for each entry of the directory at nd, plain or sharded.
// With partial, a shard block the answer does not carry is skipped: a gateway
// sends only the shards on the path asked for.
func (w *walker) entries(nd *node, depth int, partial bool, fn func(name string, to cid) error) error {
	switch nd.kind {
	case typeDirectory:
		for _, l := range nd.links {
			if err := checkName(l.name); err != nil {
				return err
			}
			if err := fn(l.name, l.to); err != nil {
				return err
			}
		}
		return nil
	case typeShard:
		prefix, err := shardPrefix(nd.fanout)
		if err != nil {
			return err
		}
		for _, l := range nd.links {
			switch {
			case len(l.name) < prefix:
				return fmt.Errorf("%w: HAMT link name %q", ErrUnsupported, l.name)
			case len(l.name) > prefix:
				if err := checkName(l.name[prefix:]); err != nil {
					return err
				}
				if err := fn(l.name[prefix:], l.to); err != nil {
					return err
				}
			default:
				// A gateway sends only the shards on the path; a block
				// supplier can be asked for the rest.
				if partial && !w.blocks.has(l.to) && !w.blocks.canFetch() {
					continue
				}
				child, err := w.visit(l.to, depth+1)
				if err != nil {
					return err
				}
				if child.kind != typeShard {
					return fmt.Errorf("%w: a HAMT shard links to something else", ErrUnsupported)
				}
				if err := w.entries(child, depth+1, partial, fn); err != nil {
					return err
				}
			}
		}
		return nil
	default:
		return fmt.Errorf("%w: a path goes through something that is not a directory", ErrNotFound)
	}
}

// lookup returns the entry name of the directory at nd. A HAMT is searched
// through the shards the answer carries instead of by hashing the name: the
// shards are verified, so a name found in one is in the directory.
func (w *walker) lookup(nd *node, depth int, name string) (cid, error) {
	var found []cid
	err := w.entries(nd, depth, true, func(n string, to cid) error {
		if n == name {
			found = append(found, to)
		}
		return nil
	})
	switch {
	case err != nil:
		return cid{}, err
	case len(found) == 1:
		return found[0], nil
	case len(found) > 1:
		return cid{}, fmt.Errorf("%w: %q twice in one directory", ErrUnsupported, name)
	case nd.kind == typeShard:
		// Absent, or its shard was not sent: another gateway may tell.
		return cid{}, fmt.Errorf("%w: no shard carries %q", ErrIncomplete, name)
	default:
		return cid{}, fmt.Errorf("%w: no %q in the directory", ErrNotFound, name)
	}
}
