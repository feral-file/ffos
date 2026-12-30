package offlinecache

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"time"

	"github.com/feral-file/ffos-user/components/feral-controld/contentpath"
	"github.com/feral-file/ffos-user/components/feral-controld/tezosstorage"
)

// The tezos-storage half of the device-local materializer (feral-file#3599).
// See devicelocal.go for the machinery; this file is only how one big-map
// value becomes the resources replay serves.
//
// A work is one value, so there is one blob and one resource: the source URL
// itself. Unlike web3 no spelling needs respelling for the kiosk. The path is
// the canonical escape of the key (contentpath.TezosStorage.EscapedKey: only
// RFC 3986 unreserved bytes literal, every other %XX upper-case) and that is a
// spelling Chromium requests unchanged; the parser refuses the keys "." and
// ".." that it would collapse. The origin root is not stored: one origin holds
// many keys of one contract, so a root alias would be claimed by a sibling
// (the collision web3Resources documents).
//
// The content type is the key's extension's (tezosstorage.Work.ContentType,
// web3's table, default text/html); the bytes are served as delivered, never
// sniffed (design D1, D4); a gzip value was gunzipped by the reader
// (tezosstorage.Work.Encoding, design amendment 9).
func tezosStorageResources(t contentpath.TezosStorage, source string, work *tezosstorage.Work, freshUntil time.Time) ([]Resource, map[string]blobBody, error) {
	if work == nil || len(work.Body) == 0 {
		return nil, nil, fmt.Errorf("%w: the value is empty", tezosstorage.ErrNotFound)
	}
	sum := sha256.Sum256(work.Body)
	sha := hex.EncodeToString(sum[:])
	contentType := work.ContentType
	if contentType == "" {
		contentType = "text/html"
	}
	return []Resource{{
			URL:                  t.SourceURL(),
			Status:               200,
			SHA256:               sha,
			ContentType:          contentType,
			Headers:              map[string]string{"Access-Control-Allow-Origin": "*"},
			BrowserPolicyVersion: deviceLocalBrowserPolicyVersion,
			HeaderFields: []HeaderField{
				{Name: "Access-Control-Allow-Origin", Value: "*"},
				{Name: "Content-Type", Value: contentType},
			},
			FreshUntil: freshUntil,
		}},
		map[string]blobBody{sha: {bytes: work.Body}}, nil
}
