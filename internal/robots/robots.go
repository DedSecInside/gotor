// Package robots parses robots.txt files and matches URLs against them, as
// described in RFC 9309.
package robots

import (
	"net/url"
	"strings"
)

// Rules are the robots.txt rules that apply to one crawler. The zero value
// allows everything.
type Rules struct {
	// Sitemaps are the sitemap locations in the file. They apply to every
	// crawler.
	Sitemaps []string
	rules    []rule
}

// maxSitemaps bounds the locations kept from one file.
const maxSitemaps = 50

type rule struct {
	allow    bool
	segments []string // the pattern split at each "*"
	anchored bool     // the pattern ended in "$"
	length   int      // the longest matching pattern wins
}

// Parse returns the rules for the crawler named agent. Rules for "*" apply
// only when no group names the agent.
func Parse(body, agent string) Rules {
	var named, wildcard []rule
	var sitemaps []string
	var foundNamed, inNamed, inWildcard, afterRule bool

	body = strings.TrimPrefix(body, "\uFEFF")
	for line := range strings.FieldsFuncSeq(body, func(r rune) bool { return r == '\n' || r == '\r' }) {
		line, _, _ = strings.Cut(line, "#")
		key, value, found := strings.Cut(line, ":")
		if !found {
			continue
		}
		value = strings.TrimSpace(value)

		switch key = strings.ToLower(strings.TrimSpace(key)); key {
		case "user-agent":
			// Consecutive user-agent lines share the rules that follow them.
			if afterRule {
				inNamed, inWildcard, afterRule = false, false, false
			}
			if value == "*" {
				inWildcard = true
			} else if strings.EqualFold(productToken(value), agent) {
				inNamed, foundNamed = true, true
			}
		case "sitemap":
			if value != "" && len(sitemaps) < maxSitemaps {
				// A copy does not keep the whole file in memory.
				sitemaps = append(sitemaps, strings.Clone(value))
			}
		case "allow", "disallow":
			afterRule = true
			if !inNamed && !inWildcard {
				continue
			}
			parsed, ok := parseRule(key == "allow", value)
			if !ok {
				continue
			}
			if inNamed {
				named = append(named, parsed)
			}
			if inWildcard {
				wildcard = append(wildcard, parsed)
			}
		}
	}
	if foundNamed {
		return Rules{Sitemaps: sitemaps, rules: named}
	}
	return Rules{Sitemaps: sitemaps, rules: wildcard}
}

// Size estimates the memory that the rules hold, in bytes. Many wildcards make
// this much larger than the file.
func (r Rules) Size() int {
	size := 0
	for _, rule := range r.rules {
		size += 64 + rule.length + 16*len(rule.segments)
	}
	for _, location := range r.Sitemaps {
		size += 16 + len(location)
	}
	return size
}

// Allowed reports whether the rules let the crawler fetch u.
func (r Rules) Allowed(u *url.URL) bool {
	if len(r.rules) == 0 {
		return true
	}
	path := u.EscapedPath()
	if path == "" {
		path = "/"
	}
	if path == "/robots.txt" {
		return true
	}
	if u.RawQuery != "" || u.ForceQuery {
		path += "?" + u.RawQuery
	}
	// "*" and "$" are only special in patterns.
	path = strings.NewReplacer("*", "%2A", "$", "%24").Replace(normalize(path))

	allowed, longest := true, -1
	for _, candidate := range r.rules {
		if candidate.length < longest || (candidate.length == longest && !candidate.allow) {
			continue
		}
		if candidate.matches(path) {
			allowed, longest = candidate.allow, candidate.length
		}
	}
	return allowed
}

// productToken drops a version such as the "/4.0" in "GoTor/4.0".
func productToken(agent string) string {
	end := strings.IndexFunc(agent, func(r rune) bool {
		return (r < 'a' || r > 'z') && (r < 'A' || r > 'Z') && r != '-' && r != '_'
	})
	if end < 0 {
		return agent
	}
	return agent[:end]
}

// parseRule returns false for a pattern that matches nothing, such as the
// empty "Disallow:" that allows a whole site.
func parseRule(allow bool, pattern string) (rule, bool) {
	if !strings.HasPrefix(pattern, "/") && !strings.HasPrefix(pattern, "*") {
		return rule{}, false
	}
	pattern = normalize(pattern)
	length := len(pattern)
	pattern, anchored := strings.CutSuffix(pattern, "$")
	pattern = strings.ReplaceAll(pattern, "$", "%24")
	return rule{
		allow:    allow,
		segments: strings.Split(pattern, "*"),
		anchored: anchored,
		length:   length,
	}, true
}

// matches finds each segment in order, which takes linear time even for
// patterns with many wildcards.
func (r rule) matches(path string) bool {
	rest, found := strings.CutPrefix(path, r.segments[0])
	if !found {
		return false
	}
	last := len(r.segments) - 1
	if last == 0 {
		return !r.anchored || rest == ""
	}
	for _, segment := range r.segments[1:last] {
		if _, rest, found = strings.Cut(rest, segment); !found {
			return false
		}
	}
	if r.anchored {
		return strings.HasSuffix(rest, r.segments[last])
	}
	return strings.Contains(rest, r.segments[last])
}

// normalize gives equivalent percent-encodings one spelling, so that "/%7Ea"
// matches "/~a" and "/é" matches "/%c3%a9".
func normalize(value string) string {
	const hex = "0123456789ABCDEF"
	var out strings.Builder
	out.Grow(len(value))
	for i := 0; i < len(value); i++ {
		char := value[i]
		escape := char <= ' ' || char >= 0x7f
		if char == '%' && i+2 < len(value) {
			high, low := unhex(value[i+1]), unhex(value[i+2])
			if high >= 0 && low >= 0 {
				char = byte(high<<4 | low)
				escape = !unreserved(char)
				i += 2
			}
		}
		if escape {
			out.WriteByte('%')
			out.WriteByte(hex[char>>4])
			out.WriteByte(hex[char&15])
		} else {
			out.WriteByte(char)
		}
	}
	return out.String()
}

func unhex(char byte) int {
	switch {
	case '0' <= char && char <= '9':
		return int(char - '0')
	case 'a' <= char && char <= 'f':
		return int(char-'a') + 10
	case 'A' <= char && char <= 'F':
		return int(char-'A') + 10
	}
	return -1
}

func unreserved(char byte) bool {
	return 'a' <= char && char <= 'z' || 'A' <= char && char <= 'Z' ||
		'0' <= char && char <= '9' || strings.IndexByte("-._~", char) >= 0
}
