package contentpath_test

import (
	"os"
	"strings"
	"testing"

	"github.com/feral-file/ffos-user/components/feral-controld/contentpath"
)

func deviceLocalSourceFixtures(t *testing.T) map[contentpath.DeviceLocalScheme]string {
	t.Helper()
	web3, ok := contentpath.ParseWeb3("web3://" + digitalSoulContract + ":1/artpiece")
	if !ok {
		t.Fatal("ParseWeb3 refused the fixture")
	}
	onchfs, ok := contentpath.ParseOnchfs("onchfs://1639e8c989cddd2c0f9e951b126a21b1964309854c0a8e0a9b1193a655c6712a")
	if !ok {
		t.Fatal("ParseOnchfs refused the fixture")
	}
	ipfs, ok := contentpath.ParseIPFS("ipfs://QmW4RJZRe81bNqPc24Pd4uuDG86PoiBiVkfZV5AwdfqNBi")
	if !ok {
		t.Fatal("ParseIPFS refused the fixture")
	}
	ar, ok := contentpath.ParseArweave("ar://wbxjJ0Efy1maLoecZbJrZ20cGcunBHsZcBUXDDtIL0Y")
	if !ok {
		t.Fatal("ParseArweave refused the fixture")
	}
	sources := map[contentpath.DeviceLocalScheme]string{
		contentpath.SchemeArweave: ar.SourceURL(),
		contentpath.SchemeWeb3:    web3.SourceURL(),
		contentpath.SchemeOnchfs:  onchfs.SourceURL(),
		contentpath.SchemeIPFS:    ipfs.SourceURL(),
		contentpath.SchemeTezosStorage: contentpath.TezosStorage{
			Contract: mandala, Network: "mainnet", Key: "001",
		}.SourceURL(),
	}
	return sources
}

// Every scheme DeviceLocalSourceScheme answers is one IsDeviceLocalScheme
// knows, and nothing else is. offlinecache derives its device-local media
// classes from IsDeviceLocalScheme, so a scheme added to the switch and not
// to the list would classify as device-local and yet be queued for capture
// (round 6 review, D4). One source per scheme keeps the two in step.
func TestDeviceLocalSchemesMatchTheSourceSwitch(t *testing.T) {
	sources := deviceLocalSourceFixtures(t)
	for want, src := range sources {
		got := contentpath.DeviceLocalSourceScheme(src)
		if got != want {
			t.Fatalf("DeviceLocalSourceScheme(%q) = %q, want %q", src, got, want)
		}
		if !contentpath.IsDeviceLocalScheme(got) {
			t.Fatalf("IsDeviceLocalScheme(%q) = false for a scheme the switch returns", got)
		}
	}
	for _, s := range []contentpath.DeviceLocalScheme{contentpath.SchemeNone, "https", "inline", "ipns"} {
		if contentpath.IsDeviceLocalScheme(s) {
			t.Fatalf("IsDeviceLocalScheme(%q) = true", s)
		}
	}
}

// feral-display decides on its own whether a source is a device-local one
// (virtual_cache_source in components/feral-display/src/media_kind.cpp) and
// lists the host suffixes itself, in the same image. A scheme added here and
// not there plays, but the player treats its works as ordinary network
// sources: a live fallback may dial the never-resolving host, and autoplay
// does not wait for the materializer. Every device-local source's host must
// therefore appear in that list.
func TestDeviceLocalHostSuffixesAreKnownToTheDisplay(t *testing.T) {
	b, err := os.ReadFile("../../feral-display/src/media_kind.cpp")
	if err != nil {
		t.Fatalf("reading the display's source list: %v", err)
	}
	cpp := string(b)
	for scheme := range deviceLocalSourceFixtures(t) {
		if suffix := "." + string(scheme) + ".invalid"; !strings.Contains(cpp, `"`+suffix+`"`) {
			t.Errorf("feral-display's virtual_cache_source does not list %q", suffix)
		}
	}
}
