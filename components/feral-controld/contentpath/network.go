package contentpath

import (
	"context"
	"encoding/json"
	"net/netip"
	"os/exec"
	"strings"
	"time"
)

const BrokerSocket = "/run/feral-artwork.sock"

// Reject special-purpose space including proxy-router synthetic answers.
// Only the router knows the final destination of a fake-IP connection.
var blocked = []string{"0.0.0.0/8", "100.64.0.0/10", "192.0.0.0/24", "192.0.2.0/24", "192.88.99.0/24", "198.18.0.0/15", "198.51.100.0/24", "203.0.113.0/24", "240.0.0.0/4", "2001::/23", "2001:db8::/32", "2002::/16", "3fff::/20"}

func PublicIP(ip netip.Addr) bool {
	ip = ip.Unmap()
	if !ip.IsGlobalUnicast() || ip.IsPrivate() || ip.Zone() != "" || (ip.Is6() && !netip.MustParsePrefix("2000::/3").Contains(ip)) {
		return false
	}
	for _, s := range blocked {
		if netip.MustParsePrefix(s).Contains(ip) {
			return false
		}
	}
	return true
}

func PublicName(host string) bool {
	host = strings.TrimSuffix(strings.ToLower(host), ".")
	return strings.Contains(host, ".") && !strings.HasSuffix(host, ".") && !strings.HasSuffix(host, ".localhost") && !strings.HasSuffix(host, ".local") && host != "home.arpa" && !strings.HasSuffix(host, ".home.arpa")
}

// PublicRoute checks the actual matched prefix, not the synthesized host
// route returned without fibmatch. Never cache this across connections.
func PublicRoute(ctx context.Context, ip netip.Addr) bool {
	if !PublicIP(ip) {
		return false
	}
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	raw, err := exec.CommandContext(ctx, "/usr/bin/ip", "-j", "route", "get", "fibmatch", ip.Unmap().String()).Output() // #nosec G204 -- fixed command and numeric IP from netip, no shell.
	return err == nil && defaultRoute(raw)
}

func defaultRoute(raw []byte) bool {
	var routes []struct{ Dst, Type string }
	return json.Unmarshal(raw, &routes) == nil && len(routes) == 1 && routes[0].Dst == "default" && (routes[0].Type == "" || routes[0].Type == "unicast")
}
