package ipfs

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// pausedGateway serves body but holds back everything after the first cut
// bytes until the returned channel is closed.
func pausedGateway(t *testing.T, body []byte, cut int) (string, chan struct{}) {
	t.Helper()
	release := make(chan struct{})
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write(body[:cut])
		w.(http.Flusher).Flush()
		select {
		case <-release:
		case <-r.Context().Done():
			return
		}
		_, _ = w.Write(body[cut:])
	}))
	t.Cleanup(s.Close)
	return s.URL, release
}

// atom is one top-level MP4 atom of n bytes.
func atom(kind string, n int) []byte {
	b := make([]byte, n)
	binary.BigEndian.PutUint32(b, uint32(n)) // #nosec G115 -- test length
	copy(b[4:], kind)
	// No two chunks alike, so every chunk is its own block.
	for i := 8; i < n; i++ {
		b[i] = byte(i % 251)
	}
	return b
}

func movie(order ...string) []byte {
	ftyp := append(atom("ftyp", 8), "isom\x00\x00\x02\x00"...)
	binary.BigEndian.PutUint32(ftyp, uint32(len(ftyp))) // #nosec G115
	out := ftyp
	for _, kind := range order {
		size := 1 << 20
		if kind == "mdat" {
			size = 14 << 20
		}
		out = append(out, atom(kind, size)...)
	}
	return out
}

func chunks(data []byte) (block, []block) {
	var parts []string
	for len(data) > 0 {
		n := min(len(data), 1<<20)
		parts = append(parts, string(data[:n]))
		data = data[n:]
	}
	return chunkedFile(parts...)
}

type streamRead struct {
	stream chan *Stream
	result chan error
}

func startRead(t *testing.T, endpoint string, root block) streamRead {
	t.Helper()
	out := streamRead{make(chan *Stream, 1), make(chan error, 1)}
	r := NewResolver([]string{endpoint}, t.TempDir(), time.Minute, nil)
	req := request(root, "")
	req.OnStream = func(s *Stream) { s.Retain(); out.stream <- s }
	go func() {
		tree, err := r.Resolve(context.Background(), req)
		tree.Close()
		out.result <- err
	}()
	return out
}

func TestStreamServesAPrefixWhileTheRestArrives(t *testing.T) {
	data := movie("moov", "mdat")
	root, leaves := chunks(data)
	body := car(append([]block{root}, leaves...)...)
	endpoint, release := pausedGateway(t, body, 10<<20)
	read := startRead(t, endpoint, root)

	var s *Stream
	select {
	case s = <-read.stream:
	case <-time.After(10 * time.Second):
		t.Fatal("no stream while the gateway still holds the rest")
	}
	defer s.Release()
	assert.Equal(t, int64(len(data)), s.Size())
	assert.Equal(t, "video/mp4", s.ContentType())
	head := make([]byte, 4096)
	n, err := s.ReadAt(context.Background(), head, 0)
	require.NoError(t, err)
	assert.Equal(t, data[:n], head[:n])

	// The end is not there yet: the read waits, and gives up with its context.
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	_, err = s.ReadAt(ctx, head, int64(len(data)-1))
	assert.ErrorIs(t, err, context.DeadlineExceeded)

	close(release)
	require.NoError(t, <-read.result)
	got := make([]byte, 0, len(data))
	for off := int64(0); ; {
		n, err := s.ReadAt(context.Background(), head, off)
		if errors.Is(err, io.EOF) {
			break
		}
		require.NoError(t, err)
		got = append(got, head[:n]...)
		off += int64(n)
	}
	assert.True(t, bytes.Equal(data, got))
}

// A block the CID does not name ends the stream at the last verified byte.
func TestStreamNeverGivesAnUnverifiedByte(t *testing.T) {
	data := movie("moov", "mdat")
	root, leaves := chunks(data)
	bad := block{cid: leaves[12].cid, data: bytes.Repeat([]byte{0xee}, len(leaves[12].data))}
	sent := append(append([]block{root}, leaves[:12]...), bad)
	sent = append(sent, leaves[13:]...)
	read := startRead(t, gateway(t, 200, car(sent...)), root)
	require.Error(t, <-read.result)
	s := <-read.stream
	defer s.Release()

	buf := make([]byte, 1<<20)
	var off int64
	for {
		n, err := s.ReadAt(context.Background(), buf, off)
		if err != nil {
			assert.ErrorIs(t, err, ErrIncomplete)
			break
		}
		require.Equal(t, data[off:off+int64(n)], buf[:n])
		off += int64(n)
	}
	assert.Equal(t, int64(12<<20), off)
}

func TestStreamOnlyWhatCanStartFromAPrefix(t *testing.T) {
	for name, data := range map[string][]byte{
		"index after media": movie("mdat", "moov"),
		"not media":         bytes.Repeat([]byte("<html>"), 3<<20),
		"small":             movie("moov")[:1<<20],
	} {
		root, leaves := chunks(data)
		read := startRead(t, gateway(t, 200, car(append([]block{root}, leaves...)...)), root)
		require.NoError(t, <-read.result, name)
		assert.Empty(t, read.stream, name)
	}
}
