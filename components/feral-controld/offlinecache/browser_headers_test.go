package offlinecache

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestBrowserHeadersKeepEachSecurityPolicy(t *testing.T) {
	fields, ok := browserReplayHeaders(map[string]string{"Content-Security-Policy": "default-src 'self'\nscript-src 'none'", "X-Frame-Options": "DENY", "Content-Encoding": "gzip", "Content-Length": "12", "Vary": "Accept-Encoding"})
	require.True(t, ok)
	count := 0
	for _, f := range fields {
		if f.Name == "Content-Security-Policy" {
			count++
		}
		require.NotEqual(t, "Content-Encoding", f.Name)
		require.NotEqual(t, "Content-Length", f.Name)
	}
	require.Equal(t, 2, count)
	for _, raw := range []map[string]string{{"Set-Cookie": "secret=1"}, {"Vary": "Cookie"}, {"Content-Security-Policy": "self\r\nignored"}} {
		_, ok = browserReplayHeaders(raw)
		require.False(t, ok)
	}
}

func TestRefetchedBodyOwnsBrowserPolicy(t *testing.T) {
	const source = "https://example.test/work"
	resource := Resource{URL: source, BrowserPolicyVersion: 2, HeaderFields: []HeaderField{{"Content-Security-Policy", "script-src 'nonce-old'"}}}
	req := httptest.NewRequest("GET", source, nil)
	resp := &http.Response{StatusCode: 200, Request: req, Header: http.Header{"Content-Security-Policy": {"script-src 'nonce-new'"}}}
	resource.captureBodyHeaders(resp)
	require.Equal(t, 2, resource.BrowserPolicyVersion)
	require.Equal(t, []HeaderField{{"Content-Security-Policy", "script-src 'nonce-new'"}}, resource.HeaderFields)
	resp.Request = httptest.NewRequest("GET", "https://another.test/work", nil)
	resource.captureBodyHeaders(resp)
	require.Zero(t, resource.BrowserPolicyVersion)
	require.Empty(t, resource.HeaderFields)
}

func TestAnonymousPublicOriginVariant(t *testing.T) {
	const source = "https://fixture.test/work"
	for _, tc := range []struct {
		name, vary, origin, policy, request string
		want                                bool
	}{
		{"public", "Origin, Accept-Encoding", "*", "public, max-age=12", "", true},
		{"reflected", "Origin", "https://fixture.test", "public", "", false},
		{"no wildcard", "Origin", "", "public", "", false},
		{"no public", "Origin", "*", "max-age=12", "", false},
		{"private", "Origin", "*", "public, private=Set-Cookie", "", false},
		{"no store", "Origin", "*", "public, no-store", "", false},
		{"cookie", "Origin", "*", "public", "Cookie", false},
		{"auth", "Origin", "*", "public", "Authorization", false},
		{"origin sent", "Origin", "*", "public", "Origin", false},
		{"other variant", "Origin, Cookie", "*", "public", "", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodGet, source, nil)
			if tc.request != "" {
				req.Header.Set(tc.request, "value")
			}
			resp := &http.Response{StatusCode: 200, Request: req, Header: http.Header{"Vary": {tc.vary}, "Access-Control-Allow-Origin": {tc.origin}, "Cache-Control": {tc.policy}}}
			r := Resource{URL: source}
			r.captureBodyHeaders(resp)
			require.Equal(t, tc.want, r.BrowserPolicyVersion == 2)
			if tc.want {
				require.Contains(t, r.HeaderFields, HeaderField{"Vary", tc.vary})
				require.Contains(t, r.HeaderFields, HeaderField{"Access-Control-Allow-Origin", "*"})
				resp.Header.Set("Set-Cookie", "id=1")
				r.captureBodyHeaders(resp)
				require.Zero(t, r.BrowserPolicyVersion)
			}
		})
	}
}
