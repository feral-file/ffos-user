package contentpath_test

import (
	"strings"
	"testing"

	"github.com/feral-file/ffos-user/components/feral-controld/contentpath"
)

const (
	tramaV0 = "QmW4RJZRe81bNqPc24Pd4uuDG86PoiBiVkfZV5AwdfqNBi"
	tramaV1 = "bafybeidswufvlpcqy4yzsr5wbbvbippr4afxc2dyoo6th2istbmuuqyeye"
)

// Every spelling of one address is one work: one source, one stored copy.
func TestIPFSSpellingsGiveOneSource(t *testing.T) {
	const tail = "/?fxhash=opCJ&fxiteration=41"
	want := "https://" + tramaV1 + ".ipfs.invalid" + tail
	for _, raw := range []string{
		"ipfs://" + tramaV0 + tail,
		"ipfs://" + tramaV0 + "?fxhash=opCJ&fxiteration=41",
		"ipfs://ipfs/" + tramaV0 + tail,
		"IPFS://" + tramaV1 + tail,
		"https://ipfs.io/ipfs/" + tramaV0 + tail,
		"http://ipfs.raribleuserdata.com/ipfs/" + tramaV0 + tail,
		"https://gateway.example:8443/ipfs//" + tramaV1 + tail,
		"https://dweb.link/ipfs/ipfs/" + tramaV0 + tail,
		"https://" + tramaV1 + ".ipfs.dweb.link" + tail,
		want,
	} {
		got, ok := contentpath.IPFSLocalSource(raw)
		if !ok || got != want {
			t.Errorf("IPFSLocalSource(%q) = %q, %v; want %q", raw, got, ok, want)
		}
	}
}

func TestIPFSSourceRoundTrips(t *testing.T) {
	for _, tail := range []string{
		"", "/", "/nft.mp4", "/dir/", "/dir/a%20b.png", "/a b/\u00e9.png", "/x?", "/x?a=it's", "/x#frag", "/x?q=1#f?g", "/A Time (1).mov",
	} {
		ref, ok := contentpath.ParseIPFS("ipfs://" + tramaV0 + tail)
		if !ok {
			t.Errorf("ParseIPFS refused %q", tail)
			continue
		}
		back, ok := contentpath.ParseIPFSSourceURL(ref.SourceURL())
		if !ok || back != ref {
			t.Errorf("%q: %+v came back as %+v (%v)", tail, ref, back, ok)
		}
		if contentpath.DeviceLocalSourceScheme(ref.SourceURL()) != contentpath.SchemeIPFS {
			t.Errorf("%q is not recognized as device-local", ref.SourceURL())
		}
	}
}

// The CID in the host names the work; the path stays inside it (PR #606 F6).
func TestIPFSHostCIDKeepsItsWholePath(t *testing.T) {
	const other = "bafybeicv3y2hxzao6arvz64vkrviw4ghzrzowsx2kgyfzdqpjajjfuoptm"
	want := "https://" + tramaV1 + ".ipfs.invalid/ipfs/" + other + "/art.png"
	for _, raw := range []string{"https://" + tramaV1 + ".ipfs.dweb.link/ipfs/" + other + "/art.png", want} {
		if got, ok := contentpath.IPFSLocalSource(raw); !ok || got != want {
			t.Errorf("IPFSLocalSource(%q) = %q, %v; want %q", raw, got, ok, want)
		}
	}
	if got, _ := contentpath.IPFSLocalSource("https://cdn.ipfs.example/ipfs/" + other + "/art.png"); got != "https://"+other+".ipfs.invalid/art.png" {
		t.Errorf("a host that names no CID is a path gateway: %q", got)
	}
}

func TestIPFSRefusesWhatItCannotName(t *testing.T) {
	sha512 := "f0170134" + "0" + strings.Repeat("ab", 64) // too long for a host label, and malformed besides
	for _, raw := range []string{
		"", "ipfs://", "ipfs://notacid/x", "https://ipfs.io/", "https://ipfs.io/ipns/" + tramaV0,
		"https://example.org/files/ipfs/" + tramaV0, "https://user@ipfs.io/ipfs/" + tramaV0,
		"ipfs://" + tramaV0 + "/../x", "ipfs://" + tramaV0 + "/a/%2e%2e/b", "ipfs://" + tramaV0 + "/a//b",
		"https://" + tramaV1 + ".ipfs.invalid.evil.org@x/", "https://" + tramaV1 + ".ipfs", "data:image/png;base64,AA", "ipfs://" + sha512,
		"https://ipfs.io/ipfs/" + tramaV0 + "/live.m3u8", "ipfs://" + tramaV0 + "/Manifest.MPD",
	} {
		if got, ok := contentpath.IPFSLocalSource(raw); ok {
			t.Errorf("IPFSLocalSource(%q) = %q, want refused", raw, got)
		}
	}
	for _, raw := range []string{
		"https://" + tramaV0 + ".ipfs.invalid/", "http://" + tramaV1 + ".ipfs.invalid/",
		"https://" + tramaV1 + ".ipfs.invalid:443/", "https://x." + tramaV1 + ".ipfs.invalid/",
		"https://" + tramaV1 + ".ipfs.invalid.example/",
	} {
		if contentpath.IsIPFSSourceURL(raw) {
			t.Errorf("IsIPFSSourceURL(%q) = true", raw)
		}
	}
}
