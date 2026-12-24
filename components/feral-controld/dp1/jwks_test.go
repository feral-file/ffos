package dp1_test

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/base64"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/display-protocol/dp1-go/sign"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap/zaptest"

	"github.com/feral-file/ffos-user/components/feral-controld/dp1"
	"github.com/feral-file/ffos-user/components/feral-controld/sigverify"
	"github.com/feral-file/ffos-user/components/feral-controld/wrapper"
)

// legacySigned returns a playlist with a legacy signature and its JWKS entry
// under the given curve name.
func legacySigned(t *testing.T) (signed []byte, key func(crv string) string) {
	t.Helper()
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	require.NoError(t, err)
	doc := []byte(`{"dpVersion":"1.0.0","title":"Legacy","items":[{"id":"00000000-0000-4000-8000-000000000001","source":"https://example.com/a","duration":10}]}`)
	sig, err := sign.SignLegacyEd25519(doc, priv)
	require.NoError(t, err)
	signed = append(doc[:len(doc)-1:len(doc)-1], []byte(`,"signature":"`+sig+`"}`)...)
	return signed, func(crv string) string {
		return fmt.Sprintf(`{"kty":"OKP","crv":%q,"x":%q}`, crv, base64.RawURLEncoding.EncodeToString(pub))
	}
}

// A legacy signature plays only when the serving origin publishes its key.
func TestDP1_LegacySignatureAgainstFeedKeys(t *testing.T) {
	signed, key := legacySigned(t)

	for name, tc := range map[string]struct {
		status int
		jwks   string
		plays  bool
	}{
		"published key":    {http.StatusOK, `{"keys":[` + key("P-256") + `,` + key("Ed25519") + `]}`, true},
		"wrong curve only": {http.StatusOK, `{"keys":[` + key("P-256") + `]}`, false},
		"no key set":       {http.StatusNotFound, "", false},
		"malformed":        {http.StatusOK, `{"keys":`, false},
	} {
		t.Run(name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == "/.well-known/jwks.json" {
					w.WriteHeader(tc.status)
					_, _ = io.WriteString(w, tc.jwks)
					return
				}
				_, _ = w.Write(signed)
			}))
			defer server.Close()
			client := dp1.New(wrapper.NewHTTPClient(), wrapper.NewJSON(), wrapper.NewIO(), zaptest.NewLogger(t), false, true)

			playlist, _, err := client.FetchPlaylist(context.Background(), server.URL+"/playlist.json")

			if !tc.plays {
				require.True(t, sigverify.IsRefused(err), "got %v", err)
				return
			}
			require.NoError(t, err)
			require.Equal(t, sigverify.StatusValid, playlist.Verification.Status)
		})
	}
}

// After a redirect the serving origin is the one that answered, so its keys
// decide and those of the origin first asked do not.
func TestDP1_LegacySignatureAfterRedirect(t *testing.T) {
	signed, key := legacySigned(t)
	keySet := `{"keys":[` + key("Ed25519") + `]}`

	for name, tc := range map[string]struct {
		firstJWKS, servingJWKS string
		plays                  bool
	}{
		"key at the serving origin": {`{"keys":[]}`, keySet, true},
		"key at the first origin":   {keySet, `{"keys":[]}`, false},
	} {
		t.Run(name, func(t *testing.T) {
			serving := http.NewServeMux()
			serving.HandleFunc("/.well-known/jwks.json", func(w http.ResponseWriter, _ *http.Request) {
				_, _ = io.WriteString(w, tc.servingJWKS)
			})
			serving.HandleFunc("/playlist.json", func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write(signed) })
			servingServer := httptest.NewServer(serving)
			defer servingServer.Close()

			first := http.NewServeMux()
			first.HandleFunc("/.well-known/jwks.json", func(w http.ResponseWriter, _ *http.Request) {
				_, _ = io.WriteString(w, tc.firstJWKS)
			})
			first.Handle("/playlist.json", http.RedirectHandler(servingServer.URL+"/playlist.json", http.StatusFound))
			firstServer := httptest.NewServer(first)
			defer firstServer.Close()

			client := dp1.New(wrapper.NewHTTPClient(), wrapper.NewJSON(), wrapper.NewIO(), zaptest.NewLogger(t), false, true)
			_, _, err := client.FetchPlaylist(context.Background(), firstServer.URL+"/playlist.json")

			if tc.plays {
				require.NoError(t, err)
				return
			}
			require.True(t, sigverify.IsRefused(err), "got %v", err)
		})
	}
}
