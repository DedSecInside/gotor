package crawl

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/DedSecInside/gotor/v4/internal/netx"
	"github.com/DedSecInside/gotor/v4/internal/sitemap"
)

const (
	maxSitemapFiles = 50
	// sitemapTimeout keeps slow sitemaps from using up a service job.
	sitemapTimeout = time.Minute
)

// sitemapSearch is the state of reading one site's sitemaps.
type sitemapSearch struct {
	crawler *Crawler
	root    *url.URL
	files   []*url.URL // sitemaps to read, which grows with each index
	known   map[string]bool
	left    int // how many more pages may be queued
}

// seedFromSitemaps queues the pages that the sitemaps of root's site list, at
// depth 0. Sitemaps come from robots.txt, or else from /sitemap.xml.
//
// A sitemap that cannot be read is recorded as a crawl error, unless it is a
// guessed /sitemap.xml. The only error returned is errReportLimit.
func (c *Crawler) seedFromSitemaps(ctx context.Context, rawRoot string) error {
	root, err := url.Parse(rawRoot)
	if err != nil {
		return nil // Seed has already rejected it
	}
	ctx, cancel := context.WithTimeout(ctx, sitemapTimeout)
	defer cancel()

	search := &sitemapSearch{crawler: c, root: root, known: map[string]bool{}, left: c.sitemapPageLimit()}
	guessed := search.findFiles(ctx)

	// Stop when out of time, because the other files would fail too.
	for next := 0; next < len(search.files) && search.left > 0 && ctx.Err() == nil; next++ {
		file := search.files[next]
		err := c.readSitemap(ctx, file, func(location string, index bool) bool {
			return search.visit(file, location, index)
		})
		if err == nil {
			continue
		}
		slog.Info("sitemap not read", "url", file.String(), "error", err)
		if guessed && next == 0 {
			continue
		}
		if err := c.store.addError(Task{URL: file}, fmt.Errorf("sitemap: %w", err)); err != nil {
			return err
		}
	}
	slog.Info("sitemap discovery finished", "files", len(search.files), "limit_reached", search.left == 0)
	return nil
}

// sitemapPageLimit leaves room in the queue for the links that pages contain.
func (c *Crawler) sitemapPageLimit() int {
	limit := c.opts.QueueSize
	if c.opts.MaxPages > 0 {
		limit = min(limit, c.opts.MaxPages)
	}
	return max(limit/2, 1)
}

// findFiles adds the site's sitemaps, and reports whether it had to guess.
func (s *sitemapSearch) findFiles(ctx context.Context) bool {
	if entry, err := s.crawler.robotsFor(ctx, s.root); err == nil {
		for _, location := range entry.rules.Sitemaps {
			s.addFile(s.root, location)
		}
	}
	if len(s.files) > 0 {
		return false
	}
	s.addFile(s.root, "/sitemap.xml")
	return true
}

func (s *sitemapSearch) addFile(base *url.URL, location string) {
	file, err := base.Parse(location)
	if err != nil {
		return
	}
	file.Fragment = ""
	if len(s.files) < maxSitemapFiles && !s.known[file.String()] {
		s.known[file.String()] = true
		s.files = append(s.files, file)
	}
}

// visit handles one location in file, and returns false when no more are
// needed.
func (s *sitemapSearch) visit(file *url.URL, location string, index bool) bool {
	if index {
		s.addFile(file, location)
		return len(s.files) < maxSitemapFiles
	}
	page, err := file.Parse(location)
	if err != nil || siteName(page) != siteName(s.root) || pageKey(page) == pageKey(s.root) {
		return true
	}
	page.Fragment = ""
	s.left -= s.crawler.Seed(page.String())
	return s.left > 0
}

func (c *Crawler) readSitemap(ctx context.Context, file *url.URL, visit func(string, bool) bool) error {
	policy := netx.DestinationPolicy{UseTor: c.usesTor, AllowPrivate: c.opts.AllowPrivate}
	if err := policy.CheckURL(file); err != nil {
		return err
	}
	if err := c.checkRobots(ctx, file); err != nil {
		return err
	}
	if err := c.limiter.Wait(ctx); err != nil {
		return err
	}
	release, err := c.gateFor(file.Hostname()).acquire(ctx, c.opts.PerHostDelay)
	if err != nil {
		return err
	}
	defer release()

	request, err := netx.NewRequest(
		ctx,
		http.MethodGet,
		file.String(),
		netx.UserAgent(c.opts.RandomizeUserAgent),
	)
	if err != nil {
		return err
	}
	response, err := c.robotsClient(ctx).Do(request)
	if err != nil {
		return err
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		return errors.New("unexpected status " + response.Status)
	}
	return sitemap.Read(response.Body, c.opts.MaxResponseBytes, visit)
}

// siteName treats example.com and www.example.com as one site, because a
// sitemap often lists the name that the other redirects to.
func siteName(u *url.URL) string {
	return strings.TrimPrefix(strings.ToLower(u.Hostname()), "www.")
}

// pageKey makes "https://example.com" and "https://example.com/" equal.
func pageKey(u *url.URL) string {
	path := u.EscapedPath()
	if path == "" {
		path = "/"
	}
	return strings.ToLower(u.Scheme+"://"+u.Host) + path + "?" + u.RawQuery
}
