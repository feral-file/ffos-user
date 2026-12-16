package dp1

import (
	"github.com/feral-file/ffos-user/components/feral-controld/contentpath"
)

// ar:// works leave this package with a device-local source for the same
// reason onchfs and web3 works do: the kiosk loads http(s) only, and the
// device verifies the transaction itself (arweave package). The mapping needs
// nothing from the item's provenance (the id is the whole identity), is pure
// and idempotent, and has no variant set.

// ArweaveSource returns the device-local source for an ar:// source, or
// source unchanged when it is not one (including ar://<id>/<path>, which is
// refused and so stays unmapped).
func ArweaveSource(source string) string {
	if a, ok := contentpath.ParseArweave(source); ok {
		return a.SourceURL()
	}
	return source
}

// SameArweaveWork reports whether a and b name the same transaction, raw or
// device-local.
func SameArweaveWork(a, b string) bool {
	ta, okA := parseArweaveOrDeviceSource(a)
	tb, okB := parseArweaveOrDeviceSource(b)
	return okA && okB && ta == tb
}

func parseArweaveOrDeviceSource(s string) (contentpath.ArweaveTx, bool) {
	if a, ok := contentpath.ParseArweaveSourceURL(s); ok {
		return a, true
	}
	return contentpath.ParseArweave(s)
}
