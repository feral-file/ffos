package tezosstorage

import (
	"encoding/json"
	"os"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// ScriptExpr: the vector for "" is the one the design measured against a
// node's pack_data; "001" is the key of Tezos Mandala's %metadata on mainnet
// and the node returned a value for exactly this hash (2026-12-18).
func TestScriptExpr(t *testing.T) {
	assert.Equal(t, "expru5X1yxJG6ezR2uHMotwMLNmSzQyh5t1vUnhjx4cS6Pv9qE1Sdo", ScriptExpr(""))
	assert.Equal(t, mandalaKey001Expr, ScriptExpr("001"))
	assert.NotEqual(t, ScriptExpr("a"), ScriptExpr("b"))
	// A newline is a legal Michelson string byte; the node packs it as 0a.
	assert.NotEqual(t, ScriptExpr("a\nb"), ScriptExpr("ab"))
}

const mandalaKey001Expr = "expruBjaiwqWwVxJfDYKSpb5jnAfdqBntVb3EvnRpoZmfHXqXofgUr"

func load(t *testing.T, name string) (typ, val node) {
	t.Helper()
	b, err := os.ReadFile("testdata/" + name) //nolint:gosec // a fixed fixture name
	require.NoError(t, err)
	var s struct {
		Code    []node `json:"code"`
		Storage node   `json:"storage"`
	}
	require.NoError(t, json.Unmarshal(b, &s))
	require.Len(t, s.Code, 1)
	return s.Code[0].Args[0], s.Storage
}

// The recorded storage of the Tezos Mandala contract: %metadata is the second
// field of a right pair nested three deep in the left branch, and the value
// is nested SEQUENCES, not Pair primitives (measured).
func TestFindMetadataBigMapOnARecordedStorage(t *testing.T) {
	typ, val := load(t, "mandala_script.json")
	id, err := findMetadataBigMap(typ, val)
	require.NoError(t, err)
	assert.Equal(t, "1224", id)
}

func p(s string) node {
	var n node
	if err := json.Unmarshal([]byte(s), &n); err != nil {
		panic(err)
	}
	return n
}

const (
	bmMeta  = `{"prim":"big_map","args":[{"prim":"string"},{"prim":"bytes"}],"annots":["%metadata"]}`
	nat     = `{"prim":"nat"}`
	tInt    = `{"int":"%d"}`
	bmOther = `{"prim":"big_map","args":[{"prim":"nat"},{"prim":"bytes"}],"annots":["%ledger"]}`
)

func TestFindMetadataBigMap(t *testing.T) {
	tests := []struct {
		name, typ, val, want string
		err                  bool
	}{
		{"top-level pair, Pair value", `{"prim":"pair","args":[` + nat + `,` + bmMeta + `]}`,
			`{"prim":"Pair","args":[{"int":"7"},{"int":"42"}]}`, "42", false},
		{"left branch", `{"prim":"pair","args":[{"prim":"pair","args":[` + bmMeta + `,` + nat + `]},` + nat + `]}`,
			`{"prim":"Pair","args":[{"prim":"Pair","args":[{"int":"9"},{"int":"1"}]},{"int":"2"}]}`, "9", false},
		{"n-ary type, n-ary Pair value", `{"prim":"pair","args":[` + nat + `,` + nat + `,` + bmMeta + `]}`,
			`{"prim":"Pair","args":[{"int":"1"},{"int":"2"},{"int":"3"}]}`, "3", false},
		{"n-ary type, nested Pair value", `{"prim":"pair","args":[` + nat + `,` + nat + `,` + bmMeta + `]}`,
			`{"prim":"Pair","args":[{"int":"1"},{"prim":"Pair","args":[{"int":"2"},{"int":"3"}]}]}`, "3", false},
		{"binary type, sequence value", `{"prim":"pair","args":[` + nat + `,{"prim":"pair","args":[` + nat + `,` + bmMeta + `]}]}`,
			`[{"int":"1"},{"int":"2"},{"int":"5"}]`, "5", false},
		{"deeper comb", `{"prim":"pair","args":[` + nat + `,{"prim":"pair","args":[` + nat + `,{"prim":"pair","args":[` + bmOther + `,` + bmMeta + `]}]}]}`,
			`{"prim":"Pair","args":[{"int":"1"},{"int":"2"},{"int":"3"},{"int":"4"}]}`, "4", false},

		{"inside an or", `{"prim":"pair","args":[` + nat + `,{"prim":"or","args":[` + bmMeta + `,` + nat + `]}]}`,
			`{"prim":"Pair","args":[{"int":"1"},{"prim":"Left","args":[{"int":"2"}]}]}`, "", true},
		{"inside an option", `{"prim":"pair","args":[` + nat + `,{"prim":"option","args":[` + bmMeta + `]}]}`,
			`{"prim":"Pair","args":[{"int":"1"},{"prim":"None"}]}`, "", true},
		{"inside a map", `{"prim":"pair","args":[` + nat + `,{"prim":"map","args":[{"prim":"nat"},` + bmMeta + `]}]}`,
			`{"prim":"Pair","args":[{"int":"1"},[]]}`, "", true},
		{"named %metadata but the wrong type", `{"prim":"pair","args":[` + nat + `,{"prim":"big_map","args":[{"prim":"nat"},{"prim":"bytes"}],"annots":["%metadata"]}]}`,
			`{"prim":"Pair","args":[{"int":"1"},{"int":"2"}]}`, "", true},
		{"%metadata is a plain nat", `{"prim":"pair","args":[` + nat + `,{"prim":"nat","annots":["%metadata"]}]}`,
			`{"prim":"Pair","args":[{"int":"1"},{"int":"2"}]}`, "", true},
		{"no such field", `{"prim":"pair","args":[` + nat + `,` + bmOther + `]}`,
			`{"prim":"Pair","args":[{"int":"1"},{"int":"2"}]}`, "", true},
		{"two %metadata fields", `{"prim":"pair","args":[` + bmMeta + `,` + bmMeta + `]}`,
			`{"prim":"Pair","args":[{"int":"1"},{"int":"2"}]}`, "", true},
		{"storage does not match its type", `{"prim":"pair","args":[` + nat + `,` + bmMeta + `]}`,
			`{"int":"1"}`, "", true},
		{"metadata value is not an id", `{"prim":"pair","args":[` + nat + `,` + bmMeta + `]}`,
			`{"prim":"Pair","args":[{"int":"1"},{"prim":"Elt"}]}`, "", true},
		{"bare big_map storage", bmMeta, `{"int":"11"}`, "11", false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			id, err := findMetadataBigMap(p(tt.typ), p(tt.val))
			if tt.err {
				require.Error(t, err)
				return
			}
			require.NoError(t, err)
			assert.Equal(t, tt.want, id)
		})
	}
	// Only a field that is not there at all, or is the wrong type, is "no
	// value"; a script that does not parse as its type is a node's problem.
	_, err := findMetadataBigMap(p(`{"prim":"pair","args":[`+nat+`,`+bmOther+`]}`), p(`{"prim":"Pair","args":[{"int":"1"},{"int":"2"}]}`))
	assert.ErrorIs(t, err, ErrNotFound)
	_, err = findMetadataBigMap(p(`{"prim":"pair","args":[`+nat+`,`+bmMeta+`]}`), p(`{"int":"1"}`))
	assert.NotErrorIs(t, err, ErrNotFound)
}

func TestContentTypeFollowsTheKeyExtension(t *testing.T) {
	for key, want := range map[string]string{
		"001": "text/html", "": "text/html", "content": "text/html",
		"art.svg": "image/svg+xml", "ART.PNG": "image/png", "a.json": "application/json",
		"a/b.html": "text/html", "x.unknown": "text/html", "dir.svg/noext": "text/html",
	} {
		assert.Equal(t, want, contentTypeFor(key), key)
	}
	assert.True(t, strings.HasPrefix(contentTypeFor("v.mp4"), "video/"))
}

// A second recorded storage: a Pair primitive whose first argument is a
// sequence (the mixed spelling the node also emits).
func TestFindMetadataBigMapOnASecondRecordedStorage(t *testing.T) {
	typ, val := load(t, "second_script.json")
	id, err := findMetadataBigMap(typ, val)
	require.NoError(t, err)
	assert.Equal(t, "836", id)
}
