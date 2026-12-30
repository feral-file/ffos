package arweave

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// arweave.net answers /tx/<id> of a bundled item with 400 and no body, other
// gateways with 404. Both must lead to the item, or one gateway is no fallback
// for the other.
func TestHTTPNodeReadsAnItemItsTxRouteRefuses(t *testing.T) {
	const id = "RqNbwdwH-i738FuKq8u_aWU_E_CJTRiyqQptPj7MqYg"
	for _, status := range []int{http.StatusBadRequest, http.StatusNotFound} {
		mux := http.NewServeMux()
		mux.HandleFunc("GET /tx/"+id, func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(status) })
		mux.HandleFunc("POST /graphql", func(w http.ResponseWriter, _ *http.Request) {
			_, _ = w.Write(fixture(t, "item_"+id+".graphql.json"))
		})
		mux.HandleFunc("GET /raw/"+id, func(w http.ResponseWriter, _ *http.Request) {
			_, _ = w.Write(fixture(t, "item_"+id+".data"))
		})
		server := httptest.NewServer(mux)
		work, err := NewResolver([]string{server.URL}, server.Client(), nil).Resolve(context.Background(), Request{TxID: id})
		server.Close()
		require.NoError(t, err, status)
		assert.Len(t, work.Body, 22234, status)
	}
}

// Anywhere else 400 is a failed node, never "the work does not exist".
func TestHTTPNodeBadRequestElsewhereIsNotMissing(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusBadRequest)
	}))
	defer server.Close()
	node := &HTTPNode{Base: server.URL, Client: server.Client()}
	_, _, err := node.Offset(context.Background(), smallTx)
	assert.ErrorIs(t, err, errBadRequest)
	assert.NotErrorIs(t, err, errMissing)
	_, err = NewResolverFromNodes([]Node{node}, nil).Resolve(context.Background(), Request{TxID: smallTx})
	require.Error(t, err)
	assert.NotErrorIs(t, err, ErrNotFound)
}
