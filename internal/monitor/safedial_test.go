package monitor

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"testing"
	"time"
)

func TestIsPublic(t *testing.T) {
	cases := map[string]bool{
		"8.8.8.8":         true,
		"1.1.1.1":         true,
		"2606:4700::1111": true,
		"127.0.0.1":       false, // loopback
		"::1":             false,
		"10.0.0.5":        false, // private
		"172.16.3.4":      false,
		"192.168.1.1":     false,
		"169.254.169.254": false, // cloud metadata service
		"100.64.0.1":      false, // carrier-grade NAT
		"0.0.0.0":         false,
		"fdaa::1":         false, // IPv6 private (Fly.io's internal network)
		"fe80::1":         false, // IPv6 link-local
		"::ffff:10.0.0.1": false, // IPv4-mapped private address
		"224.0.0.1":       false, // multicast
	}
	for raw, want := range cases {
		if got := isPublic(netip.MustParseAddr(raw)); got != want {
			t.Errorf("isPublic(%s) = %v, want %v", raw, got, want)
		}
	}
}

func TestPublicOnlyCheckerBlocksLocalhost(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Error("the request should never reach a local server")
	}))
	defer srv.Close()

	got := NewChecker(time.Second, true).Check(context.Background(), 1, srv.URL)
	if got.Up || !strings.Contains(got.Error, "blocked") {
		t.Errorf("got up=%v error=%q, want a blocked error", got.Up, got.Error)
	}
}
