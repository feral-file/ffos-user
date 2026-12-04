// Package playerlink implements the versioned native-player Unix socket protocol.
// It carries typed operations and observations, never JavaScript or CDP methods.
package playerlink

import (
	"bytes"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strconv"
	"unicode/utf8"
)

// Version is the envelope version (`v`) of every request, reply and event.
const Version = 1

// ReferenceVersion is the protocol version in which a snapshot names its
// playlists by digest instead of carrying them, and `playlist.get` returns a
// document (feral-display protocol/README.md, feral-file/feral-file#3597).
// It is negotiated per connection by hello; the envelope stays at Version.
const ReferenceVersion = 2

// offeredVersions is what hello sends, newest first. A player that knows
// only version 1 selects it, and this client then reads documents from the
// snapshot exactly as before.
var offeredVersions = []int{ReferenceVersion, Version}

func negotiable(version int) bool { return version == Version || version == ReferenceVersion }

// MaxFrameBytes is the largest frame this build reads or writes: a 16 MiB
// playlist plus the request or reply around it (feral-display json.hpp
// max_frame, feral-file/feral-file#3597 step 3). What one connection may send
// is the smaller of this and the maxFrameBytes its player reported in hello;
// a released player reports ReleasedFrameBytes and closes on anything larger.
const MaxFrameBytes = 24 * 1024 * 1024

// ReleasedFrameBytes is the frame limit of a player that predates step 3,
// and the limit assumed for one that reports none.
const ReleasedFrameBytes = 4 * 1024 * 1024

// PlayerLimits are the playlist caps a player reports in hello (`limits`).
type PlayerLimits struct {
	PlaylistItems int `json:"playlistItems"`
	PlaylistBytes int `json:"playlistBytes"`
}

// ReleasedLimits are the caps of a player that predates step 3, which
// reports none: 4,096 items and 1 MiB.
var ReleasedLimits = PlayerLimits{PlaylistItems: 4096, PlaylistBytes: 1 << 20}

// ErrRequestTooLarge refuses a request the player's frame limit cannot carry,
// before anything is written, so the connection stays usable. Only a playlist
// makes a request that large, hence the code a sender already understands.
var ErrRequestTooLarge = &RemoteError{Code: "playlist_invalid", Message: "Playlist exceeds what this player's connection carries"}

// RemoteError distinguishes a known refusal from an uncertain transport outcome.
type RemoteError struct {
	Code    string `json:"code"`
	Message string `json:"message"`
}

func (e *RemoteError) Error() string { return e.Code + ": " + e.Message }

type Request struct {
	Version    int     `json:"v"`
	ID         string  `json:"id"`
	Method     string  `json:"method"`
	Params     any     `json:"params"`
	Instance   string  `json:"instance,omitempty"`
	Generation *uint64 `json:"generation,omitempty"`
	Revision   *uint64 `json:"ifRevision,omitempty"`
	DeadlineMS int64   `json:"deadlineMs,omitempty"`
	Key        string  `json:"key,omitempty"`
}

type Response struct {
	Version int             `json:"v"`
	ID      string          `json:"id"`
	Result  json.RawMessage `json:"result"`
	Error   *RemoteError    `json:"error"`
}

// ValidateJSON shares the C++ parser's duplicate-member and depth policy. The
// standard Go decoder otherwise accepts the last duplicate value silently.
func ValidateJSON(body []byte) error {
	if len(body) == 0 || len(body) > MaxFrameBytes {
		return errors.New("frame_size")
	}
	if !utf8.Valid(body) {
		return errors.New("invalid_json: invalid UTF-8")
	}
	if err := validateSurrogates(body); err != nil {
		return err
	}
	decoder := json.NewDecoder(bytes.NewReader(body))
	decoder.UseNumber()
	if err := validateValue(decoder, 0); err != nil {
		return err
	}
	if _, err := decoder.Token(); err != io.EOF {
		return errors.New("invalid_json: trailing data")
	}
	return nil
}

func validateValue(decoder *json.Decoder, depth int) error {
	if depth > 64 {
		return errors.New("invalid_json: excessive nesting")
	}
	token, err := decoder.Token()
	if err != nil {
		return err
	}
	delimiter, compound := token.(json.Delim)
	if !compound {
		if number, ok := token.(json.Number); ok {
			if _, err := strconv.ParseFloat(number.String(), 64); err != nil {
				return errors.New("invalid_json: number exceeds finite double range")
			}
		}
		return nil
	}
	keys := make(map[string]bool)
	for decoder.More() {
		if delimiter == '{' {
			key, err := decoder.Token()
			if err != nil {
				return err
			}
			name, ok := key.(string)
			if !ok || keys[name] {
				return errors.New("invalid_json: duplicate member")
			}
			keys[name] = true
		}
		if err := validateValue(decoder, depth+1); err != nil {
			return err
		}
	}
	_, err = decoder.Token()
	return err
}

