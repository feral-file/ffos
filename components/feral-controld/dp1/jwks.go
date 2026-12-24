package dp1

import (
	"crypto/ed25519"
	"encoding/base64"
	"encoding/json"
	goio "io"
	"net/url"

	"go.uber.org/zap"
)

// maxJWKSBytes bounds the key set read for a legacy signature.
const maxJWKSBytes = 64 << 10

// feedKeys returns the Ed25519 keys the feed that served playlistURL publishes
// at /.well-known/jwks.json, one of the trust anchors DP-1 §7.1.2 names for a
// legacy signature. Any failure returns no keys, which refuses the document.
func (d *dp1) feedKeys(playlistURL string) []ed25519.PublicKey {
	parsed, err := url.Parse(playlistURL)
	if err != nil || (parsed.Scheme != "https" && parsed.Scheme != "http") || parsed.Host == "" {
		return nil
	}
	jwks := (&url.URL{Scheme: parsed.Scheme, Host: parsed.Host, Path: "/.well-known/jwks.json"}).String()
	resp, err := d.httpClient.Get(jwks)
	if err != nil {
		d.logger.Warn("Failed to fetch the feed's JWKS", zap.Error(err))
		return nil
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != 200 {
		d.logger.Warn("Failed to fetch the feed's JWKS", zap.String("status", resp.Status))
		return nil
	}
	body, err := d.io.ReadAll(goio.LimitReader(resp.Body, maxJWKSBytes))
	if err != nil {
		d.logger.Warn("Failed to read the feed's JWKS", zap.Error(err))
		return nil
	}
	var set struct {
		Keys []struct {
			Kty string `json:"kty"`
			Crv string `json:"crv"`
			X   string `json:"x"`
		} `json:"keys"`
	}
	if err := json.Unmarshal(body, &set); err != nil {
		d.logger.Warn("Failed to parse the feed's JWKS", zap.Error(err))
		return nil
	}
	var keys []ed25519.PublicKey
	for _, k := range set.Keys {
		if k.Kty != "OKP" || k.Crv != "Ed25519" {
			continue
		}
		if raw, err := base64.RawURLEncoding.DecodeString(k.X); err == nil && len(raw) == ed25519.PublicKeySize {
			keys = append(keys, raw)
		}
	}
	return keys
}
