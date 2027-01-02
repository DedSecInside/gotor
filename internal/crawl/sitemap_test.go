package crawl

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"testing"
)

func urlset(locations ...string) string {
	return "<urlset><url><loc>" + strings.Join(locations, "</loc></url><url><loc>") + "</loc></url></urlset>"
}

func sitemapReport(t *testing.T, request Request, maxPages int) (Report, map[string]PageResult) {
	t.Helper()
	request.UseSitemaps = true
	report, err := ExecuteLimited(context.Background(), request, maxPages, 0)
	if err != nil {
		t.Fatal(err)
	}
	pages := map[string]PageResult{}
	for _, page := range report.Pages {
		pages[page.Metadata.URL] = page
	}
	return report, pages
}

func TestSitemapsAreOptIn(t *testing.T) {
	t.Parallel()
	site := newRobotsSite(t, http.StatusOK, "Sitemap: /map.xml", nil)
	skipReasons(t, directRequest(site.URL+"/", 0))
	if site.count("/map.xml") != 0 || site.count("/sitemap.xml") != 0 {
		t.Fatalf("unexpected requests: %v", site.hits)
	}
}

func TestSitemapsFromRobots(t *testing.T) {
	t.Parallel()
	pages := map[string]http.HandlerFunc{}
	site := newRobotsSite(t, http.StatusOK, "User-agent: *\nDisallow: /private\nSitemap: /index.xml\nSitemap: /missing.xml\n", pages)
	// The index lists itself, which must not loop.
	pages["/index.xml"] = htmlPage("<sitemapindex><sitemap><loc>/index.xml</loc></sitemap><sitemap><loc>" + site.URL + "/pages.xml</loc></sitemap></sitemapindex>")
	pages["/pages.xml"] = htmlPage(urlset(site.URL, site.URL+"/a#top", site.URL+"/a", site.URL+"/private/b", "http://other.example/", "ftp://127.0.0.1/x"))
	pages["/missing.xml"] = http.NotFound

	report, got := sitemapReport(t, directRequest(site.URL+"/", 0), 0)
	if len(got) != 3 || len(report.Pages) != 3 {
		t.Fatalf("unexpected pages: %#v", report.Pages)
	}
	if page, ok := got[site.URL+"/a"]; !ok || page.Depth != 0 || page.ParentURL != "" || page.Metadata.Status != 200 {
		t.Errorf("unexpected sitemap page: %#v", page)
	}
	if got[site.URL+"/private/b"].SkippedReason != "disallowed by robots.txt" {
		t.Errorf("robots.txt was not applied: %#v", got)
	}
	if len(report.Errors) != 1 || report.Errors[0].URL != site.URL+"/missing.xml" {
		t.Errorf("unexpected errors: %#v", report.Errors)
	}
	if site.count("/index.xml") != 1 || site.count("/robots.txt") != 1 || site.count("/sitemap.xml") != 0 {
		t.Errorf("unexpected requests: %v", site.hits)
	}
}

func TestSitemapFallback(t *testing.T) {
	t.Parallel()
	pages := map[string]http.HandlerFunc{}
	site := newRobotsSite(t, http.StatusNotFound, "", pages)
	pages["/sitemap.xml"] = htmlPage(urlset("/a"))
	if _, got := sitemapReport(t, directRequest(site.URL+"/", 0), 0); len(got) != 2 {
		t.Fatalf("unexpected pages: %#v", got)
	}

	// A site that answers every path with a page has no sitemap to report.
	plain := newRobotsSite(t, http.StatusNotFound, "", nil)
	if report, got := sitemapReport(t, directRequest(plain.URL+"/", 0), 0); len(got) != 1 || len(report.Errors) != 0 {
		t.Fatalf("unexpected report: %#v", report)
	}
}

func TestSitemapsWithIgnoreRobots(t *testing.T) {
	t.Parallel()
	pages := map[string]http.HandlerFunc{"/map.xml": htmlPage(urlset("/a"))}
	site := newRobotsSite(t, http.StatusOK, "User-agent: *\nDisallow: /\nSitemap: /map.xml", pages)
	request := directRequest(site.URL+"/", 0)
	request.IgnoreRobots = true
	_, got := sitemapReport(t, request, 0)
	if page := got[site.URL+"/a"]; len(got) != 2 || page.SkippedReason != "" {
		t.Fatalf("unexpected pages: %#v", got)
	}
}

func TestSitemapsLeaveRoomForLinks(t *testing.T) {
	t.Parallel()
	var locations []string
	for index := range 100 {
		locations = append(locations, fmt.Sprintf("/page/%d", index))
	}
	site := newRobotsSite(t, http.StatusNotFound, "", map[string]http.HandlerFunc{
		"/":            htmlPage(`<a href="/linked">a</a>`),
		"/sitemap.xml": htmlPage(urlset(locations...)),
	})
	_, got := sitemapReport(t, directRequest(site.URL+"/", 1), 20)
	if _, ok := got[site.URL+"/linked"]; !ok || len(got) != 12 {
		t.Fatalf("got %d pages, linked page crawled: %v", len(got), ok)
	}
}

func TestSitemapFileLimit(t *testing.T) {
	t.Parallel()
	var index strings.Builder
	for file := range 200 {
		fmt.Fprintf(&index, "<sitemap><loc>/map/%d</loc></sitemap>", file)
	}
	site := newRobotsSite(t, http.StatusOK, "Sitemap: /index.xml", map[string]http.HandlerFunc{
		"/index.xml": htmlPage("<sitemapindex>" + index.String() + "</sitemapindex>"),
	})
	report, _ := sitemapReport(t, directRequest(site.URL+"/", 0), 0)
	// The index itself counts, and the other files are not sitemaps.
	if len(report.Errors) != maxSitemapFiles-1 {
		t.Fatalf("read %d files", len(report.Errors)+1)
	}
}

func TestSitemapDestinationPolicy(t *testing.T) {
	t.Parallel()
	crawler, err := NewCrawler(context.Background(), Options{UseSitemaps: true}, false, "", 0)
	if err != nil {
		t.Fatal(err)
	}
	site := newRobotsSite(t, http.StatusOK, "", nil)
	if err := crawler.seedFromSitemaps(context.Background(), site.URL); err != nil {
		t.Fatal(err)
	}
	if len(site.hits) != 0 {
		t.Fatalf("requested a private address: %v", site.hits)
	}
}
