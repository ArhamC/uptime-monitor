package monitor

import (
	"fmt"
	"net"
	"net/http"
	"net/netip"
	"syscall"
	"time"
)

// When the monitor is public, anyone with an account can make the server
// request any URL. Without a guard they could point it at addresses only the
// server can reach, such as the cloud provider's metadata service
// (169.254.169.254) or other internal machines. This is called server-side
// request forgery (SSRF).
//
// The check runs in the dialer's Control hook, which sees the actual IP
// being connected to after DNS lookup. Checking the hostname instead would
// be fooled by a domain that resolves to 127.0.0.1, and checking only the
// first request would miss redirects to internal addresses.

// cgnat is 100.64.0.0/10, shared address space that IsPrivate doesn't cover.
var cgnat = netip.MustParsePrefix("100.64.0.0/10")

// isPublic reports whether ip is safe to connect to from a public server.
func isPublic(ip netip.Addr) bool {
	ip = ip.Unmap() // treat ::ffff:127.0.0.1 like 127.0.0.1
	return ip.IsGlobalUnicast() &&
		!ip.IsPrivate() &&
		!ip.IsLoopback() &&
		!ip.IsLinkLocalUnicast() &&
		!cgnat.Contains(ip)
}

func blockPrivate(_, address string, _ syscall.RawConn) error {
	host, _, err := net.SplitHostPort(address)
	if err != nil {
		return err
	}
	ip, err := netip.ParseAddr(host)
	if err != nil {
		return err
	}
	if !isPublic(ip) {
		return fmt.Errorf("blocked: %s is a private or reserved address", ip)
	}
	return nil
}

// safeTransport is an HTTP transport that refuses to connect to non-public
// addresses and ignores proxy environment variables (a proxy would make the
// dial check see the proxy's address instead of the real target).
func safeTransport() *http.Transport {
	dialer := &net.Dialer{
		Timeout:   5 * time.Second,
		KeepAlive: 30 * time.Second,
		Control:   blockPrivate,
	}
	t := http.DefaultTransport.(*http.Transport).Clone()
	t.Proxy = nil
	t.DialContext = dialer.DialContext
	return t
}
