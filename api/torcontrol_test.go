package api

import (
	"bufio"
	"encoding/hex"
	"errors"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
)

// fakeControlPort serves one control connection. reply gets each command and
// returns the raw reply lines to send; it returns nil to close the connection.
type fakeControlPort struct {
	port     int
	mu       sync.Mutex
	commands []string
}

func startFakeControlPort(t *testing.T, reply func(command string) []string) *fakeControlPort {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { listener.Close() })
	fake := &fakeControlPort{port: listener.Addr().(*net.TCPAddr).Port}
	go func() {
		connection, err := listener.Accept()
		if err != nil {
			return
		}
		defer connection.Close()
		reader := bufio.NewReader(connection)
		for {
			line, err := reader.ReadString('\n')
			if err != nil {
				return
			}
			command := strings.TrimRight(line, "\r\n")
			fake.mu.Lock()
			fake.commands = append(fake.commands, command)
			fake.mu.Unlock()
			lines := reply(command)
			if lines == nil {
				return
			}
			for _, replyLine := range lines {
				if _, err := connection.Write([]byte(replyLine + "\r\n")); err != nil {
					return
				}
			}
		}
	}()
	return fake
}

func (f *fakeControlPort) sent() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string{}, f.commands...)
}

func bootstrapReply(phase string) []string {
	return []string{"250-status/bootstrap-phase=" + phase, "250 OK"}
}

func TestParseBootstrapPhase(t *testing.T) {
	bootstrap, err := parseBootstrapPhase(`NOTICE BOOTSTRAP PROGRESS=100 TAG=done SUMMARY="Done"`)
	if err != nil || bootstrap.Progress != 100 || bootstrap.Tag != "done" || bootstrap.Summary != "Done" {
		t.Fatalf("unexpected result: %#v, %v", bootstrap, err)
	}
	bootstrap, err = parseBootstrapPhase(`WARN BOOTSTRAP PROGRESS=14 TAG=handshake SUMMARY="Handshaking with a relay" WARNING="Connection refused" RECOMMENDATION=warn`)
	if err != nil || bootstrap.Progress != 14 || bootstrap.Summary != "Handshaking with a relay" {
		t.Fatalf("unexpected result: %#v, %v", bootstrap, err)
	}
	for _, bad := range []string{"", "NOTICE CLIENT PROGRESS=5", "NOTICE BOOTSTRAP PROGRESS=abc", "NOTICE BOOTSTRAP PROGRESS=101", `NOTICE BOOTSTRAP PROGRESS=5 SUMMARY="unterminated`} {
		if _, err := parseBootstrapPhase(bad); err == nil {
			t.Fatalf("expected %q to be rejected", bad)
		}
	}
}

func TestControlEndpointsKeepOnlyLoopback(t *testing.T) {
	endpoints := controlEndpoints([]string{
		"9051",
		"127.0.0.1:9052 IsolateDestAddr",
		"[::1]:9053",
		"localhost:9054",
		"unix:/run/tor/control",
		`unix:"/run/tor/other control"`,
		"auto",
		"0",
		"192.0.2.10:9051",
		"tor.example:9051",
	})
	want := []controlEndpoint{
		{"tcp", "127.0.0.1:9051"},
		{"tcp", "127.0.0.1:9052"},
		{"tcp", "[::1]:9053"},
		{"tcp", "localhost:9054"},
		{"unix", "/run/tor/control"},
		{"unix", "/run/tor/other control"},
	}
	if len(endpoints) != len(want) {
		t.Fatalf("got %#v, want %#v", endpoints, want)
	}
	for index := range want {
		if endpoints[index] != want[index] {
			t.Fatalf("endpoint %d: got %#v, want %#v", index, endpoints[index], want[index])
		}
	}
}

