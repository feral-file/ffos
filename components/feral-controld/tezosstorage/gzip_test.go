package tezosstorage

import (
	"bytes"
	"compress/gzip"
	"context"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func gz(t *testing.T, b []byte) []byte {
	t.Helper()
	var buf bytes.Buffer
	w, err := gzip.NewWriterLevel(&buf, gzip.BestCompression)
	require.NoError(t, err)
	_, err = w.Write(b)
	require.NoError(t, err)
	require.NoError(t, w.Close())
	return buf.Bytes()
}

func TestDecode(t *testing.T) {
	svg := []byte(`<svg xmlns="http://www.w3.org/2000/svg" width="1" height="1"/>`)
	xmlSVG := []byte("<?xml version=\"1.0\"?>\n<svg xmlns=\"http://www.w3.org/2000/svg\"/>")
	png := []byte("\x89PNG\r\n\x1a\n\x00\x00\x00\rIHDR")
	html := []byte("<!doctype html><html><body>hi</body></html>")

	twoMembers := append(gz(t, []byte("first")), gz(t, []byte("second"))...)
	nested := gz(t, gz(t, svg))
	truncated := gz(t, svg)
	truncated = truncated[:len(truncated)-6]
	badHeader := []byte{0x1f, 0x8b, 0xff, 0xff, 0xff}
	bomb := gz(t, bytes.Repeat([]byte{0}, MaxWorkBytes+1))
	atLimit := gz(t, bytes.Repeat([]byte("a"), MaxWorkBytes))

	tests := []struct {
		name      string
		key       string
		stored    []byte
		wantBody  []byte
		wantEnc   string
		wantType  string
		wantErr   error
		bodyCheck func(*testing.T, []byte)
	}{
		{name: "plain value is untouched", key: "contents", stored: html, wantBody: html, wantType: "text/html"},
		{name: "plain value with extension is untouched", key: "a.svg", stored: svg, wantBody: svg, wantType: "image/svg+xml"},
		{name: "gzip svg, no extension, sniffed", key: "0DB", stored: gz(t, svg), wantBody: svg, wantEnc: "gzip", wantType: "image/svg+xml"},
		{name: "gzip xml-prolog svg, no extension", key: "001", stored: gz(t, xmlSVG), wantBody: xmlSVG, wantEnc: "gzip", wantType: "image/svg+xml"},
		{name: "gzip png, no extension", key: "p", stored: gz(t, png), wantBody: png, wantEnc: "gzip", wantType: "image/png"},
		{name: "gzip html, no extension, stays html", key: "h", stored: gz(t, html), wantBody: html, wantEnc: "gzip", wantType: "text/html"},
		{name: "gzip with extension keeps the extension's type", key: "a.html", stored: gz(t, svg), wantBody: svg, wantEnc: "gzip", wantType: "text/html"},
		{name: "exactly at the limit is accepted", key: "k", stored: atLimit, wantEnc: "gzip", wantType: "text/html",
			bodyCheck: func(t *testing.T, b []byte) { assert.Len(t, b, MaxWorkBytes) }},
		{name: "gzip bomb one byte over the limit", key: "k", stored: bomb, wantErr: ErrTooLarge},
		{name: "only the first gzip member is read", key: "k", stored: twoMembers, wantBody: []byte("first"), wantEnc: "gzip", wantType: "text/html"},
		{name: "nested gzip is not unwrapped twice", key: "k", stored: nested, wantBody: gz(t, svg), wantEnc: "gzip", wantType: "text/html"},
		{name: "truncated stream", key: "k", stored: truncated, wantErr: ErrBadEncoding},
		{name: "magic with a corrupt header", key: "k", stored: badHeader, wantErr: ErrBadEncoding},
		{name: "magic only", key: "k", stored: []byte{0x1f, 0x8b}, wantErr: ErrBadEncoding},
		{name: "empty after gunzip", key: "k", stored: gz(t, nil), wantErr: ErrBadEncoding},
		{name: "other codecs are left alone", key: "k", stored: []byte("BZh91AY&SY"), wantBody: []byte("BZh91AY&SY"), wantType: "text/html"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			body, enc, ct, err := decode(tc.key, tc.stored)
			if tc.wantErr != nil {
				require.ErrorIs(t, err, tc.wantErr)
				return
			}
			require.NoError(t, err)
			if tc.bodyCheck != nil {
				tc.bodyCheck(t, body)
			} else {
				assert.Equal(t, tc.wantBody, body)
			}
			assert.Equal(t, tc.wantEnc, enc)
			assert.Equal(t, tc.wantType, ct)
		})
	}
}

// The second node is compared on the stored bytes, and the caller gets the
// decoded work.
func TestResolveGunzipsAfterTheSecondNodeConfirmed(t *testing.T) {
	svg := []byte(`<svg xmlns="http://www.w3.org/2000/svg"/>`)
	a, au := newFakeNode(t, 1000)
	b, bu := newFakeNode(t, 1000)
	a.metadata["001"] = gz(t, svg)
	b.metadata["001"] = gz(t, svg)
	w, err := resolverOver(au, bu).Resolve(context.Background(), req001)
	require.NoError(t, err)
	assert.Equal(t, svg, w.Body)
	assert.Equal(t, "gzip", w.Encoding)
	assert.Equal(t, "image/svg+xml", w.ContentType)
	assert.True(t, w.Confirmed)
}

func TestResolveGzipBombIsTooLarge(t *testing.T) {
	a, au := newFakeNode(t, 1000)
	a.metadata["001"] = gz(t, []byte(strings.Repeat("\x00", MaxWorkBytes+1)))
	_, err := resolverOver(au).Resolve(context.Background(), req001)
	require.ErrorIs(t, err, ErrTooLarge)
}
