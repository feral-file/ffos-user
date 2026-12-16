package arweave

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"
)

// DefaultRequestTimeout bounds one HTTP request to a node.
const DefaultRequestTimeout = 15 * time.Second

// maxAnswerBytes caps any one node answer. A chunk is at most 256 KiB, base64
// 4/3 of that plus two proofs; a header is a few KiB.
const maxAnswerBytes = 1 << 20

// errMissing is a node saying it does not have the thing (HTTP 404).
var errMissing = errors.New("arweave: not found on this node")

// Node is one Arweave HTTP endpoint. Nothing it returns is trusted: the
// reader verifies headers and chunks itself.
type Node interface {
	// Endpoint names the node for logs and for Work.ReadFrom.
	Endpoint() string
	// Header returns the raw JSON of GET /tx/<id>.
	Header(ctx context.Context, id string) ([]byte, error)
	// Offset returns GET /tx/<id>/offset: the weave offset of the last byte
	// of the transaction's data, and its size.
	Offset(ctx context.Context, id string) (end, size int64, err error)
	// Chunk returns GET /chunk/<offset>: the data path and chunk bytes of
	// the chunk holding that weave byte.
	Chunk(ctx context.Context, offset int64) (dataPath, chunk []byte, err error)
	// Item returns the GraphQL answer describing a bundled data item.
	Item(ctx context.Context, id string) ([]byte, error)
	// Data returns GET /raw/<id>, an item's data, reading at most max+1
	// bytes so the caller can tell "too large" from "complete".
	Data(ctx context.Context, id string, max int64) ([]byte, error)
}

// NewHTTPClient returns the client nodes are called with: a timeout and no
// redirects, which would take a request to a host nobody configured.
func NewHTTPClient(timeout time.Duration) *http.Client {
	return &http.Client{
		Timeout:       timeout,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
}

// HTTPNode is a Node over the Arweave HTTP API (a node or an AR.IO gateway).
type HTTPNode struct {
	Base   string
	Client *http.Client
}

// Endpoint implements Node.
func (n *HTTPNode) Endpoint() string { return n.Base }

func (n *HTTPNode) get(ctx context.Context, path string) ([]byte, error) {
	return n.do(ctx, http.MethodGet, path, nil, maxAnswerBytes, false)
}

// do sends one request and reads at most limit bytes. With truncate, a longer
// body is returned cut at limit+1 instead of being an error.
func (n *HTTPNode) do(ctx context.Context, method, path string, body io.Reader, limit int64, truncate bool) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, method, strings.TrimSuffix(n.Base, "/")+path, body)
	if err != nil {
		return nil, err
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := n.Client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("arweave: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()
	b, err := io.ReadAll(io.LimitReader(resp.Body, limit+1))
	if err != nil {
		return nil, fmt.Errorf("arweave: %s%s: %w", n.Base, path, err)
	}
	if int64(len(b)) > limit && !truncate {
		return nil, fmt.Errorf("arweave: %s%s: answer exceeds %d bytes", n.Base, path, limit)
	}
	switch resp.StatusCode {
	case http.StatusOK:
		return b, nil
	case http.StatusNotFound:
		return nil, errMissing
	}
	// 202 is a pending transaction; 402 a gateway asking payment; 429/5xx a
	// busy node. All are "ask
	// another node", none says anything about the work.
	return nil, fmt.Errorf("arweave: %s%s: HTTP %d", n.Base, path, resp.StatusCode)
}

// Header implements Node.
func (n *HTTPNode) Header(ctx context.Context, id string) ([]byte, error) {
	return n.get(ctx, "/tx/"+id)
}

// Offset implements Node. The node answers both numbers as decimal strings.
func (n *HTTPNode) Offset(ctx context.Context, id string) (int64, int64, error) {
	b, err := n.get(ctx, "/tx/"+id+"/offset")
	if err != nil {
		return 0, 0, err
	}
	var o struct {
		Size   string `json:"size"`
		Offset string `json:"offset"`
	}
	if err := json.Unmarshal(b, &o); err != nil {
		return 0, 0, fmt.Errorf("%w: offset: %w", ErrMalformedAnswer, err)
	}
	end, e1 := strconv.ParseInt(o.Offset, 10, 64)
	size, e2 := strconv.ParseInt(o.Size, 10, 64)
	if e1 != nil || e2 != nil || end < 0 || size <= 0 || size > end+1 {
		return 0, 0, fmt.Errorf("%w: offset %q size %q", ErrMalformedAnswer, o.Offset, o.Size)
	}
	return end, size, nil
}

// Chunk implements Node.
func (n *HTTPNode) Chunk(ctx context.Context, offset int64) ([]byte, []byte, error) {
	b, err := n.get(ctx, "/chunk/"+strconv.FormatInt(offset, 10))
	if err != nil {
		return nil, nil, err
	}
	var c struct {
		Chunk    string `json:"chunk"`
		DataPath string `json:"data_path"`
	}
	if err := json.Unmarshal(b, &c); err != nil {
		return nil, nil, fmt.Errorf("%w: chunk: %w", ErrMalformedAnswer, err)
	}
	chunk, e1 := base64.RawURLEncoding.DecodeString(c.Chunk)
	path, e2 := base64.RawURLEncoding.DecodeString(c.DataPath)
	if e1 != nil || e2 != nil {
		return nil, nil, fmt.Errorf("%w: chunk or data_path is not base64url", ErrMalformedAnswer)
	}
	return path, chunk, nil
}

// itemQuery asks for everything a bundled item's signature covers except the
// data.
const itemQuery = `query($id: ID!){transaction(id:$id){signature anchor recipient owner{key} data{size} tags{name value}}}`

// Item implements Node.
func (n *HTTPNode) Item(ctx context.Context, id string) ([]byte, error) {
	q, err := json.Marshal(map[string]any{"query": itemQuery, "variables": map[string]string{"id": id}})
	if err != nil {
		return nil, err
	}
	return n.do(ctx, http.MethodPost, "/graphql", bytes.NewReader(q), maxAnswerBytes, false)
}

// Data implements Node.
func (n *HTTPNode) Data(ctx context.Context, id string, max int64) ([]byte, error) {
	return n.do(ctx, http.MethodGet, "/raw/"+id, nil, max, true)
}
