// Package httpclient provides HTTP transports for outbound requests.
package httpclient

import (
	"errors"
	"net"
	"net/http"
	"net/netip"
	"slices"
	"syscall"
	"time"

	"github.com/NdoleStudio/stacktrace"
)

// ErrNonPublicAddress is returned when a request resolves to an address which is not on the public internet.
var ErrNonPublicAddress = errors.New("address is not on the public internet")

// nonPublicPrefixes are special purpose ranges which netip.Addr does not classify as private.
var nonPublicPrefixes = []netip.Prefix{
	netip.MustParsePrefix("0.0.0.0/8"),
	netip.MustParsePrefix("100.64.0.0/10"),
	netip.MustParsePrefix("192.0.0.0/24"),
	netip.MustParsePrefix("198.18.0.0/15"),
	netip.MustParsePrefix("240.0.0.0/4"),
	// IPv6 ranges which can embed a private IPv4 address
	netip.MustParsePrefix("64:ff9b::/96"),
	netip.MustParsePrefix("64:ff9b:1::/48"),
	netip.MustParsePrefix("2001::/32"),
	netip.MustParsePrefix("2002::/16"),
	netip.MustParsePrefix("fec0::/10"),
}

// NewSSRFSafeTransport creates an http.Transport for requests to URLs supplied by users.
// The address is checked after DNS resolution on every connection, so redirects and DNS rebinding are covered.
func NewSSRFSafeTransport() *http.Transport {
	dialer := &net.Dialer{
		Timeout:   30 * time.Second,
		KeepAlive: 30 * time.Second,
		Control:   rejectNonPublicAddress,
	}

	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.DialContext = dialer.DialContext
	// With a proxy the dialer would check the address of the proxy instead of the destination.
	transport.Proxy = nil
	return transport
}

func rejectNonPublicAddress(_ string, address string, _ syscall.RawConn) error {
	addrPort, err := netip.ParseAddrPort(address)
	if err != nil {
		return stacktrace.Propagatef(err, "cannot parse address [%s]", address)
	}

	if !isPublic(addrPort.Addr().Unmap().WithZone("")) {
		return stacktrace.Propagatef(ErrNonPublicAddress, "cannot connect to [%s]", address)
	}
	return nil
}

func isPublic(ip netip.Addr) bool {
	return ip.IsGlobalUnicast() &&
		!ip.IsPrivate() &&
		!slices.ContainsFunc(nonPublicPrefixes, func(prefix netip.Prefix) bool { return prefix.Contains(ip) })
}
