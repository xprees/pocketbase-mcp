package oidc

import (
	"fmt"
	"net"
	"net/http"
	"net/netip"
	"syscall"
	"time"
)

// Ranges that are not covered by the netip checks but still lead to internal
// services or to another IPv4 address.
var blockedRanges = []netip.Prefix{
	netip.MustParsePrefix("0.0.0.0/8"),
	netip.MustParsePrefix("100.64.0.0/10"), // carrier-grade NAT, some cloud metadata
	netip.MustParsePrefix("192.0.0.0/24"),
	netip.MustParsePrefix("198.18.0.0/15"),
	netip.MustParsePrefix("240.0.0.0/4"),
	netip.MustParsePrefix("::/96"),           // old IPv4 in IPv6
	netip.MustParsePrefix("::ffff:0:0:0/96"), // the same, translated
	netip.MustParsePrefix("fec0::/10"),       // old private range
	netip.MustParsePrefix("64:ff9b::/96"),    // NAT64
	netip.MustParsePrefix("64:ff9b:1::/48"),  // local NAT64
	netip.MustParsePrefix("2001::/32"),       // Teredo
	netip.MustParsePrefix("2002::/16"),       // 6to4
}

// checkAddress runs on the address after DNS, right before connecting, so a
// name that resolves to an internal service is refused too.
func checkAddress(address string) error {
	ap, err := netip.ParseAddrPort(address)
	if err != nil {
		return err
	}
	ip := ap.Addr().Unmap().WithZone("")
	allowed := ip.IsGlobalUnicast() && !ip.IsPrivate() && ap.Port() == 443
	for _, r := range blockedRanges {
		allowed = allowed && !r.Contains(ip)
	}
	if !allowed {
		return fmt.Errorf("connections to %s are not allowed", address)
	}
	return nil
}

// newHTTPClient returns the client for addresses that strangers choose. The
// library uses its own protection only for the client document, not for other
// addresses inside that document, so we pass this one for everything.
func newHTTPClient() *http.Client {
	dialer := &net.Dialer{
		Timeout: 5 * time.Second,
		Control: func(_, address string, _ syscall.RawConn) error { return checkAddress(address) },
	}
	return &http.Client{
		Timeout: 10 * time.Second,
		Transport: &http.Transport{
			// No proxy: the dialer would check the proxy instead of the target.
			DialContext:            dialer.DialContext,
			TLSHandshakeTimeout:    5 * time.Second,
			ResponseHeaderTimeout:  5 * time.Second,
			MaxResponseHeaderBytes: 64 << 10,
			MaxIdleConns:           10,
			IdleConnTimeout:        30 * time.Second,
			ForceAttemptHTTP2:      true,
		},
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
}
