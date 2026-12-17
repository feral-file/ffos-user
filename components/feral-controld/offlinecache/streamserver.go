package offlinecache

import (
	"bufio"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net"
	"os"
	"path/filepath"
	"strings"
	"time"

	"go.uber.org/zap"

	"github.com/feral-file/ffos-user/components/feral-controld/ipfs"
)

// The stream socket is how the player reads a work that is still being read.
//
// # The whole surface
//
// The player host connects, names one source and gets its size and type. It
// then hands the connected descriptor to the sandboxed media worker, which has
// no network and cannot reach the socket's path: the only thing artwork code
// can say on it is "offset and length", about the one file the hello named.
//
//	host:    "ff-stream 1 <source>\n"
//	server:  "ok <size> <content-type>\n" | "no\n"
//	worker:  uint64 offset, uint32 length (both big endian)
//	server:  uint32 n, n bytes            (n = 0 at end of file)
//
// Nothing else is a message: a bad length or a read that cannot be answered
// closes the connection. A second hello is read as a request and is one.
//
// Only bytes taken out of verified blocks are ever sent (ipfs.Stream).

// StreamSocketName is the socket's name under the cache root, which is the one
// directory the player already knows.
const StreamSocketName = ".stream.sock"

const (
	streamMaxRead    = 1 << 20
	streamMaxClients = 8
	// streamHelloTimeout bounds the one line the host owes at once.
	streamHelloTimeout = 5 * time.Second
	streamMaxHello     = 16 << 10
)

// StreamSource finds the running read of a source (DeviceLocalMaterializer).
type StreamSource interface {
	Stream(source string) (*ipfs.Stream, bool)
}

// ServeStreams listens on root/StreamSocketName until ctx ends.
func ServeStreams(ctx context.Context, root string, source StreamSource, logger *zap.Logger) error {
	name := filepath.Join(root, StreamSocketName)
	if err := os.MkdirAll(root, 0o750); err != nil {
		return fmt.Errorf("device-local: stream socket: %w", err)
	}
	if err := os.Remove(name); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("device-local: stream socket: %w", err)
	}
	listener, err := (&net.ListenConfig{}).Listen(ctx, "unix", name)
	if err != nil {
		return fmt.Errorf("device-local: stream socket: %w", err)
	}
	if err := os.Chmod(name, 0o600); err != nil {
		_ = listener.Close()
		return fmt.Errorf("device-local: stream socket: %w", err)
	}
	context.AfterFunc(ctx, func() { _ = listener.Close() })
	clients := make(chan struct{}, streamMaxClients)
	go func() {
		for {
			conn, err := listener.Accept()
			if err != nil {
				if ctx.Err() == nil {
					logger.Warn("device-local: stream socket stopped", zap.Error(err))
				}
				return
			}
			select {
			case clients <- struct{}{}:
			default:
				_ = conn.Close()
				continue
			}
			go func() {
				defer func() { <-clients }()
				serveStream(ctx, conn, source)
			}()
		}
	}()
	return nil
}

func serveStream(ctx context.Context, conn net.Conn, source StreamSource) {
	defer func() { _ = conn.Close() }()
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	context.AfterFunc(ctx, func() { _ = conn.Close() })

	_ = conn.SetReadDeadline(time.Now().Add(streamHelloTimeout))
	in := bufio.NewReaderSize(conn, streamMaxHello)
	line, err := in.ReadSlice('\n')
	if err != nil {
		return
	}
	name, ok := strings.CutPrefix(strings.TrimSuffix(string(line), "\n"), "ff-stream 1 ")
	if !ok {
		return
	}
	stream, ok := source.Stream(name)
	if !ok {
		_, _ = io.WriteString(conn, "no\n")
		return
	}
	defer stream.Release()
	if _, err := fmt.Fprintf(conn, "ok %d %s\n", stream.Size(), stream.ContentType()); err != nil {
		return
	}
	// The descriptor stays open as long as the work is on screen.
	_ = conn.SetReadDeadline(time.Time{})

	request := make([]byte, 12)
	reply := make([]byte, 4+streamMaxRead)
	for {
		if _, err := io.ReadFull(in, request); err != nil {
			return
		}
		offset := binary.BigEndian.Uint64(request)
		length := binary.BigEndian.Uint32(request[8:])
		if length == 0 || length > streamMaxRead {
			return
		}
		n := 0
		if offset < uint64(stream.Size()) { // #nosec G115 -- a size is not negative
			n, err = stream.ReadAt(ctx, reply[4:4+length], int64(offset)) // #nosec G115 -- under the size
			if err != nil && !errors.Is(err, io.EOF) {
				return
			}
		}
		binary.BigEndian.PutUint32(reply, uint32(n)) // #nosec G115 -- at most streamMaxRead
		if _, err := conn.Write(reply[:4+n]); err != nil {
			return
		}
	}
}
