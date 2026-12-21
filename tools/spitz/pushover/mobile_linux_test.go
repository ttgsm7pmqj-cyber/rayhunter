package main

import (
	"context"
	"errors"
	"net"
	"net/netip"
	"testing"
)

func TestMobileRejectsInvalidDNS(t *testing.T) {
	c := credentials{Token: senderDummyToken, User: senderDummyUser}
	for _, dns := range []string{"", "router.local", "192.168.1.1:53", "::ffff:192.168.1.1", "2001:db8::1", "127.0.0.1", "169.254.1.1", "0.0.0.0", "224.0.0.1", "255.255.255.255"} {
		if got := sendMobile(c, true, dns); got != "unavailable" {
			t.Errorf("invalid DNS %q returned %q", dns, got)
		}
	}
	if got := sendMobile(credentials{}, true, "10.1.2.3"); got != "rejected" {
		t.Errorf("invalid credentials returned %q", got)
	}
}

func TestMobileResolverUsesOnlyDHCPServer(t *testing.T) {
	server := netip.MustParseAddr("100.65.1.2")
	if !mobileDNSAddress(server) || !mobileDNSAddress(netip.MustParseAddr("10.1.2.3")) {
		t.Fatal("carrier-private DNS must be usable")
	}
	for _, network := range []string{"udp", "tcp", "unix"} {
		t.Run(network, func(t *testing.T) {
			calls := 0
			resolver := mobileResolver(server, func(_ context.Context, gotNetwork, address string) (net.Conn, error) {
				calls++
				if gotNetwork != network+"4" || address != "100.65.1.2:53" {
					t.Errorf("resolver dialed %s %s", gotNetwork, address)
				}
				return nil, errMobileUnavailable
			})
			if !resolver.PreferGo || !resolver.StrictErrors {
				t.Fatal("expected strict Go resolver")
			}
			if _, err := resolver.Dial(context.Background(), network, "192.0.2.99:53"); err != errMobileUnavailable {
				t.Fatalf("resolver dial got %v", err)
			}
			if network == "unix" && calls != 0 || network != "unix" && calls != 1 {
				t.Errorf("resolver dial calls = %d", calls)
			}
		})
	}
}

func TestMobileHTTPSDialsOnlyFirstPublicIPv4(t *testing.T) {
	addresses := []netip.Addr{
		netip.MustParseAddr("100.65.1.2"),
		netip.MustParseAddr("::ffff:1.1.1.1"),
		netip.MustParseAddr("8.8.8.8"),
		netip.MustParseAddr("1.1.1.1"),
	}
	lookup := func(_ context.Context, network, host string) ([]netip.Addr, error) {
		if network != "ip4" || host != "api.pushover.net." {
			t.Errorf("lookup = %s %q", network, host)
		}
		return addresses, nil
	}
	calls := 0
	dial := func(_ context.Context, network, address string) (net.Conn, error) {
		calls++
		if network != "tcp4" || address != "8.8.8.8:443" {
			t.Errorf("HTTPS dial = %s %q", network, address)
		}
		return nil, errors.New("simulated bind or connect error")
	}
	if _, err := dialMobileHTTPS(context.Background(), "tcp", "api.pushover.net:443", lookup, dial); err != errMobileUnavailable || calls != 1 {
		t.Fatalf("dial error = %v, calls = %d", err, calls)
	}
	addresses = addresses[:2]
	if _, err := dialMobileHTTPS(context.Background(), "tcp", "api.pushover.net:443", lookup, dial); err != errMobileUnavailable || calls != 1 {
		t.Fatalf("non-public answers gave error = %v, dial calls = %d", err, calls)
	}
}

func TestMobileHTTPSRefusesOtherDestinations(t *testing.T) {
	lookup := func(context.Context, string, string) ([]netip.Addr, error) {
		t.Fatal("unexpected lookup")
		return nil, errMobileUnavailable
	}
	for _, tc := range []struct{ network, address string }{
		{"tcp", "example.invalid:443"}, {"tcp", "api.pushover.net:80"}, {"udp", "api.pushover.net:443"},
	} {
		if _, err := dialMobileHTTPS(context.Background(), tc.network, tc.address, lookup, nil); err != errMobileUnavailable {
			t.Errorf("dial %s %s returned %v", tc.network, tc.address, err)
		}
	}
}

func TestMobileHTTPSRejectsSpecialUseIPv4(t *testing.T) {
	for _, address := range []string{
		"0.1.2.3", "10.1.2.3", "100.64.0.1", "127.0.0.1", "169.254.1.2", "172.16.2.3",
		"192.0.0.9", "192.0.2.1", "192.88.99.1", "192.168.1.1", "198.18.0.1", "198.51.100.1",
		"203.0.113.1", "224.1.2.3", "240.1.2.3", "255.255.255.255", "::ffff:8.8.8.8",
	} {
		if isPublicMobileIPv4(netip.MustParseAddr(address)) {
			t.Errorf("special-use address %s was accepted", address)
		}
	}
}
