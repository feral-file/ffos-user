package commandrouter

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"

	"github.com/feral-file/ffos-user/components/feral-controld/commands"
	"github.com/feral-file/ffos-user/components/feral-controld/control"
	"github.com/feral-file/ffos-user/components/feral-controld/dp1"
)

// dp1CallGzArg is the compressed alternative to an inline `dp1_call`
// (feral-file/feral-file#3597): base64 of the gzip of the exact document
// JSON. Senders use it only after reading control.FeatureDP1CallGz in the
// device's status.
const dp1CallGzArg = "dp1_call_gz"

// inlineGzCommands are the commands whose inline document may arrive
// compressed: every command that reads `dp1_call` from a sender. Internal
// callers (recast, replay, the refresher, the scheduler) build `dp1_call`
// themselves and never see the compressed form.
var inlineGzCommands = map[commands.Type]bool{
	commands.CMD_DISPLAY_PLAYLIST:       true,
	commands.CMD_DOWNLOAD_PLAYLIST:      true,
	commands.CMD_DOWNLOAD_PLAYLIST_ITEM: true,
}

// errInlineGzPlaintext refuses `dp1_call_gz` on a plaintext request. The
// compressed form is defined for sealed requests only: released firmware
// answers an unknown plaintext member with a generic failure a sender cannot
// tell apart from any other, so no sender relies on it there, and keeping the
// inflater off the unauthenticated LAN surface costs nothing.
var errInlineGzPlaintext = fmt.Errorf("%w: requires a sealed request", dp1.ErrInlineGzip)

// resolveInlineGz replaces a request's `dp1_call_gz` with the inflated
// `dp1_call`, in both the decoded Arguments and the wire RawArguments, so that
// every reader downstream (the display branch, the offline-cache handlers,
// the arguments forwarded to the player and kept for recast) sees exactly the
// request a plain `dp1_call` sender would have sent. Resolving once here,
// rather than at each reader, is what keeps those readers from drifting.
//
// Ordering invariant (#3597 constraint 3): this runs AFTER authentication and
// control.Permits, which decide on the request as sent (a display grant's
// shape check accepts the compressed form), and BEFORE
// contentrating.ValidatePlaylistFragment, dp1.CheckInlineCast and
// sigverify.Verify, which must see the document bytes the signer covered.
//
// A command without `dp1_call_gz` is returned unchanged. The command's own
// Arguments map is never mutated: the storm gate has already keyed its
// dedupe on it.
func resolveInlineGz(ctx context.Context, command commands.Command) (commands.Command, error) {
	if !inlineGzCommands[command.Type] {
		return command, nil
	}
	gz, present := command.Arguments[dp1CallGzArg]
	if !present {
		return command, nil
	}
	if _, sealed := control.PrincipalFrom(ctx); !sealed {
		return command, errInlineGzPlaintext
	}
	if _, both := command.Arguments["dp1_call"]; both {
		return command, fmt.Errorf("%w: dp1_call and dp1_call_gz are mutually exclusive", dp1.ErrInlineGzip)
	}
	encoded, ok := gz.(string)
	if !ok {
		return command, fmt.Errorf("%w: must be a string", dp1.ErrInlineGzip)
	}
	// Up to what the connected player takes, as advertised to senders.
	doc, err := dp1.InflateInline(encoded, control.CurrentLimits().InlineBytes)
	if err != nil {
		return command, err
	}
	var decoded map[string]any
	if err := json.Unmarshal(doc, &decoded); err != nil {
		return command, fmt.Errorf("%w: %w", dp1.ErrInlineGzip, err)
	}

	args := maps.Clone(command.Arguments)
	delete(args, dp1CallGzArg)
	args["dp1_call"] = decoded
	command.Arguments = args

	// A command decoded from the wire always has RawArguments; one built
	// in-process never carries dp1_call_gz. Without it the display branch
	// falls back to re-marshaling Arguments (inlinePlaylistBytes), which is
	// lossy for signatures, so a wire command must take the raw path.
	if len(command.RawArguments) > 0 {
		raw, err := spliceRawDocument(command.RawArguments, doc)
		if err != nil {
			return command, err
		}
		command.RawArguments = raw
	}
	return command, nil
}

// spliceRawDocument rewrites a `request` object: drops dp1_call_gz and sets
// dp1_call to doc, keeping every other member's token byte for byte.
//
// Hand-built on purpose. json.Marshal of a json.RawMessage compacts it and
// HTML-escapes `&`, `<` and `>` inside strings, which changes the document
// bytes a signer covered (see commands.Command.RawArguments).
func spliceRawDocument(rawArgs json.RawMessage, doc []byte) (json.RawMessage, error) {
	var tokens map[string]json.RawMessage
	if err := json.Unmarshal(rawArgs, &tokens); err != nil {
		return nil, fmt.Errorf("%w: request: %w", dp1.ErrInlineGzip, err)
	}
	delete(tokens, dp1CallGzArg)
	tokens["dp1_call"] = doc

	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	b.WriteByte('{')
	for i, key := range slices.Sorted(maps.Keys(tokens)) {
		if i > 0 {
			b.WriteByte(',')
		}
		if err := enc.Encode(key); err != nil {
			return nil, err
		}
		b.Truncate(b.Len() - 1) // Encode appends a newline.
		b.WriteByte(':')
		b.Write(tokens[key])
	}
	b.WriteByte('}')
	return b.Bytes(), nil
}

// inlineGzFailure is the reply to a refused `dp1_call_gz`, in the reply shape
// of the command that carried it. The offline-cache commands answer with an
// explicit ok/error body (offlinecache.go); displayPlaylist reports a Go error
// like its other malformed-request refusals.
func inlineGzFailure(commandType commands.Type, err error) (interface{}, error) {
	if !errors.Is(err, dp1.ErrInlineGzip) {
		return nil, err
	}
	if isOfflineCacheCommand(commandType) {
		return errorResponse("invalid_request", err.Error(), false), nil
	}
	return nil, err
}
