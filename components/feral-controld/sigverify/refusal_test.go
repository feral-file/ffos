package sigverify_test

import (
	"crypto/ed25519"
	"crypto/rand"
	"encoding/json"
	"strings"
	"testing"

	"github.com/display-protocol/dp1-go/sign"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/feral-file/ffos-user/components/feral-controld/sigverify"
)

const bareDoc = `{"dpVersion":"1.1.0","title":"t","items":[{"source":"https://example.org/w"}]}`

// signedWith returns bareDoc carrying one entry whose payload_hash is
// right and whose other fields the case chooses.
func signedWith(t *testing.T, alg, role, sig string) []byte {
	t.Helper()
	hash, err := sign.PayloadHashString([]byte(bareDoc))
	require.NoError(t, err)
	var doc map[string]any
	require.NoError(t, json.Unmarshal([]byte(bareDoc), &doc))
	doc["signatures"] = []any{map[string]any{
		"alg": alg, "role": role, "sig": sig, "payload_hash": hash, "ts": "2026-01-01T00:00:00Z",
		"kid": "did:key:z6MkhaXgBZDvotDkL5257faiztiGiC2QtKLGpbnnEGta2doK",
	}}
	raw, err := json.Marshal(doc)
	require.NoError(t, err)
	return raw
}

// signedBy returns bareDoc with one real Ed25519 entry per role.
func signedBy(t *testing.T, key ed25519.PrivateKey, roles ...string) map[string]any {
	t.Helper()
	var doc map[string]any
	require.NoError(t, json.Unmarshal([]byte(bareDoc), &doc))
	entries := []any{}
	for _, role := range roles {
		entry, err := sign.SignMultiEd25519([]byte(bareDoc), key, role, "2026-01-01T00:00:00Z")
		require.NoError(t, err)
		entries = append(entries, entry)
	}
	doc["signatures"] = entries
	return doc
}

func marshal(t *testing.T, doc any) []byte {
	t.Helper()
	raw, err := json.Marshal(doc)
	require.NoError(t, err)
	return raw
}

// beside adds an entry dp1-go cannot check, with a correct payload hash.
func beside(t *testing.T, doc map[string]any, role string) map[string]any {
	t.Helper()
	hash, err := sign.PayloadHashString([]byte(bareDoc))
	require.NoError(t, err)
	doc["signatures"] = append(doc["signatures"].([]any), map[string]any{
		"alg": "ecdsa-p256", "role": role, "sig": "AA", "payload_hash": hash,
		"ts": "2026-01-01T00:00:00Z", "kid": "did:key:z6Mk",
	})
	return doc
}

func TestRefusal(t *testing.T) {
	_, key, err := ed25519.GenerateKey(rand.Reader)
	require.NoError(t, err)
	zeroSig := strings.Repeat("A", 86)
	for name, tc := range map[string]struct {
		doc     []byte
		refused bool
	}{
		"feed":                           {marshal(t, signedBy(t, key, "feed")), false},
		"curator and agent":              {marshal(t, signedBy(t, key, "curator", "agent")), false},
		"unchecked licensor beside feed": {marshal(t, beside(t, signedBy(t, key, "feed"), "licensor")), false},
		"unchecked agent beside feed":    {marshal(t, beside(t, signedBy(t, key, "feed"), "agent")), true},
		"agent only":                     {marshal(t, signedBy(t, key, "agent")), true},
		"unsigned":                       {[]byte(bareDoc), true},
		"empty list":                     {[]byte(`{"signatures":[]}`), true},
		"legacy without a trusted key":   {[]byte(`{"signature":"ed25519:00","title":"t"}`), true},
		"only an unchecked algorithm":    {signedWith(t, "ecdsa-p256", "curator", zeroSig), true},
		"signature wrong":                {signedWith(t, "ed25519", "curator", zeroSig), true},
		"payload hash wrong":             {[]byte(`{"title":"edited","signatures":[{"alg":"ed25519","kid":"k","role":"feed","sig":"x","payload_hash":"sha256:00"}]}`), true},
		"empty entry":                    {[]byte(`{"signatures":[{}]}`), true},
		"list is not a list":             {[]byte(`{"signatures":"x"}`), true},
		"two signature lists":            {[]byte(`{"signatures":[],"Signatures":[]}`), true},
	} {
		t.Run(name, func(t *testing.T) {
			verdict := sigverify.Verify(tc.doc)
			err := verdict.Refusal()
			assert.Equal(t, tc.refused, sigverify.IsRefused(err), "verdict %+v", verdict)
		})
	}
	var disabled *sigverify.Verdict
	assert.NoError(t, disabled.Refusal())
}

func TestVerifyLegacy(t *testing.T) {
	public, key, err := ed25519.GenerateKey(rand.Reader)
	require.NoError(t, err)
	other, _, err := ed25519.GenerateKey(rand.Reader)
	require.NoError(t, err)
	signature, err := sign.SignLegacyEd25519([]byte(bareDoc), key)
	require.NoError(t, err)
	var doc map[string]any
	require.NoError(t, json.Unmarshal([]byte(bareDoc), &doc))
	doc["signature"] = signature
	raw := marshal(t, doc)

	for name, tc := range map[string]struct {
		trusted []ed25519.PublicKey
		refused bool
	}{
		"trusted key": {[]ed25519.PublicKey{other, public}, false},
		"another key": {[]ed25519.PublicKey{other}, true},
		"no key":      {nil, true},
	} {
		t.Run(name, func(t *testing.T) {
			verdict := sigverify.Verify(raw)
			verdict.VerifyLegacy(raw, tc.trusted...)
			assert.Equal(t, tc.refused, sigverify.IsRefused(verdict.Refusal()))
		})
	}

	// §7.1.3: a signatures member wins over the legacy one, whatever it holds.
	for name, list := range map[string]any{
		"empty list": []any{}, "null": nil, "not a list": "x", "empty entry": []any{map[string]any{}},
	} {
		t.Run("beside signatures: "+name, func(t *testing.T) {
			doc["signatures"] = list
			raw := marshal(t, doc)
			verdict := sigverify.Verify(raw)
			verdict.VerifyLegacy(raw, public)
			assert.True(t, sigverify.IsRefused(verdict.Refusal()), "verdict %+v", verdict)
		})
	}
}
