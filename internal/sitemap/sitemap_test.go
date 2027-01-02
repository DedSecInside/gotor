package sitemap

import (
	"bytes"
	"compress/gzip"
	"errors"
	"slices"
	"strings"
	"testing"
)

const pages = `<?xml version="1.0" encoding="UTF-8"?>
<urlset xmlns="http://www.sitemaps.org/schemas/sitemap/0.9" xmlns:image="http://www.google.com/schemas/sitemap-image/1.1">
  <url><loc> https://example.com/a </loc><lastmod>2026-01-01</lastmod>
    <image:image><image:loc>https://example.com/a.png</image:loc></image:image></url>
  <url><loc><![CDATA[https://example.com/b?x=1&y=2]]></loc></url>
  <url><loc>https://example.com/c?x=1&amp;y=2</loc></url>
  <url><loc>https://example.com/d?x=1&y=2</loc></url>
  <url><loc></loc></url>
</urlset>`

var pageLocations = []string{
	"https://example.com/a", "https://example.com/b?x=1&y=2",
	"https://example.com/c?x=1&y=2", "https://example.com/d?x=1&y=2",
}

func compress(t *testing.T, text string) string {
	t.Helper()
	var out bytes.Buffer
	writer := gzip.NewWriter(&out)
	if _, err := writer.Write([]byte(text)); err != nil {
		t.Fatal(err)
	}
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	return out.String()
}

func read(body string, limit int64) (locations []string, index bool, err error) {
	err = Read(strings.NewReader(body), limit, func(location string, isIndex bool) bool {
		locations = append(locations, location)
		index = isIndex
		return true
	})
	return locations, index, err
}

func TestRead(t *testing.T) {
	t.Parallel()
	const index = `<sitemapindex><sitemap><loc>https://example.com/1.xml</loc></sitemap></sitemapindex>`
	tests := []struct {
		name, body string
		want       []string
		index      bool
	}{
		{"pages", pages, pageLocations, false},
		{"gzip", compress(t, pages), pageLocations, false},
		{"byte order mark", "\uFEFF" + index, []string{"https://example.com/1.xml"}, true},
		{"index", index, []string{"https://example.com/1.xml"}, true},
		{"legacy encoding", "<?xml version=\"1.0\" encoding=\"windows-1251\"?><urlset><url><loc>https://example.com/\xcf</loc></url></urlset>", []string{"https://example.com/П"}, false},
		{"empty", "<urlset></urlset>", nil, false},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			locations, index, err := read(test.body, 1<<20)
			if err != nil {
				t.Fatal(err)
			}
			if !slices.Equal(locations, test.want) || index != test.index {
				t.Errorf("got %q, index %v", locations, index)
			}
		})
	}
}

func TestReadStopsWhenAsked(t *testing.T) {
	t.Parallel()
	count := 0
	err := Read(strings.NewReader(pages), 1<<20, func(string, bool) bool {
		count++
		return count < 2
	})
	if err != nil || count != 2 {
		t.Fatalf("count=%d err=%v", count, err)
	}
}

func TestReadRejectsOtherDocuments(t *testing.T) {
	t.Parallel()
	for _, body := range []string{"", "plain text", "<!doctype html><html><loc>x</loc></html>"} {
		if locations, _, err := read(body, 1<<20); !errors.Is(err, ErrNotSitemap) || locations != nil {
			t.Errorf("%q: got %q, %v", body, locations, err)
		}
	}
}

func TestReadLimits(t *testing.T) {
	t.Parallel()
	if _, _, err := read(pages, int64(len(pages))); err != nil {
		t.Errorf("file of exactly the limit: %v", err)
	}
	locations, _, err := read(pages, int64(len(pages)-20))
	if !errors.Is(err, ErrTooLarge) || len(locations) != len(pageLocations) {
		t.Errorf("long file: got %q, %v", locations, err)
	}
	bomb := compress(t, "<urlset>"+strings.Repeat(" ", 1<<20)+"</urlset>")
	if _, _, err := read(bomb, 64<<10); !errors.Is(err, ErrTooLarge) {
		t.Errorf("compressed file: %v", err)
	}
	if _, _, err := read("<urlset>"+strings.Repeat("<a>", 1000), 1<<20); err == nil || errors.Is(err, ErrTooLarge) {
		t.Errorf("nested file: %v", err)
	}
}

func FuzzRead(f *testing.F) {
	f.Add([]byte(pages))
	f.Add([]byte("<urlset></url><url></loc>"))
	f.Fuzz(func(_ *testing.T, body []byte) {
		_ = Read(bytes.NewReader(body), 1<<16, func(string, bool) bool { return true })
	})
}
