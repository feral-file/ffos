package dp1_test

import (
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/feral-file/ffos-user/components/feral-controld/contentpath"
	"github.com/feral-file/ffos-user/components/feral-controld/dp1"
)

const tezosContract = "KT1DKBvxiwDR7qazNuuxCxY2AaXnoytmDE7H"

func tezosHost(t *testing.T) string {
	t.Helper()
	ts := contentpath.TezosStorage{Contract: tezosContract, Network: "mainnet"}
	return ts.Origin()
}

func TestTezosStorageSource(t *testing.T) {
	host := tezosHost(t)
	cases := []struct{ name, in, want string }{
		{"a key", "tezos-storage://" + tezosContract + ".mainnet/001", host + "/001"},
		{"the empty key", "tezos-storage://" + tezosContract + ".mainnet/", host + "/"},
		{"one spelling of an escaped key", "tezos-storage://" + tezosContract + ".mainnet/a%2fb", host + "/a%2Fb"},
		{"already device-local is unchanged", host + "/001", host + "/001"},
		{"host-less is left for the player to refuse", "tezos-storage:001", "tezos-storage:001"},
		{"a query is left for the player to refuse", "tezos-storage://" + tezosContract + ".mainnet/k?x=1", "tezos-storage://" + tezosContract + ".mainnet/k?x=1"},
		{"https is not ours", "https://cdn.example/x.html", "https://cdn.example/x.html"},
		{"web3 is the other scheme's", "web3://" + digitalSoulContract + ":1/artpiece", digitalSoulHost + "/artpiece"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			assert.Equal(t, tc.want, dp1.DeviceLocalSource(tc.in))
		})
	}
}

func TestTezosStorageSourceVariantsAndSameWork(t *testing.T) {
	raw := "tezos-storage://" + tezosContract + ".mainnet/001"
	mapped := tezosHost(t) + "/001"
	assert.Equal(t, []string{mapped}, dp1.DeviceLocalSourceVariants(raw))
	assert.Nil(t, dp1.DeviceLocalSourceVariants("https://cdn.example/x"))
	assert.True(t, dp1.SameDeviceLocalWork(raw, mapped))
	assert.True(t, dp1.SameDeviceLocalWork("tezos-storage://"+tezosContract+".mainnet/a%2fb", "tezos-storage://"+tezosContract+".mainnet/a%2Fb"))
	assert.False(t, dp1.SameDeviceLocalWork(raw, "tezos-storage://"+tezosContract+".mainnet/002"))
	assert.False(t, dp1.SameDeviceLocalWork(raw, "web3://"+digitalSoulContract+":1/001"))
}

func TestPlaylistDecodeMapsTezosStorageSources(t *testing.T) {
	doc := `{"dpVersion":"1.0.0","id":"p","title":"t","items":[` +
		`{"id":"a","source":"tezos-storage://` + tezosContract + `.mainnet/contents","duration":10,"license":"open"},` +
		`{"id":"b","source":"web3://` + digitalSoulContract + `:1/artpiece","duration":10,"license":"open"}]}`
	var p dp1.Playlist
	require.NoError(t, json.Unmarshal([]byte(doc), &p))
	require.Len(t, p.Items, 2)
	assert.Equal(t, tezosHost(t)+"/contents", p.Items[0].Source)
	assert.Equal(t, digitalSoulHost+"/artpiece", p.Items[1].Source, "web3 still maps beside it")
}
