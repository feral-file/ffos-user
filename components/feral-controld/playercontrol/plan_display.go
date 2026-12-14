package playercontrol

import "maps"

// authoredDisplay resolves publisher precedence before the display applies
// local settings, temporary adjustments and framing. Leave unset fields absent
// so a later device setting still takes effect without recasting.
func authoredDisplay(defaults, item map[string]any) map[string]any {
	display := map[string]any{"userOverrides": true}
	applyDisplayLayer(display, defaults["display"])
	for _, key := range []string{"inlineManifest", "resolvedManifest"} {
		manifest, _ := item[key].(map[string]any)
		controls, _ := manifest["controls"].(map[string]any)
		applyDisplayLayer(display, controls["display"])
	}
	override, _ := item["override"].(map[string]any)
	applyDisplayLayer(display, override["display"])
	applyDisplayLayer(display, item["display"])
	return display
}

func applyDisplayLayer(display map[string]any, raw any) {
	layer, _ := raw.(map[string]any)
	for field, value := range layer {
		switch field {
		case "overridePermissions":
			// Derived from userOverrides. Never trust a publisher-supplied copy.
			continue
		case "autoPlay", "autoplay":
			// Normalize legacy saved documents independently of map iteration order.
			continue
		case "userOverrides":
			if exceptions, ok := value.(map[string]any); ok {
				permissions, _ := display["overridePermissions"].(map[string]any)
				if permissions == nil {
					permissions = make(map[string]any, len(exceptions))
					display["overridePermissions"] = permissions
				}
				maps.Copy(permissions, exceptions)
				continue
			}
			// A new blanket rule supersedes all earlier exceptions.
			delete(display, "overridePermissions")
		}
		display[field] = value
	}
	if autoplay, ok := layer["autoplay"].(bool); ok {
		display["autoplay"] = autoplay
	} else if legacy, ok := layer["autoPlay"].(bool); ok {
		display["autoplay"] = legacy
	}
}
