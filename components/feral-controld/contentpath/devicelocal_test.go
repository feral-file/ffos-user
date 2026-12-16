package contentpath_test

import (
	"testing"

	"github.com/feral-file/ffos-user/components/feral-controld/contentpath"
)

// Every scheme DeviceLocalSourceScheme answers is one IsDeviceLocalScheme
// knows, and nothing else is. offlinecache derives its device-local media
// classes from IsDeviceLocalScheme, so a scheme added to the switch and not
// to the list would classify as device-local and yet be queued for capture
// (round 6 review, D4). One source per scheme keeps the two in step.
func TestDeviceLocalSchemesMatchTheSourceSwitch(t *testing.T) {
	web3, ok := contentpath.ParseWeb3("web3://" + digitalSoulContract + ":1/artpiece")
	if !ok {
		t.Fatal("ParseWeb3 refused the fixture")
	}
	onchfs, ok := contentpath.ParseOnchfs("onchfs://1639e8c989cddd2c0f9e951b126a21b1964309854c0a8e0a9b1193a655c6712a")
	if !ok {
		t.Fatal("ParseOnchfs refused the fixture")
	}
	ar, ok := contentpath.ParseArweave("ar://wbxjJ0Efy1maLoecZbJrZ20cGcunBHsZcBUXDDtIL0Y")
	if !ok {
		t.Fatal("ParseArweave refused the fixture")
	}
	sources := map[contentpath.DeviceLocalScheme]string{
		contentpath.SchemeArweave: ar.SourceURL(),
		contentpath.SchemeIPFS:    "https://bafybeicv3y2hxzao6arvz64vkrviw4ghzrzowsx2kgyfzdqpjajjfuoptm.ipfs.invalid/",
		contentpath.SchemeWeb3:    web3.SourceURL(),
		contentpath.SchemeOnchfs:  onchfs.SourceURL(),
	}
	for want, src := range sources {
		got := contentpath.DeviceLocalSourceScheme(src)
		if got != want {
			t.Fatalf("DeviceLocalSourceScheme(%q) = %q, want %q", src, got, want)
		}
		if !contentpath.IsDeviceLocalScheme(got) {
			t.Fatalf("IsDeviceLocalScheme(%q) = false for a scheme the switch returns", got)
		}
	}
	for _, s := range []contentpath.DeviceLocalScheme{contentpath.SchemeNone, "https", "inline", "ar"} {
		if contentpath.IsDeviceLocalScheme(s) {
			t.Fatalf("IsDeviceLocalScheme(%q) = true", s)
		}
	}
}
