package api

import (
	"context"
	"net"
	"slices"
	"testing"
)

func TestParseTailscaleStatus(t *testing.T) {
	for _, tc := range []struct {
		name, json string
		want       []string
	}{
		{"running", `{"BackendState":"Running","Self":{"DNSName":"mac.tail1234.ts.net.","TailscaleIPs":["100.101.102.103","fd7a:115c:a1e0::1"]},"CurrentTailnet":{"MagicDNSEnabled":true}}`,
			[]string{"100.101.102.103", "mac.tail1234.ts.net"}},
		{"no MagicDNS", `{"BackendState":"Running","Self":{"DNSName":"mac.tail1234.ts.net.","TailscaleIPs":["100.101.102.103"]},"CurrentTailnet":{"MagicDNSEnabled":false}}`,
			[]string{"100.101.102.103"}},
		{"stopped", `{"BackendState":"Stopped","Self":{"DNSName":"mac.tail1234.ts.net.","TailscaleIPs":["100.101.102.103"]}}`, nil},
		{"logged out", `{"BackendState":"NeedsLogin"}`, nil},
		{"not JSON", `tailscale: failed to connect to local tailscaled`, nil},
	} {
		if got := parseTailscaleStatus([]byte(tc.json)); !slices.Equal(got, tc.want) {
			t.Errorf("%s: got %q, want %q", tc.name, got, tc.want)
		}
	}
}

func TestHostsWhenListeningOnOneAddress(t *testing.T) {
	if got := Hosts(context.Background(), net.ParseIP("100.101.102.103")); !slices.Equal(got, []string{"100.101.102.103"}) {
		t.Fatalf("got %q", got)
	}
}
