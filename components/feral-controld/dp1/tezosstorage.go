package dp1

import (
	"github.com/feral-file/ffos-user/components/feral-controld/contentpath"
)

// tezos-storage works (feral-file#3599) leave this package with a device-local
// source for the reason web3 works do (web3.go): the kiosk loads http(s) only
// and no host serves a big-map value. The URI carries contract, network and
// key, so the mapping needs nothing from the item, there is no variant set,
// and the mapping is pure and idempotent.

// TezosStorageSource returns the device-local source for a tezos-storage://
// source, or source unchanged when it is not one.
func TezosStorageSource(source string) string {
	if t, ok := contentpath.ParseTezosStorage(source); ok {
		return t.SourceURL()
	}
	return source
}

// SameTezosStorageWork reports whether a and b name the same big-map entry,
// whether either is raw or device-local.
func SameTezosStorageWork(a, b string) bool {
	ta, okA := parseTezosStorageOrDeviceSource(a)
	tb, okB := parseTezosStorageOrDeviceSource(b)
	return okA && okB && ta == tb
}

func parseTezosStorageOrDeviceSource(s string) (contentpath.TezosStorage, bool) {
	if t, ok := contentpath.ParseTezosStorageSourceURL(s); ok {
		return t, true
	}
	return contentpath.ParseTezosStorage(s)
}
