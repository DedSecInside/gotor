package robots

import (
	"net/url"
	"strings"
	"testing"
)

func TestAllowed(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name, body, path string
		want             bool
	}{
		{"empty file", "", "/a", true},
		{"HTML instead of rules", "<html><body>Not found: sorry</body></html>", "/a", true},
		{"disallow all", "User-agent: *\nDisallow: /", "/a", false},
		{"robots.txt itself", "User-agent: *\nDisallow: /", "/robots.txt", true},
		{"empty disallow", "User-agent: *\nDisallow:", "/a", true},
		{"prefix", "User-agent: *\nDisallow: /private", "/private/page", false},
		{"outside prefix", "User-agent: *\nDisallow: /private", "/public", true},
		{"paths are case-sensitive", "User-agent: *\nDisallow: /Private", "/private", true},
		{"missing path means root", "User-agent: *\nDisallow: /$", "", false},
		{"comments, spacing and key case", "USER-AGENT : * # all\n  disallow:  /a # secret\n", "/a", false},
		{"byte order mark and CRLF", "\uFEFFUser-agent: *\r\nDisallow: /a\r\n", "/a", false},

		{"own group replaces wildcard", "User-agent: *\nDisallow: /\n\nUser-agent: GoTor/4.0\nDisallow: /a", "/b", true},
		{"own group applies", "User-agent: GOTOR\nDisallow: /a\n\nUser-agent: *\nAllow: /", "/a", false},
		{"own group allowing all", "User-agent: *\nDisallow: /\nUser-agent: gotor\nDisallow:", "/a", true},
		{"other crawler", "User-agent: gotorbot\nDisallow: /", "/a", true},
		{"shared group", "User-agent: other\nUser-agent: gotor\nDisallow: /a", "/a", false},
		{"repeated groups merge", "User-agent: gotor\nDisallow: /a\nUser-agent: x\nDisallow: /\nUser-agent: gotor\nDisallow: /b", "/b", false},
		{"sitemap does not end a group", "User-agent: gotor\nSitemap: https://example.com/s.xml\nDisallow: /a", "/a", false},
		{"rule before any group", "Disallow: /", "/a", true},

		{"longest match allows", "User-agent: *\nDisallow: /a\nAllow: /a/b", "/a/b/c", true},
		{"longest match disallows", "User-agent: *\nAllow: /a\nDisallow: /a/b", "/a/b/c", false},
		{"allow wins a tie", "User-agent: *\nDisallow: /a\nAllow: /a", "/a", true},

		{"wildcard", "User-agent: *\nDisallow: /*/edit", "/wiki/page/edit", false},
		{"wildcard segments stay in order", "User-agent: *\nDisallow: /*b*a", "/ab", true},
		{"leading wildcard", "User-agent: *\nDisallow: *.pdf", "/files/a.pdf", false},
		{"end anchor", "User-agent: *\nDisallow: /*.pdf$", "/a.pdf", false},
		{"end anchor with more path", "User-agent: *\nDisallow: /*.pdf$", "/a.pdf?x=1", true},
		{"end anchor uses the last match", "User-agent: *\nDisallow: /*.pdf$", "/a.pdf.pdf", false},
		{"query", "User-agent: *\nDisallow: /*?sort=", "/list?sort=asc", false},

		{"encoded unreserved character", "User-agent: *\nDisallow: /%7Ejoe", "/~joe", false},
		{"raw and encoded UTF-8", "User-agent: *\nDisallow: /é", "/%c3%a9", false},
		{"encoded slash is not a slash", "User-agent: *\nDisallow: /a/b", "/a%2fb", true},
		{"literal star", "User-agent: *\nDisallow: /%2A", "/*", false},
		{"literal dollar", "User-agent: *\nDisallow: /a$b", "/a$b", false},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			target, err := url.Parse("https://example.com" + test.path)
			if err != nil {
				t.Fatal(err)
			}
			if got := Parse(test.body, "gotor").Allowed(target); got != test.want {
				t.Errorf("Allowed(%q) = %v, want %v", test.path, got, test.want)
			}
		})
	}
}

func FuzzParse(f *testing.F) {
	f.Add("User-agent: *\nDisallow: /*a*b$", "/a%2")
	f.Add("User-agent: gotor\nAllow: %", "?")
	f.Fuzz(func(_ *testing.T, body, path string) {
		Parse(body, "gotor").Allowed(&url.URL{Path: path, RawQuery: path})
	})
}

func BenchmarkManyWildcards(b *testing.B) {
	rules := Parse("User-agent: *\nDisallow: /"+strings.Repeat("*a", 200_000)+"b$", "gotor")
	target := &url.URL{Path: "/" + strings.Repeat("a", 8000)}
	for b.Loop() {
		rules.Allowed(target)
	}
}
