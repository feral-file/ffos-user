package status

import (
	"context"
	"testing"
)

func TestPollPlayerStatus_AttachesAutoUpdate(t *testing.T) {
	ws := &fakeWS{}
	p := signatureTestPoller(map[string]any{
		"ok":          true,
		"castCommand": "displayPlaylist",
		"index":       0,
	}, ws)
	SetAutoUpdateSource(p, func() *bool {
		v := false
		return &v
	})

	p.pollPlayerStatus(context.Background())

	got := sentPlayerStatus(t, ws)
	if got.DeviceSettings == nil || got.DeviceSettings.AutoUpdate == nil {
		t.Fatal("expected autoUpdate to be attached")
	}
	if *got.DeviceSettings.AutoUpdate {
		t.Fatalf("expected autoUpdate=false, got true")
	}
}

func TestPollPlayerStatus_DropsSpoofedAutoUpdateWhenUnwired(t *testing.T) {
	ws := &fakeWS{}
	p := signatureTestPoller(map[string]any{
		"ok":          true,
		"castCommand": "displayPlaylist",
		"index":       0,
		"deviceSettings": map[string]any{
			"autoUpdate": false,
		},
	}, ws)

	p.pollPlayerStatus(context.Background())

	got := sentPlayerStatus(t, ws)
	if got.DeviceSettings != nil && got.DeviceSettings.AutoUpdate != nil {
		t.Fatalf("expected spoofed autoUpdate to be dropped when unwired, got %v", *got.DeviceSettings.AutoUpdate)
	}
}
