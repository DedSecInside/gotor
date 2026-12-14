package api

import (
	"bufio"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"strconv"
	"strings"
	"time"
)

// TorBootstrap is Tor's own report of how far it has got connecting to the
// Tor network, read from the control port's status/bootstrap-phase.
type TorBootstrap struct {
	Progress int    `json:"progress"`
	Tag      string `json:"tag,omitempty"`
	Summary  string `json:"summary,omitempty"`
}

const (
	torControlTimeout   = 2 * time.Second
	torControlReadLimit = 64 << 10
	torCookieLength     = 32

	safeCookieServerKey = "Tor safe cookie authentication server-to-controller hash"
	safeCookieClientKey = "Tor safe cookie authentication controller-to-server hash"
)

var (
	errNoControlPort      = errors.New("No loopback control port is configured in torrc.")
	errControlUnreachable = errors.New("Tor's control port did not respond.")
	errControlProtocol    = errors.New("Tor's control port sent an unexpected reply.")
	errControlNeedsCookie = errors.New("Tor's control port needs CookieAuthentication 1 for GoTor to read connection progress.")
	errControlCookieRead  = errors.New("GoTor could not read Tor's control auth cookie. Check that this user can read it.")
	errControlAuthFailed  = errors.New("Tor's control port rejected authentication.")
	errControlServerProof = errors.New("Tor's control port failed the cookie challenge, so GoTor stopped talking to it.")
)

type controlEndpoint struct {
	network string
	address string
}

// controlEndpoints turns torrc ControlPort values into dialable addresses,
// keeping only loopback TCP ports and Unix sockets.
func controlEndpoints(values []string) []controlEndpoint {
	endpoints := []controlEndpoint{}
	for _, value := range values {
		fields, err := splitControlTokens(strings.TrimSpace(value))
		if err != nil || len(fields) == 0 {
			continue
		}
		target := fields[0]
		if strings.HasPrefix(target, "unix:") {
			if path := strings.TrimPrefix(target, "unix:"); path != "" {
				endpoints = append(endpoints, controlEndpoint{"unix", path})
			}
			continue
		}
		if strings.EqualFold(target, "auto") {
			continue
		}
		host, portText := "127.0.0.1", target
		if splitHost, splitPort, err := net.SplitHostPort(target); err == nil {
			host, portText = splitHost, splitPort
		}
		port, err := strconv.Atoi(portText)
		if err != nil || port < 1 || port > 65535 || !isLoopbackHost(host) {
			continue
		}
		endpoints = append(endpoints, controlEndpoint{"tcp", net.JoinHostPort(host, portText)})
	}
	return endpoints
}