func TestQueryTorBootstrapWithoutAuthentication(t *testing.T) {
	fake := startFakeControlPort(t, func(command string) []string {
		switch {
		case command == "PROTOCOLINFO 1":
			return []string{"250-PROTOCOLINFO 1", "250-AUTH METHODS=NULL", `250-VERSION Tor="0.4.9.11"`, "250 OK"}
		case command == "AUTHENTICATE":
			return []string{"250 OK"}
		case command == "GETINFO status/bootstrap-phase":
			return bootstrapReply(`NOTICE BOOTSTRAP PROGRESS=100 TAG=done SUMMARY="Done"`)
		case command == "QUIT":
			return []string{"250 closing connection"}
		}
		return []string{"510 Unrecognized command"}
	})

	bootstrap, err := queryTorBootstrap([]string{strconv.Itoa(fake.port)})
	if err != nil || bootstrap.Progress != 100 {
		t.Fatalf("unexpected result: %#v, %v", bootstrap, err)
	}
}

func writeCookie(t *testing.T, size int) (string, []byte) {
	t.Helper()
	cookie := make([]byte, size)
	for index := range cookie {
		cookie[index] = byte(index + 1)
	}
	path := filepath.Join(t.TempDir(), "control_auth_cookie")
	if err := os.WriteFile(path, cookie, 0o600); err != nil {
		t.Fatal(err)
	}
	return path, cookie
}

// safeCookieControlPort acts like Tor's SAFECOOKIE exchange. With
// honest=false it answers the challenge without knowing the cookie.
func safeCookieControlPort(t *testing.T, cookiePath string, cookie []byte, honest bool) *fakeControlPort {
	serverNonce := make([]byte, 32)
	for index := range serverNonce {
		serverNonce[index] = byte(200 - index)
	}
	var expectedClientHash string
	return startFakeControlPort(t, func(command string) []string {
		switch {
		case command == "PROTOCOLINFO 1":
			return []string{"250-PROTOCOLINFO 1", `250-AUTH METHODS=COOKIE,SAFECOOKIE COOKIEFILE="` + cookiePath + `"`, "250 OK"}
		case strings.HasPrefix(command, "AUTHCHALLENGE SAFECOOKIE "):
			clientNonce, err := hex.DecodeString(strings.TrimPrefix(command, "AUTHCHALLENGE SAFECOOKIE "))
			if err != nil {
				return []string{"513 Invalid nonce"}
			}
			message := append(append(append([]byte{}, cookie...), clientNonce...), serverNonce...)
			serverHash := safeCookieHash(safeCookieServerKey, message)
			if !honest {
				serverHash = make([]byte, 32)
			}
			expectedClientHash = hex.EncodeToString(safeCookieHash(safeCookieClientKey, message))
			return []string{"250 AUTHCHALLENGE SERVERHASH=" + hex.EncodeToString(serverHash) + " SERVERNONCE=" + hex.EncodeToString(serverNonce)}
		case strings.HasPrefix(command, "AUTHENTICATE "):
			if strings.TrimPrefix(command, "AUTHENTICATE ") != expectedClientHash {
				return []string{"515 Authentication failed"}
			}
			return []string{"250 OK"}
		case command == "GETINFO status/bootstrap-phase":
			return bootstrapReply(`WARN BOOTSTRAP PROGRESS=14 TAG=handshake SUMMARY="Handshaking with a relay"`)
		case command == "QUIT":
			return []string{"250 closing connection"}
		}
		return []string{"510 Unrecognized command"}
	})
}

func TestQueryTorBootstrapWithSafeCookie(t *testing.T) {
	cookiePath, cookie := writeCookie(t, torCookieLength)
	fake := safeCookieControlPort(t, cookiePath, cookie, true)

	bootstrap, err := queryTorBootstrap([]string{strconv.Itoa(fake.port)})
	if err != nil || bootstrap.Progress != 14 || bootstrap.Tag != "handshake" {
		t.Fatalf("unexpected result: %#v, %v", bootstrap, err)
	}
	for _, command := range fake.sent() {
		if strings.Contains(command, hex.EncodeToString(cookie)) {
			t.Fatalf("the cookie itself was sent: %q", command)
		}
	}
}

