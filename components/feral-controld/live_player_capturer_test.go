package main

import (
	"context"
	"encoding/json"
	"net"
	"os"
	"sync"
	"testing"
	"time"

	dp1playlist "github.com/display-protocol/dp1-go/playlist"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap"

	"github.com/feral-file/ffos-user/components/feral-controld/offlinecache"
	"github.com/feral-file/ffos-user/components/feral-controld/playerlink"
)

func TestLivePlayerCapturer_ForwardsFullItemAndFencesPreemption(t *testing.T) {
	dir, err := os.MkdirTemp("", "ffcap")
	require.NoError(t, err)
	defer func() { _ = os.RemoveAll(dir) }()
	sockPath := dir + "/p.sock"

	listener, err := net.Listen("unix", sockPath)
	require.NoError(t, err)
	defer func() { _ = listener.Close() }()

	var (
		mu       sync.Mutex
		captureP []map[string]any
		callNum  int
	)

	go func() {
		for {
			conn, acceptErr := listener.Accept()
			if acceptErr != nil {
				return
			}
			go func(c net.Conn) {
				defer func() { _ = c.Close() }()
				for {
					var req struct {
						ID     string         `json:"id"`
						Method string         `json:"method"`
						Params map[string]any `json:"params"`
					}
					if readErr := playerlink.ReadFrame(c, &req); readErr != nil {
						return
					}
					reply := map[string]any{"v": playerlink.Version, "id": req.ID}
					switch req.Method {
					case "hello":
						reply["result"] = map[string]any{
							"version":  playerlink.Version,
							"instance": "host",
							"snapshot": map[string]any{
								"instance":   "host",
								"generation": 1,
								"revision":   1,
								"host":       "responsive",
							},
						}
					case "offlineCapture.set":
						mu.Lock()
						callNum++
						n := callNum
						captureP = append(captureP, req.Params)
						mu.Unlock()
						if n == 2 {
							reply["error"] = map[string]any{
								"code":    "capture_preempted",
								"message": "Offline capture batch was preempted",
							}
						} else {
							reply["result"] = map[string]any{
								"outcome":    "accepted",
								"occurrence": "occ-1",
								"generation": 1,
								"revision":   2,
							}
						}
					case "state.subscribe":
						reply["result"] = map[string]any{
							"cursor": 3,
							"snapshot": map[string]any{
								"instance":          "host",
								"generation":        1,
								"revision":          3,
								"host":              "responsive",
								"connectivityKnown": true,
								"online":            true,
								"selected": map[string]any{
									"id":         "occ-1",
									"generation": 1,
									"index":      0,
									"stage":      "presented",
									"item": map[string]any{
										"source": "https://example.org/work.html",
									},
								},
								"liveObserved": map[string]any{
									"occurrence": "occ-1",
									"source":     "https://example.org/work.html",
									"entry":      "https://example.org/work.html",
									"incomplete": false,
									"resources": []map[string]any{
										{
											"url":      "https://example.org/work.html",
											"method":   "GET",
											"status":   200,
											"mimeType": "text/html",
										},
									},
								},
							},
						}
					default:
						reply["error"] = map[string]any{"code": "unsupported", "message": req.Method}
					}
					if writeErr := playerlink.WriteFrame(c, reply); writeErr != nil {
						return
					}
				}
			}(conn)
		}
	}()

	client := playerlink.New(sockPath)
	defer func() { _ = client.Close() }()
	cap := newLivePlayerCapturer(client, zap.NewNop())

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	item1 := dp1playlist.PlaylistItem{
		ID:             "item-1",
		Title:          "Work 1",
		Source:         "https://example.org/work.html",
		Override:       json.RawMessage(`{"display":{"scaling":"fill"}}`),
		InlineManifest: json.RawMessage(`{"display":{"background":"#111111"}}`),
	}
	entry, resources, err := cap.ObserveSoftwareItem(ctx, item1, 1, 2)
	require.NoError(t, err)
	assert.Equal(t, "https://example.org/work.html", entry)
	require.Len(t, resources, 1)

	item2 := dp1playlist.PlaylistItem{Source: "https://example.org/work2.html"}
	_, _, err = cap.ObserveSoftwareItem(ctx, item2, 2, 2)
	require.ErrorIs(t, err, offlinecache.ErrLiveCapturePreempted)

	mu.Lock()
	defer mu.Unlock()
	require.Len(t, captureP, 2)

	sentItem, ok := captureP[0]["item"].(map[string]any)
	require.True(t, ok, "offlineCapture.set item must be an object")
	override, ok := sentItem["override"].(map[string]any)
	require.True(t, ok, "override must be forwarded verbatim in offlineCapture.set")
	display, ok := override["display"].(map[string]any)
	require.True(t, ok)
	assert.Equal(t, "fill", display["scaling"])
	inlineManifest, ok := sentItem["inlineManifest"].(map[string]any)
	require.True(t, ok, "inlineManifest must be forwarded verbatim in offlineCapture.set")
	assert.Contains(t, inlineManifest, "display")

	assert.Equal(t, "occ-1", captureP[1]["afterOccurrence"], "subsequent batch item must send afterOccurrence fence")
}