func isLoopbackHost(host string) bool {
	if strings.EqualFold(host, "localhost") {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

// queryTorBootstrap asks each configured control port for Tor's bootstrap
// progress. It returns the first answer, or why none could be read.
func queryTorBootstrap(controlPorts []string) (*TorBootstrap, error) {
	endpoints := controlEndpoints(controlPorts)
	if len(endpoints) == 0 {
		return nil, errNoControlPort
	}
	var lastErr error
	for _, endpoint := range endpoints {
		bootstrap, err := bootstrapFromControlPort(endpoint)
		if err == nil {
			return bootstrap, nil
		}
		lastErr = err
	}
	return nil, lastErr
}

func bootstrapFromControlPort(endpoint controlEndpoint) (*TorBootstrap, error) {
	connection, err := net.DialTimeout(endpoint.network, endpoint.address, torControlTimeout)
	if err != nil {
		return nil, errControlUnreachable
	}
	defer connection.Close()
	_ = connection.SetDeadline(time.Now().Add(torControlTimeout))

	control := &controlConn{
		writer: connection,
		reader: bufio.NewReader(io.LimitReader(connection, torControlReadLimit)),
	}
	if err := control.authenticate(); err != nil {
		return nil, err
	}
	lines, err := control.command("GETINFO status/bootstrap-phase")
	if err != nil {
		return nil, err
	}
	for _, line := range lines {
		if value, ok := strings.CutPrefix(line, "status/bootstrap-phase="); ok {
			bootstrap, parseErr := parseBootstrapPhase(value)
			if parseErr == nil {
				_, _ = control.command("QUIT")
			}
			return bootstrap, parseErr
		}
	}
	return nil, errControlProtocol
}

// parseBootstrapPhase reads a bootstrap status event such as
// `NOTICE BOOTSTRAP PROGRESS=100 TAG=done SUMMARY="Done"`.
func parseBootstrapPhase(value string) (*TorBootstrap, error) {
	tokens, err := splitControlTokens(value)
	if err != nil || len(tokens) < 2 || tokens[1] != "BOOTSTRAP" {
		return nil, errControlProtocol
	}
	arguments := controlArguments(tokens[2:])
	progress, err := strconv.Atoi(arguments["PROGRESS"])
	if err != nil || progress < 0 || progress > 100 {
		return nil, errControlProtocol
	}
	return &TorBootstrap{Progress: progress, Tag: arguments["TAG"], Summary: arguments["SUMMARY"]}, nil
}

type controlConn struct {
	writer io.Writer
	reader *bufio.Reader
}

func (c *controlConn) authenticate() error {
	lines, err := c.command("PROTOCOLINFO 1")
	if err != nil {
		return err
	}
	methods := map[string]bool{}
	cookieFile := ""
	for _, line := range lines {
		rest, ok := strings.CutPrefix(line, "AUTH ")
		if !ok {
			continue
		}
		tokens, err := splitControlTokens(rest)
		if err != nil {
			return errControlProtocol
		}
		arguments := controlArguments(tokens)
		for _, method := range strings.Split(arguments["METHODS"], ",") {
			methods[strings.ToUpper(method)] = true
		}
		cookieFile = arguments["COOKIEFILE"]
	}

	switch {
	case methods["NULL"]:
		if _, err := c.command("AUTHENTICATE"); err != nil {
			return errControlAuthFailed
		}
		return nil
	case methods["SAFECOOKIE"] && cookieFile != "":
		return c.safeCookie(cookieFile)
	default:
		return errControlNeedsCookie
	}
}

// safeCookie runs Tor's SAFECOOKIE challenge. The cookie itself is never sent,
// and GoTor answers only after the control port proves it knows the cookie.
func (c *controlConn) safeCookie(cookieFile string) error {
	cookie, err := readTorCookie(cookieFile)
	if err != nil {
		return err
	}
	clientNonce := make([]byte, 32)
	if _, err := rand.Read(clientNonce); err != nil {
		return errControlAuthFailed
	}
	lines, err := c.command("AUTHCHALLENGE SAFECOOKIE " + hex.EncodeToString(clientNonce))
	if err != nil || len(lines) == 0 {
		return errControlAuthFailed
	}
	rest, ok := strings.CutPrefix(lines[0], "AUTHCHALLENGE ")
	if !ok {
		return errControlProtocol
	}
	tokens, err := splitControlTokens(rest)
	if err != nil {
		return errControlProtocol
	}
	arguments := controlArguments(tokens)
	serverHash, hashErr := hex.DecodeString(arguments["SERVERHASH"])
	serverNonce, nonceErr := hex.DecodeString(arguments["SERVERNONCE"])
	if hashErr != nil || nonceErr != nil || len(serverHash) != sha256.Size || len(serverNonce) != 32 {
		return errControlProtocol
	}

	message := append(append(append([]byte{}, cookie...), clientNonce...), serverNonce...)
	if !hmac.Equal(serverHash, safeCookieHash(safeCookieServerKey, message)) {
		return errControlServerProof
	}
	if _, err := c.command("AUTHENTICATE " + hex.EncodeToString(safeCookieHash(safeCookieClientKey, message))); err != nil {
		return errControlAuthFailed
	}
	return nil
}

func safeCookieHash(key string, message []byte) []byte {
	mac := hmac.New(sha256.New, []byte(key))
	mac.Write(message)
	return mac.Sum(nil)
}

// readTorCookie reads the auth cookie, which Tor always writes as exactly 32
// bytes. Anything else is refused, so a control port can't point GoTor at an
// arbitrary file.
func readTorCookie(path string) ([]byte, error) {
	info, err := os.Stat(path)
	if err != nil || !info.Mode().IsRegular() || info.Size() != torCookieLength {
		return nil, errControlCookieRead
	}
	file, err := os.Open(path)
	if err != nil {
		return nil, errControlCookieRead
	}
	defer file.Close()
	cookie := make([]byte, torCookieLength)
	if _, err := io.ReadFull(file, cookie); err != nil {
		return nil, errControlCookieRead
	}
	return cookie, nil
}

// command sends one control-protocol command and returns the reply's lines
// without their status codes. Any status other than 250 is an error.
func (c *controlConn) command(line string) ([]string, error) {
	if _, err := fmt.Fprintf(c.writer, "%s\r\n", line); err != nil {
		return nil, errControlUnreachable
	}
	lines := []string{}
	for {
		raw, err := c.reader.ReadString('\n')
		if err != nil {
			return nil, errControlUnreachable
		}
		raw = strings.TrimRight(raw, "\r\n")
		if len(raw) < 4 {
			return nil, errControlProtocol
		}
		code, separator, text := raw[:3], raw[3], raw[4:]
		if code != "250" {
			return nil, fmt.Errorf("Tor's control port refused %q (status %s).", strings.Fields(line)[0], code)
		}
		switch separator {
		case ' ':
			if text != "OK" {
				lines = append(lines, text)
			}
			return lines, nil
		case '-':
			lines = append(lines, text)
		case '+':
			lines = append(lines, text)
			for {
				data, err := c.reader.ReadString('\n')
				if err != nil {
					return nil, errControlUnreachable
				}
				if strings.TrimRight(data, "\r\n") == "." {
					break
				}
			}
		default:
			return nil, errControlProtocol
		}
	}
}

// splitControlTokens splits a control-protocol line on spaces, keeping
// quoted strings (with backslash escapes) together and unquoted.
func splitControlTokens(text string) ([]string, error) {
	tokens := []string{}
	var current strings.Builder
	inQuotes, escaped, hasToken := false, false, false
	for _, r := range text {
		switch {
		case escaped:
			current.WriteRune(r)
			escaped = false
		case inQuotes && r == '\\':
			escaped = true
		case r == '"':
			inQuotes = !inQuotes
			hasToken = true
		case r == ' ' && !inQuotes:
			if hasToken {
				tokens = append(tokens, current.String())
				current.Reset()
				hasToken = false
			}
		default:
			current.WriteRune(r)
			hasToken = true
		}
	}
	if inQuotes || escaped {
		return nil, errControlProtocol
	}
	if hasToken {
		tokens = append(tokens, current.String())
	}
	return tokens, nil
}

func controlArguments(tokens []string) map[string]string {
	arguments := map[string]string{}
	for _, token := range tokens {
		if key, value, ok := strings.Cut(token, "="); ok {
			arguments[strings.ToUpper(key)] = value
		}
	}
	return arguments
}