func TestQueryTorBootstrapRejectsControlPortThatFailsChallenge(t *testing.T) {
	cookiePath, cookie := writeCookie(t, torCookieLength)
	fake := safeCookieControlPort(t, cookiePath, cookie, false)

	_, err := queryTorBootstrap([]string{strconv.Itoa(fake.port)})
	if !errors.Is(err, errControlServerProof) {
		t.Fatalf("expected the server proof to fail, got %v", err)
	}
	for _, command := range fake.sent() {
		if strings.HasPrefix(command, "AUTHENTICATE") {
			t.Fatalf("GoTor answered a control port that failed the challenge: %q", command)
		}
	}
}

func TestQueryTorBootstrapRefusesCookieFileOfWrongSize(t *testing.T) {
	cookiePath, cookie := writeCookie(t, 64)
	fake := safeCookieControlPort(t, cookiePath, cookie, true)

	_, err := queryTorBootstrap([]string{strconv.Itoa(fake.port)})
	if !errors.Is(err, errControlCookieRead) {
		t.Fatalf("expected the cookie file to be refused, got %v", err)
	}
	for _, command := range fake.sent() {
		if strings.HasPrefix(command, "AUTH") && command != "PROTOCOLINFO 1" {
			t.Fatalf("unexpected authentication attempt: %q", command)
		}
	}
}

func TestQueryTorBootstrapNeedsCookieAuthentication(t *testing.T) {
	fake := startFakeControlPort(t, func(command string) []string {
		if command == "PROTOCOLINFO 1" {
			return []string{"250-PROTOCOLINFO 1", "250-AUTH METHODS=HASHEDPASSWORD", "250 OK"}
		}
		return []string{"510 Unrecognized command"}
	})

	_, err := queryTorBootstrap([]string{strconv.Itoa(fake.port)})
	if !errors.Is(err, errControlNeedsCookie) {
		t.Fatalf("expected a cookie-authentication error, got %v", err)
	}
}

func TestQueryTorBootstrapWithoutControlPort(t *testing.T) {
	if _, err := queryTorBootstrap(nil); !errors.Is(err, errNoControlPort) {
		t.Fatalf("expected errNoControlPort, got %v", err)
	}
	if _, err := queryTorBootstrap([]string{"192.0.2.10:9051"}); !errors.Is(err, errNoControlPort) {
		t.Fatalf("expected a non-loopback control port to be ignored, got %v", err)
	}
}

func TestInspectTorReportsBootstrapProgress(t *testing.T) {
	socks, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer socks.Close()
	socksPort := socks.Addr().(*net.TCPAddr).Port

	cookiePath, cookie := writeCookie(t, torCookieLength)
	control := safeCookieControlPort(t, cookiePath, cookie, true)

	configPath := filepath.Join(t.TempDir(), "torrc")
	config := "SocksPort " + strconv.Itoa(socksPort) + "\nControlPort " + strconv.Itoa(control.port) + "\nCookieAuthentication 1\n"
	if err := os.WriteFile(configPath, []byte(config), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("TORRC_PATH", configPath)

	status := inspectTor("127.0.0.1", socksPort)
	if !status.Reachable || status.Bootstrap == nil || status.Bootstrap.Progress != 14 || status.BootstrapError != "" {
		t.Fatalf("unexpected status: %#v (bootstrap %#v)", status, status.Bootstrap)
	}
}

func TestInspectTorExplainsUnknownBootstrap(t *testing.T) {
	socks, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer socks.Close()
	socksPort := socks.Addr().(*net.TCPAddr).Port

	configPath := filepath.Join(t.TempDir(), "torrc")
	if err := os.WriteFile(configPath, []byte("SocksPort "+strconv.Itoa(socksPort)+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("TORRC_PATH", configPath)

	status := inspectTor("127.0.0.1", socksPort)
	if !status.Reachable || status.Bootstrap != nil || status.BootstrapError != errNoControlPort.Error() {
		t.Fatalf("unexpected status: %#v", status)
	}
}
