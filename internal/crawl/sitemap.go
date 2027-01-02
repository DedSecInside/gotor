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

	var files []*url.URL
	known := map[string]bool{}
	addFile := func(base *url.URL, location string) {
		file, err := base.Parse(location)
		if err != nil {
			return
		}
		file.Fragment = ""
		if len(files) < maxSitemapFiles && !known[file.String()] {
			known[file.String()] = true
			files = append(files, file)
		}
	}

	guessed := false
	if entry, err := c.robotsFor(ctx, root); err == nil {
		for _, location := range entry.rules.Sitemaps {
			addFile(root, location)
		}
	}
	if len(files) == 0 {
		guessed = true
		addFile(root, "/sitemap.xml")
	}

	// Leave room for the links that pages contain.
	left := c.opts.QueueSize
	if c.opts.MaxPages > 0 {
		left = min(left, c.opts.MaxPages)
	}
	left = max(left/2, 1)

	added := 0
	rootKey := pageKey(root)
	// files grows while sitemap indexes are read.
	for next := 0; next < len(files) && left > 0; next++ {
		file := files[next]
		err := c.readSitemap(ctx, file, func(location string, index bool) bool {
			if index {
				addFile(file, location)
				return len(files) < maxSitemapFiles
			}
			page, err := file.Parse(location)
			if err != nil || siteName(page) != siteName(root) || pageKey(page) == rootKey {
				return true
			}
			page.Fragment = ""
			if c.Seed(page.String()) > 0 {
				added++
				left--
			}
			return left > 0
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
		if ctx.Err() != nil {
			break // out of time, so the other files would fail too
		}
	}
	slog.Info("sitemap discovery finished", "pages", added, "limit_reached", left == 0)
	return nil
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