// encoding/json silently replaces lone UTF-16 surrogates. C++ rejects them;
// inspect escapes before decoding so the two implementations accept the same
// scalar-value strings, without mistaking an escaped backslash for a surrogate.
func validateSurrogates(body []byte) error {
	inString := false
	for i := 0; i < len(body); i++ {
		if body[i] == '"' {
			inString = !inString
			continue
		}
		if !inString || body[i] != '\\' {
			continue
		}
		if i+1 >= len(body) {
			return errors.New("invalid_json: truncated escape")
		}
		if body[i+1] != 'u' {
			i++
			continue
		}
		if i+6 > len(body) {
			return errors.New("invalid_json: truncated Unicode escape")
		}
		value, err := strconv.ParseUint(string(body[i+2:i+6]), 16, 16)
		if err != nil {
			return errors.New("invalid_json: invalid Unicode escape")
		}
		if value >= 0xd800 && value <= 0xdbff {
			if i+12 > len(body) || body[i+6] != '\\' || body[i+7] != 'u' {
				return errors.New("invalid_json: unpaired high surrogate")
			}
			low, err := strconv.ParseUint(string(body[i+8:i+12]), 16, 16)
			if err != nil || low < 0xdc00 || low > 0xdfff {
				return errors.New("invalid_json: invalid surrogate pair")
			}
			i += 11
		} else {
			if value >= 0xdc00 && value <= 0xdfff {
				return errors.New("invalid_json: unpaired low surrogate")
			}
			i += 5
		}
	}
	return nil
}

func WriteFrame(writer io.Writer, value any) error {
	body, err := encodeFrame(value)
	if err != nil {
		return err
	}
	return writeFrame(writer, body)
}

// encodeFrame serializes a frame body within MaxFrameBytes. Call splits
// encoding from writing so it can refuse an oversize request before any byte
// of a batch is on the wire.
func encodeFrame(value any) ([]byte, error) {
	body, err := marshalFrame(value)
	if err != nil {
		return nil, err
	}
	if len(body) == 0 || len(body) > MaxFrameBytes {
		return nil, errors.New("frame_size")
	}
	return body, nil
}

// marshalFrame is json.Marshal without HTML escaping. json.Marshal writes
// each &, < and > as a six-byte \u escape, so a playlist within the
// player's 16 MiB cap (as the player measures it) could encode to more than
// the frame carries: 1,000 sources of 5,000 ampersands took 5 MB as the
// player counts it and 30 MB escaped (PR #546 review). The socket is not
// HTML; the player reads either form the same.
func marshalFrame(value any) ([]byte, error) {
	var buffer bytes.Buffer
	encoder := json.NewEncoder(&buffer)
	encoder.SetEscapeHTML(false)
	if err := encoder.Encode(value); err != nil {
		return nil, err
	}
	return unescapeLineSeparators(bytes.TrimSuffix(buffer.Bytes(), []byte("\n"))), nil
}

// unescapeLineSeparators writes U+2028 and U+2029 as their UTF-8 bytes.
// encoding/json escapes both as six bytes whatever SetEscapeHTML says, for
// JavaScript embedding; three bytes become six, so a title of separators could
// push a playlist within the player's cap past the frame (PR #546 review). JSON
// allows both raw in a string, and the player reads either form the same.
//
// Only an escape the encoder wrote is replaced: the scan steps over every
// escape pair, so `\\u2028` (a literal backslash, then "u2028") is left as it
// was. Outside strings the encoder writes no backslash at all.
func unescapeLineSeparators(body []byte) []byte {
	if !bytes.Contains(body, []byte(`\u202`)) {
		return body
	}
	out := make([]byte, 0, len(body))
	for i := 0; i < len(body); i++ {
		if body[i] != '\\' || i+1 >= len(body) {
			out = append(out, body[i])
			continue
		}
		if body[i+1] == 'u' && i+5 < len(body) && string(body[i+2:i+5]) == "202" && (body[i+5] == '8' || body[i+5] == '9') {
			if body[i+5] == '8' {
				out = append(out, "\u2028"...)
			} else {
				out = append(out, "\u2029"...)
			}
			i += 5
			continue
		}
		// Any other escape: copy both bytes, so the second is never read as
		// the start of a new escape.
		out = append(out, body[i], body[i+1])
		i++
	}
	return out
}

func writeFrame(writer io.Writer, body []byte) error {
	var prefix [4]byte
	binary.BigEndian.PutUint32(prefix[:], uint32(len(body))) //nolint:gosec // G115: length is bounded to MaxFrameBytes by encodeFrame.
	for _, part := range [][]byte{prefix[:], body} {
		for len(part) > 0 {
			n, err := writer.Write(part)
			if err != nil {
				return err
			}
			if n == 0 {
				return io.ErrShortWrite
			}
			part = part[n:]
		}
	}
	return nil
}

func ReadFrame(reader io.Reader, target any) error {
	var prefix [4]byte
	if _, err := io.ReadFull(reader, prefix[:]); err != nil {
		return err
	}
	size := binary.BigEndian.Uint32(prefix[:])
	if size == 0 || size > MaxFrameBytes {
		return errors.New("frame_size")
	}
	body := make([]byte, size)
	if _, err := io.ReadFull(reader, body); err != nil {
		return err
	}
	if err := ValidateJSON(body); err != nil {
		return fmt.Errorf("player response: %w", err)
	}
	return json.Unmarshal(body, target)
}
