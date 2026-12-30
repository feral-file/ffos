package contentpath_test

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/feral-file/ffos-user/components/feral-controld/contentpath"
)

// A real mainnet contract: Tezos Mandala, whose %metadata holds key "001".
const mandala = "KT1DKBvxiwDR7qazNuuxCxY2AaXnoytmDE7H"

func TestParseTezosStorage(t *testing.T) {
	tests := []struct {
		name, uri string
		want      contentpath.TezosStorage
		ok        bool
	}{
		{"plain key", "tezos-storage://" + mandala + ".mainnet/001", contentpath.TezosStorage{Contract: mandala, Network: "mainnet", Key: "001"}, true},
		{"empty key", "tezos-storage://" + mandala + ".mainnet/", contentpath.TezosStorage{Contract: mandala, Network: "mainnet"}, true},
		{"scheme case", "TEZOS-STORAGE://" + mandala + ".mainnet/content", contentpath.TezosStorage{Contract: mandala, Network: "mainnet", Key: "content"}, true},
		{"slash in key is %2F", "tezos-storage://" + mandala + ".mainnet/a%2Fb", contentpath.TezosStorage{Contract: mandala, Network: "mainnet", Key: "a/b"}, true},
		{"lower-case escape", "tezos-storage://" + mandala + ".mainnet/a%2fb", contentpath.TezosStorage{Contract: mandala, Network: "mainnet", Key: "a/b"}, true},
		{"space", "tezos-storage://" + mandala + ".mainnet/a%20b", contentpath.TezosStorage{Contract: mandala, Network: "mainnet", Key: "a b"}, true},
		{"extension", "tezos-storage://" + mandala + ".mainnet/work.svg", contentpath.TezosStorage{Contract: mandala, Network: "mainnet", Key: "work.svg"}, true},
		{"other alias parses, the reader refuses it", "tezos-storage://" + mandala + ".ghostnet/x", contentpath.TezosStorage{Contract: mandala, Network: "ghostnet", Key: "x"}, true},

		{"second slash", "tezos-storage://" + mandala + ".mainnet/a/b", contentpath.TezosStorage{}, false},
		{"host-less (D3)", "tezos-storage:hello", contentpath.TezosStorage{}, false},
		{"host-less with slashes", "tezos-storage:///hello", contentpath.TezosStorage{}, false},
		{"query (D3)", "tezos-storage://" + mandala + ".mainnet/k?x=1", contentpath.TezosStorage{}, false},
		{"fragment (D3)", "tezos-storage://" + mandala + ".mainnet/k#f", contentpath.TezosStorage{}, false},
		{"no key separator", "tezos-storage://" + mandala + ".mainnet", contentpath.TezosStorage{}, false},
		{"no network", "tezos-storage://" + mandala + "/k", contentpath.TezosStorage{}, false},
		{"chain id as network", "tezos-storage://" + mandala + ".NetXdQprcVkpaWU/k", contentpath.TezosStorage{}, false},
		{"upper-case alias", "tezos-storage://" + mandala + ".Mainnet/k", contentpath.TezosStorage{}, false},
		{"bad checksum", "tezos-storage://KT1DKBvxiwDR7qazNuuxCxY2AaXnoytmDE7A.mainnet/k", contentpath.TezosStorage{}, false},
		{"tz1 address", "tezos-storage://tz1burnburnburnburnburnburnburjAYjjX.mainnet/k", contentpath.TezosStorage{}, false},
		{"userinfo", "tezos-storage://x@" + mandala + ".mainnet/k", contentpath.TezosStorage{}, false},
		{"port", "tezos-storage://" + mandala + ".mainnet:80/k", contentpath.TezosStorage{}, false},
		{"bad escape", "tezos-storage://" + mandala + ".mainnet/%zz", contentpath.TezosStorage{}, false},
		{"non-ASCII key (a Michelson string cannot hold it)", "tezos-storage://" + mandala + ".mainnet/%C3%A9", contentpath.TezosStorage{}, false},
		{"control byte", "tezos-storage://" + mandala + ".mainnet/%01", contentpath.TezosStorage{}, false},
		{"dot segment", "tezos-storage://" + mandala + ".mainnet/..", contentpath.TezosStorage{}, false},
		{"backslash", "tezos-storage://" + mandala + ".mainnet/a\\b", contentpath.TezosStorage{}, false},
		{"over-long key", "tezos-storage://" + mandala + ".mainnet/" + strings.Repeat("a", contentpath.MaxTezosStorageKeyBytes+1), contentpath.TezosStorage{}, false},
		{"other scheme", "web3://" + mandala + "/k", contentpath.TezosStorage{}, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, ok := contentpath.ParseTezosStorage(tt.uri)
			require.Equal(t, tt.ok, ok)
			if ok {
				assert.Equal(t, tt.want, got)
			}
		})
	}
}

