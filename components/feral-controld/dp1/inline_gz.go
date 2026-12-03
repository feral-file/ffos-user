package dp1

import (
	"bytes"
	"compress/gzip"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
)

// MaxInflatedInlineBytes is the most document a compressed inline playlist
// (`dp1_call_gz`, feral-file/feral-file#3597) may inflate to. Senders mirror
// it: ff-app, ff-cli, the Play SDK and ff3 refuse to compress a document
// larger than this and send it by URL instead.
//
// Why this value: it is what a plain sealed `dp1_call` can already carry.
// Every ingress bounds a message at 4 MiB (control.MaxCompactBytes,
// hub.MAX_REQUEST_BODY_BYTES, relayer.MAX_MESSAGE_BYTES,
// relaywire.MaxMessageBytes), and JWS-in-JWE base64 inflates plaintext by
// 16/9, so 4 MiB × 9/16 = 2.25 MiB of document is today's effective inline
// size. Compression makes a cast of that size cheaper to carry; it must not
// make a larger one possible yet. The device's status push carries every
// item, and relay v2 refuses any message over 4 MiB, so a playlist bigger
// than this plays with no status reaching the phone (the push fails and is
// not retried). Raise this only after status stops carrying the full item
// list (#3597 phase 5).
const MaxInflatedInlineBytes = 9 * (4 << 20) / 16

// maxCompressedInlineBytes bounds the decoded gzip stream: an incompressible
// document at the cap still fits, with room to spare for gzip's framing.
const maxCompressedInlineBytes = MaxInflatedInlineBytes + MaxInflatedInlineBytes/1024 + 1024

// ErrInlineGzip marks every refusal of a `dp1_call_gz` value, so a caller can
// answer it as a malformed request rather than a device failure.
var ErrInlineGzip = errors.New("invalid dp1_call_gz")

// InflateInline decodes a `dp1_call_gz` value: standard base64 (RFC 4648 §4,
// padded) of the gzip of the exact DP-1 document JSON. It returns the
// document bytes, which are what the schema gate, CheckInlineCast and
// sigverify.Verify must see: a signer covered the document, never its
// compressed form.
//
// Inflation stops one byte past MaxInflatedInlineBytes, so a decompression
// bomb costs at most that much memory before it is refused. Callers still
// run under the command router's heavy gate (commandrouter/gate.go), which
// bounds how many of these run at once. This is the same bounded-read shape
// as onchfs's gzip handling, without its shared budget: one request inflates
// one document.
func InflateInline(encoded string) ([]byte, error) {
	if encoded == "" {
		return nil, fmt.Errorf("%w: empty", ErrInlineGzip)
	}
	// The compressed form of an admissible document is never larger than the
	// document itself plus gzip's framing (a stored block costs 5 bytes per
	// 64 KiB, plus the header and trailer); refusing a larger value before
	// decoding keeps a hostile one from costing a decode at all.
	if base64.StdEncoding.DecodedLen(len(encoded)) > maxCompressedInlineBytes {
		return nil, fmt.Errorf("%w: compressed value exceeds %d bytes", ErrInlineGzip, maxCompressedInlineBytes)
	}
	compressed, err := base64.StdEncoding.Strict().DecodeString(encoded)
	if err != nil {
		return nil, fmt.Errorf("%w: base64: %w", ErrInlineGzip, err)
	}
	zr, err := gzip.NewReader(bytes.NewReader(compressed))
	if err != nil {
		return nil, fmt.Errorf("%w: gzip: %w", ErrInlineGzip, err)
	}
	// ReadAll to EOF also checks each member's CRC and length trailer, so a
	// truncated or corrupted stream is refused here, not decoded partially.
	doc, err := io.ReadAll(io.LimitReader(zr, MaxInflatedInlineBytes+1))
	if err != nil {
		return nil, fmt.Errorf("%w: gzip: %w", ErrInlineGzip, err)
	}
	if len(doc) > MaxInflatedInlineBytes {
		return nil, fmt.Errorf("%w: document exceeds %d bytes", ErrInlineGzip, MaxInflatedInlineBytes)
	}
	trimmed := bytes.TrimSpace(doc)
	if len(trimmed) == 0 || trimmed[0] != '{' || !json.Valid(trimmed) {
		return nil, fmt.Errorf("%w: document is not a JSON object", ErrInlineGzip)
	}
	return trimmed, nil
}
