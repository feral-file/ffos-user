package offlinecache

import (
	"net/url"
	"strings"

	"github.com/feral-file/ffos-user/components/feral-controld/contentpath"
)

// replayPlan is the instruction for the next presentation. Persist an absolute
// deadline so a saved plan still expires while controld is stopped.
type replayPlan struct {
	Online      string `json:"online"`
	Offline     string `json:"offline"`
	OnlineUntil int64  `json:"onlineUntil"`
	Web         string `json:"web"`
}

// Keep the old layouts readable by previous binaries. Publish the decision in
// the same rename as the resource table so clear and Keep cannot race a sidecar.
func itemManifest(rec *ItemRecord) any {
	plan := resolveReplay(rec)
	if rec.Automatic {
		return struct {
			automaticItemEnvelope
			Replay replayPlan `json:"replayV1"`
		}{automaticItemEnvelope{Version: 1, Record: rec}, plan}
	}
	return struct {
		*ItemRecord
		Replay replayPlan `json:"replayV1"`
	}{rec, plan}
}

func resolveReplay(rec *ItemRecord) replayPlan {
	plan := replayPlan{Online: "isolated", Offline: "isolated", Web: browserReplay(rec)}
	if !rec.Automatic {
		return plan
	}
	plan.Offline = "mixed"
	if rec.OfflineFallback {
		plan.Online = "live"
		return plan
	}
	plan.Online = "mixed"
	for i, resource := range rec.Resources {
		if resource.FreshUntil.IsZero() {
			plan.OnlineUntil = 0
			break
		}
		expiry := resource.FreshUntil.Unix()
		if i == 0 || expiry < plan.OnlineUntil {
			plan.OnlineUntil = expiry
		}
	}
	return plan
}

func browserReplay(rec *ItemRecord) string {
	legacy := false
	for _, resource := range rec.Resources {
		switch resource.EffectiveMethod() {
		case "GET", "HEAD", "OPTIONS":
		default:
			continue // Coverage misses without a response do not need replay headers.
		}
		if resource.BrowserPolicyVersion == deviceLocalBrowserPolicyVersion {
			continue
		}
		if rec.Automatic {
			return "live"
		}
		if resource.BrowserPolicyVersion < 0 || resource.BrowserPolicyVersion > deviceLocalBrowserPolicyVersion {
			return "reject"
		}
		legacy = true
	}
	if !legacy {
		return "allow"
	}
	u, err := url.Parse(rec.Item.Source)
	if rec.Capsule != nil || err != nil || (u.Scheme != "https" && u.Scheme != "http") {
		return "reject"
	}
	host := strings.TrimSuffix(strings.ToLower(u.Hostname()), ".")
	if host == "" || strings.HasSuffix(host, ".onchfs.invalid") ||
		strings.HasSuffix(host, ".web3.invalid") || strings.HasSuffix(host, contentpath.IPFSHostSuffix) || strings.HasSuffix(host, ".capsule.invalid") {
		return "reject"
	}
	return "needsRecapture"
}
