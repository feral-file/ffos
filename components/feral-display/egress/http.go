package main

import (
	"log"
	"net/http"
	"net/http/httputil"
)

func proxyHTTP(w http.ResponseWriter, r *http.Request) {
	p := httputil.ReverseProxy{ErrorHandler: proxyFailure, Transport: transport, Rewrite: func(req *httputil.ProxyRequest) {
		req.Out.Host = req.Out.URL.Host
		req.Out.Header.Del("Proxy-Authorization")
	}}
	p.ServeHTTP(w, r)
}

// Transport errors can include URLs, hostnames and credentials.
func proxyFailure(w http.ResponseWriter, _ *http.Request, _ error) {
	log.Print("artwork broker: destination denied or unavailable")
	http.Error(w, "Destination denied or unavailable", http.StatusBadGateway)
}
