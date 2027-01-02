package netx

import (
	"bufio"
	"context"
	"encoding/binary"
	"errors"
	"io"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"strings"
	"testing"
	"time"
)

func TestDestinationPolicy(t *testing.T) {
	for _, tor := range []bool{false, true} {
		policy := DestinationPolicy{UseTor: tor}
		for _, host := range strings.Fields("127.0.0.1 10.0.0.1 172.16.0.1 192.168.0.1 169.254.1.1 0.0.0.0 224.0.0.1 [::ffff:127.0.0.1] [::1] [fc00::1] [fe80::1] [::] [ff02::1] 100.64.0.1") {
			u := &url.URL{Scheme: "https", Host: host}
			if policy.CheckURL(u) == nil {
				t.Errorf("allowed %s (Tor %t)", host, tor)
			}
			if err := (DestinationPolicy{UseTor: tor, AllowPrivate: true}).CheckURL(u); err != nil {
				t.Error(err)
			}
		}
	}
}

func TestCheckedDial(t *testing.T) {
	for _, tc := range []struct {
		name, host string
		tor        bool
		ips        []netip.Addr
		want       string
	}{
		{"mixed", "example.org", false, []netip.Addr{netip.MustParseAddr("8.8.8.8"), netip.MustParseAddr("::1")}, ""},
		{"pinned", "example.org", false, []netip.Addr{netip.MustParseAddr("2606:4700:4700::1111")}, "[2606:4700:4700::1111]:443"},
		{"onion proxy", "fixture.onion", true, nil, "fixture.onion:443"},
		{"onion direct", "fixture.onion", false, nil, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			calls := 0
			resolve := func(context.Context, string, string) ([]netip.Addr, error) { calls++; return tc.ips, nil }
			got := ""
			dial := func(_ context.Context, _, addr string) (net.Conn, error) {
				got = addr
				return nil, errors.New("fixture stops before connecting")
			}
			_, err := (DestinationPolicy{UseTor: tc.tor}).dial(resolve, dial)(context.Background(), "tcp", tc.host+":443")
			if err == nil || got != tc.want || (tc.ips == nil && calls != 0) || (tc.ips != nil && calls != 1) {
				t.Fatalf("connect=%q lookups=%d err=%v", got, calls, err)
			}
		})
	}
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestRedirectsCheckedAtEveryHop(t *testing.T) {
	client, err := NewHTTPClient(ClientOpts{})
	if err != nil {
		t.Fatal(err)
	}
	hops := 0
	client.Transport = roundTripFunc(func(r *http.Request) (*http.Response, error) {
		hops++
		next := "https://second.example/"
		if hops == 2 {
			next = "http://127.0.0.1/"
		}
		if hops > 2 {
			t.Fatalf("unexpected request to %s", r.URL)
		}
		return &http.Response{StatusCode: 302, Header: http.Header{"Location": {next}}, Body: http.NoBody, Request: r}, nil
	})
	if _, err := client.Get("https://first.example/"); err == nil || hops != 2 {
		t.Fatalf("hops=%d err=%v", hops, err)
	}
}

// Exercise the real SOCKS transport with a local fixture. The proxy receives
// the onion hostname and serves the HTTP response on the established tunnel.
func TestOnionRequestUsesProxyResolution(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	done := make(chan error, 1)
	go func() { done <- serveSOCKSFixture(ln) }()
	client, err := NewHTTPClient(ClientOpts{UseTor: true, SocksHost: "127.0.0.1", SocksPort: ln.Addr().(*net.TCPAddr).Port, ReqTimeout: 3 * time.Second})
	if err != nil {
		t.Fatal(err)
	}
	defer client.CloseIdleConnections()
	response, err := client.Get("http://fixture.onion/")
	if err != nil {
		t.Fatal(err)
	}
	response.Body.Close()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if response.StatusCode != 204 {
		t.Fatalf("response status %d", response.StatusCode)
	}
}

func serveSOCKSFixture(ln net.Listener) error {
	conn, err := ln.Accept()
	if err != nil {
		return err
	}
	defer conn.Close()
	if err := conn.SetDeadline(time.Now().Add(3 * time.Second)); err != nil {
		return err
	}
	reader := bufio.NewReader(conn)
	// Go's SOCKS dialer offers one method, anonymous authentication.
	var greeting [3]byte
	if _, err := io.ReadFull(reader, greeting[:]); err != nil {
		return err
	}
	if greeting != [3]byte{5, 1, 0} {
		return errors.New("unexpected SOCKS greeting")
	}
	if _, err := conn.Write([]byte{5, 0}); err != nil {
		return err
	}
	var header [5]byte
	if _, err := io.ReadFull(reader, header[:]); err != nil {
		return err
	}
	if header[0] != 5 || header[1] != 1 || header[3] != 3 {
		return errors.New("expected SOCKS hostname connect")
	}
	address := make([]byte, int(header[4])+2)
	if _, err := io.ReadFull(reader, address); err != nil {
		return err
	}
	if string(address[:len(address)-2]) != "fixture.onion" || binary.BigEndian.Uint16(address[len(address)-2:]) != 80 {
		return errors.New("unexpected SOCKS destination")
	}
	if _, err := conn.Write([]byte{5, 0, 0, 1, 127, 0, 0, 1, 0, 80}); err != nil {
		return err
	}
	req, err := http.ReadRequest(reader)
	if err != nil {
		return err
	}
	req.Body.Close()
	_, err = io.WriteString(conn, "HTTP/1.1 204 No Content\r\nConnection: close\r\n\r\n")
	return err
}
