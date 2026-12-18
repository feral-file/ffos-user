package ipfs

import (
	"context"
	"encoding/base32"
	"encoding/binary"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// DefaultKuboSocket is where users/feralfile's feral-ipfs.service puts its API.
const DefaultKuboSocket = "/run/user/1000/feral-ipfs.sock"

// kuboSource names the local node among a read's sources.
const kuboSource = "kubo"

// kubo is a client of the local Kubo node's RPC API on a unix socket. The
// socket is the node's only door (it has no gateway and listens on nothing),
// and controld its only client. What the node returns is not trusted: blocks
// are hashed by the caller.
type kubo struct {
	client *http.Client
}

func newKubo(socket string) *kubo {
	return &kubo{client: &http.Client{
		Transport: &http.Transport{
			DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
				return (&net.Dialer{}).DialContext(ctx, "unix", socket)
			},
			DisableKeepAlives: true,
		},
		// The node is local; a redirect would be a mistake.
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}}
}

func (k *kubo) post(ctx context.Context, cmd string, q url.Values) (*http.Response, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://kubo/api/v0/"+cmd+"?"+q.Encode(), nil)
	if err != nil {
		return nil, err
	}
	resp, err := k.client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("ipfs: the local node: %w", err)
	}
	if resp.StatusCode != http.StatusOK {
		_ = resp.Body.Close()
		return nil, fmt.Errorf("ipfs: the local node answers HTTP %d to %s", resp.StatusCode, cmd)
	}
	return resp, nil
}

// block asks for one block, waiting at most wait for it to be found.
func (k *kubo) block(ctx context.Context, c string, wait time.Duration) ([]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, wait)
	defer cancel()
	resp, err := k.post(ctx, "block/get", url.Values{"arg": {c}})
	if err != nil {
		return nil, err
	}
	defer func() { _ = resp.Body.Close() }()
	b, err := io.ReadAll(io.LimitReader(resp.Body, maxBlockBytes+1))
	switch {
	case err != nil:
		return nil, fmt.Errorf("ipfs: the local node: %w", err)
	case len(b) > maxBlockBytes:
		return nil, fmt.Errorf("%w: a block over %d bytes", ErrIncomplete, maxBlockBytes)
	}
	return b, nil
}

// export streams the CAR of the DAG under c.
func (k *kubo) export(ctx context.Context, c string) (io.ReadCloser, error) {
	resp, err := k.post(ctx, "dag/export", url.Values{"arg": {c}})
	if err != nil {
		return nil, err
	}
	return resp.Body, nil
}

// String is the CID as a base32 CIDv1, the form the node takes.
func (c cid) String() string {
	b := binary.AppendUvarint(nil, 1)
	b = binary.AppendUvarint(b, c.codec)
	b = binary.AppendUvarint(b, c.hash)
	b = binary.AppendUvarint(b, uint64(len(c.digest)))
	b = append(b, c.digest...)
	return "b" + strings.ToLower(base32.StdEncoding.WithPadding(base32.NoPadding).EncodeToString(b))
}
