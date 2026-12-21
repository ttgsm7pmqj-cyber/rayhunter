package main

import (
	"context"
	"errors"
	"net"
	"net/http"
	"net/netip"
	"syscall"
)

const (
	mobileDevice       = "rmnet_mhi0"
	mobileMark         = 0x52485001
	mobilePushoverHost = "api.pushover.net"
	mobilePushoverAddr = mobilePushoverHost + ":443"
)

var errMobileUnavailable = errors.New("mobile transport unavailable")

func sendMobile(c credentials, test bool, dns string) string {
	if !c.valid() {
		return "rejected"
	}
	server, err := netip.ParseAddr(dns)
	if err != nil || !mobileDNSAddress(server) {
		return "unavailable"
	}

	dialer := &net.Dialer{Control: bindMobileSocket}
	resolver := mobileResolver(server, dialer.DialContext)
	transport := &http.Transport{
		DisableKeepAlives:      true,
		DisableCompression:     true,
		MaxResponseHeaderBytes: 16 << 10,
		DialContext: func(ctx context.Context, network, address string) (net.Conn, error) {
			return dialMobileHTTPS(ctx, network, address, resolver.LookupNetIP, dialer.DialContext)
		},
	}
	// Cancel any detached transport dial after the one-shot request ends.
	defer transport.CloseIdleConnections()
	// The transport uses the fixed URL's hostname for normal TLS verification.
	return sendWithTransport(c, test, transport)
}

func bindMobileSocket(_, _ string, socket syscall.RawConn) error {
	var bindErr error
	if err := socket.Control(func(fd uintptr) {
		bindErr = syscall.BindToDevice(int(fd), mobileDevice)
		if bindErr == nil {
			bindErr = syscall.SetsockoptInt(int(fd), syscall.SOL_SOCKET, syscall.SO_MARK, mobileMark)
		}
	}); err != nil || bindErr != nil {
		return errMobileUnavailable
	}
	return nil
}

func mobileDNSAddress(ip netip.Addr) bool {
	// DHCP can legitimately supply a carrier-private resolver.
	return ip.Is4() && ip.IsGlobalUnicast() && ip.As4()[0] != 0 && ip.As4()[0] < 240
}

func mobileResolver(server netip.Addr, dial func(context.Context, string, string) (net.Conn, error)) *net.Resolver {
	address := netip.AddrPortFrom(server, 53).String()
	return &net.Resolver{
		PreferGo:     true,
		StrictErrors: true,
		Dial: func(ctx context.Context, network, _ string) (net.Conn, error) {
			switch network {
			case "udp", "tcp":
				return dial(ctx, network+"4", address)
			default:
				return nil, errMobileUnavailable
			}
		},
	}
}

func dialMobileHTTPS(ctx context.Context, network, address string,
	lookup func(context.Context, string, string) ([]netip.Addr, error),
	dial func(context.Context, string, string) (net.Conn, error),
) (net.Conn, error) {
	if network != "tcp" || address != mobilePushoverAddr {
		return nil, errMobileUnavailable
	}
	// The Go resolver may use local route probes to sort multiple answers.
	// These probes send no DNS payload. DNS exchanges use mobileResolver's Dial.
	addresses, err := lookup(ctx, "ip4", mobilePushoverHost+".")
	if err != nil {
		return nil, errMobileUnavailable
	}
	for _, ip := range addresses {
		if isPublicMobileIPv4(ip) {
			conn, err := dial(ctx, "tcp4", netip.AddrPortFrom(ip, 443).String())
			if err != nil {
				return nil, errMobileUnavailable
			}
			return conn, nil
		}
	}
	return nil, errMobileUnavailable
}

var mobileSpecialUse = [...]netip.Prefix{
	netip.MustParsePrefix("100.64.0.0/10"),
	netip.MustParsePrefix("192.0.0.0/24"),
	netip.MustParsePrefix("192.0.2.0/24"),
	netip.MustParsePrefix("192.88.99.0/24"),
	netip.MustParsePrefix("198.18.0.0/15"),
	netip.MustParsePrefix("198.51.100.0/24"),
	netip.MustParsePrefix("203.0.113.0/24"),
}

func isPublicMobileIPv4(ip netip.Addr) bool {
	if !mobileDNSAddress(ip) || ip.IsPrivate() {
		return false
	}
	for _, prefix := range mobileSpecialUse {
		if prefix.Contains(ip) {
			return false
		}
	}
	return true
}
