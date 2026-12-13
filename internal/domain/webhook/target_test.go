package webhook

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"testing"
)

func TestIsPublic(t *testing.T) {
	for addr, want := range map[string]bool{
		"93.184.216.34": true, "2606:4700::1111": true,
		"127.0.0.1": false, "10.1.2.3": false, "172.16.0.1": false, "192.168.0.1": false,
		"169.254.169.254": false, "100.64.0.1": false, "0.0.0.0": false, "224.0.0.1": false,
		"::1": false, "fe80::1": false, "fd00::1": false, "::ffff:127.0.0.1": false, "64:ff9b::a00:1": false,
	} {
		if got := isPublic(netip.MustParseAddr(addr)); got != want {
			t.Errorf("isPublic(%s) = %v, want %v", addr, got, want)
		}
	}
}

func TestClientBlocksPrivateAddressesAndRedirects(t *testing.T) {
	hits := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits++
		http.Redirect(w, r, "/internal", http.StatusTemporaryRedirect)
	}))
	defer srv.Close()

	if err := deliver(newClient(false), srv.URL, "s", "e", nil); !errors.Is(err, ErrInvalidURL) || hits != 0 {
		t.Errorf("private address was reached: err = %v, hits = %d", err, hits)
	}
	if err := deliver(newClient(true), srv.URL, "s", "e", nil); err == nil || hits != 1 {
		t.Errorf("redirect was followed: err = %v, hits = %d", err, hits)
	}
}