// Every URI the parser accepts reads back as itself through the source URL,
// and one key has one source however it was spelled.
func TestTezosStorageRoundTrips(t *testing.T) {
	keys := []string{"", "001", "content", "a b", "a/b", "a%b", "x?y#z", "ünï"[:0] + "~._-", "100%", "a\nb", ".hidden", "a..b", strings.Repeat("k", 255), "!$&'()*+,;=:@"}
	for _, key := range keys {
		ts := contentpath.TezosStorage{Contract: mandala, Network: "mainnet", Key: key}
		src := ts.SourceURL()

		back, ok := contentpath.ParseTezosStorageSourceURL(src)
		require.True(t, ok, "source %q", src)
		assert.Equal(t, ts, back)
		assert.True(t, contentpath.IsTezosStorageSourceURL(src))
		assert.Equal(t, contentpath.SchemeTezosStorage, contentpath.DeviceLocalSourceScheme(src))

		fromURI, ok := contentpath.ParseTezosStorage(ts.URI())
		require.True(t, ok, "uri %q", ts.URI())
		assert.Equal(t, ts, fromURI)
		assert.Equal(t, src, fromURI.SourceURL())
	}
	// Two spellings of one key are one work.
	a, _ := contentpath.ParseTezosStorage("tezos-storage://" + mandala + ".mainnet/a%2fb")
	b, _ := contentpath.ParseTezosStorage("tezos-storage://" + mandala + ".mainnet/a%2Fb")
	assert.Equal(t, a.SourceURL(), b.SourceURL())
	c, _ := contentpath.ParseTezosStorage("tezos-storage://" + mandala + ".mainnet/%61bc")
	d, _ := contentpath.ParseTezosStorage("tezos-storage://" + mandala + ".mainnet/abc")
	assert.Equal(t, c.SourceURL(), d.SourceURL())
}

func TestParseTezosStorageSourceURLRefuses(t *testing.T) {
	good := contentpath.TezosStorage{Contract: mandala, Network: "mainnet", Key: "001"}.SourceURL()
	require.True(t, contentpath.IsTezosStorageSourceURL(good))
	host := strings.TrimPrefix(strings.TrimSuffix(good, "/001"), "https://")
	for name, raw := range map[string]string{
		"http":              "http://" + host + "/001",
		"port":              "https://" + host + ":443/001",
		"userinfo":          "https://u@" + host + "/001",
		"query":             good + "?x=1",
		"empty query":       good + "?",
		"fragment":          good + "#f",
		"look-alike suffix": "https://" + host + ".example/001",
		"non-canonical key": "https://" + host + "/%30%301",
		"lower-case escape": "https://" + host + "/a%2fb",
		"second slash":      "https://" + host + "/a/b",
		"short label":       "https://abc.mainnet.tezos-storage.invalid/001",
		"web3 host":         "https://" + strings.Replace(host, ".tezos-storage.", ".web3.", 1) + "/001",
	} {
		assert.False(t, contentpath.IsTezosStorageSourceURL(raw), name)
	}
}
