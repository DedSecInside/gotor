package netx

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"net/url"
	"strings"
)

// DestinationPolicy applies to destination addresses, independently of the trusted proxy.
type DestinationPolicy struct {
	AllowPrivate bool
	UseTor       bool
}

// These special-purpose ranges can appear globally unicast to netip.
var globalIPv6 = netip.MustParsePrefix("2000::/3")

var specialNetworks = func() []netip.Prefix {
	var ranges []netip.Prefix
	for _, block := range strings.Fields("0.0.0.0/8 100.64.0.0/10 192.0.0.0/24 192.0.2.0/24 192.88.99.0/24 198.18.0.0/15 198.51.100.0/24 203.0.113.0/24 240.0.0.0/4 2001::/23 2001:db8::/32 2002::/16 3fff::/20") {
		ranges = append(ranges, netip.MustParsePrefix(block))
	}
	return ranges
}()

func (p DestinationPolicy) checkIP(ip netip.Addr) error {
	if p.AllowPrivate {
		return nil
	}
	ip = ip.Unmap()
	if !ip.IsGlobalUnicast() || ip.IsPrivate() || ip.Zone() != "" || (ip.Is6() && !globalIPv6.Contains(ip)) {
		return errors.New("non-public destination address")
	}
	for _, prefix := range specialNetworks {
		if prefix.Contains(ip) {
			return errors.New("special-purpose destination address")
		}
	}
	return nil
}

func (p DestinationPolicy) checkHost(host string) error {
	host = strings.TrimSuffix(strings.ToLower(host), ".")
	if host == "" {
		return errors.New("missing destination host")
	}
	if ip, err := netip.ParseAddr(host); err == nil {
		return p.checkIP(ip)
	}
	if strings.HasSuffix(host, ".onion") && !p.UseTor {
		return errors.New("onion destinations require Tor")
	}
	if p.AllowPrivate {
		return nil
	}
	// Refuse local names and ambiguous legacy numeric addresses before proxy-side resolution.
	last := host[strings.LastIndex(host, ".")+1:]
	if !strings.Contains(host, ".") || last == "localhost" || last == "local" || strings.HasPrefix(last, "0x") || strings.Trim(last, "0123456789") == "" {
		return errors.New("non-public destination hostname")
	}
	return nil
}

func (p DestinationPolicy) CheckURL(u *url.URL) error {
	if u.Scheme != "http" && u.Scheme != "https" {
		return errors.New("destination requires HTTP or HTTPS")
	}
	return p.checkHost(u.Hostname())
}

type resolveIP func(context.Context, string, string) ([]netip.Addr, error)
type dialContext func(context.Context, string, string) (net.Conn, error)

func (p DestinationPolicy) dial(resolve resolveIP, connect dialContext) dialContext {
	return func(ctx context.Context, network, address string) (net.Conn, error) {
		host, port, err := net.SplitHostPort(address)
		if err != nil {
			return nil, err
		}
		if err = p.checkHost(host); err != nil {
			return nil, err
		}
		if p.UseTor || p.AllowPrivate {
			return connect(ctx, network, address)
		}
		ips, err := resolve(ctx, "ip", host)
		if err != nil {
			return nil, err
		}
		for _, ip := range ips {
			if err = p.checkIP(ip); err != nil {
				return nil, err
			}
		}
		err = fmt.Errorf("no addresses for %s", host)
		for _, ip := range ips {
			var conn net.Conn
			conn, err = connect(ctx, network, net.JoinHostPort(ip.String(), port))
			if err == nil {
				return conn, nil
			}
			if ctx.Err() != nil {
				return nil, ctx.Err()
			}
		}
		return nil, err
	}
}
