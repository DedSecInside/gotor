package crawl

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/DedSecInside/gotor/v4/internal/netx"
	"github.com/DedSecInside/gotor/v4/internal/robots"
)

const (
	// robotsAgent is the name that robots.txt groups use for GoTor. It applies
	// even when the User-Agent header is randomized.
	robotsAgent = "gotor"
	// maxRobotsBytes is the least that RFC 9309 asks crawlers to parse.
	maxRobotsBytes = 500 << 10
	// maxRobotsCacheBytes bounds the cache when a crawl meets many hosts.
	maxRobotsCacheBytes = 16 << 20
)

var (
	errRobotsDisallowed  = errors.New("disallowed by robots.txt")
	errRobotsUnavailable = errors.New("robots.txt is unavailable")
)

// robotsCache holds the robots.txt result of each origin.
type robotsCache struct {
	mu      sync.Mutex
	entries map[string]*robotsEntry
	used    int
}

type robotsEntry struct {
	ready chan struct{} // closed once rules and err are set
	rules robots.Rules
	err   error
}

// checkRobots returns nil when robots.txt lets the crawler fetch target,
// errRobotsDisallowed or errRobotsUnavailable when it does not, and another
// error when robots.txt could not be reached.
//
// It does not take a host gate: redirects are checked while one is held, so
// waiting for another here could deadlock.
func (c *Crawler) checkRobots(ctx context.Context, target *url.URL) error {
	if c.opts.IgnoreRobots {
		return nil
	}
	entry, err := c.robotsFor(ctx, target)
	if err != nil {
		return err
	}
	if !entry.rules.Allowed(target) {
		return errRobotsDisallowed
	}
	return nil
}

// robotsFor returns the robots.txt of target's origin, fetching it once.
func (c *Crawler) robotsFor(ctx context.Context, target *url.URL) (*robotsEntry, error) {
	origin := strings.ToLower(target.Scheme + "://" + target.Host)

	c.robots.mu.Lock()
	entry, found := c.robots.entries[origin]
	if !found {
		entry = &robotsEntry{ready: make(chan struct{})}
		if c.robots.entries == nil {
			c.robots.entries = make(map[string]*robotsEntry)
		}
		c.robots.entries[origin] = entry
	}
	c.robots.mu.Unlock()

	if found {
		select {
		case <-entry.ready:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	} else {
		entry.rules, entry.err = c.fetchRobots(ctx, origin)
		// The first page waits its turn after this request.
		c.gateFor(target.Hostname()).postpone(c.opts.PerHostDelay)
		close(entry.ready)
		if entry.err != nil && ctx.Err() != nil {
			// The caller ran out of time, which says nothing about the site.
			c.robots.forget(origin)
		} else {
			c.robots.retain(origin, entry)
		}
	}

	return entry, entry.err
}

// retain counts a fetched entry, and starts the cache again when it is full.
// Origins that were dropped are fetched again if the crawl returns to them.
func (r *robotsCache) retain(origin string, entry *robotsEntry) {
	size := entry.rules.Size()
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.used+size > maxRobotsCacheBytes {
		r.entries = map[string]*robotsEntry{origin: entry}
		r.used = 0
	}
	r.used += size
}

func (r *robotsCache) forget(origin string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	delete(r.entries, origin)
}

func (c *Crawler) fetchRobots(ctx context.Context, origin string) (robots.Rules, error) {
	fail := func(err error) (robots.Rules, error) {
		return robots.Rules{}, fmt.Errorf("fetch robots.txt: %w", err)
	}
	if err := c.limiter.Wait(ctx); err != nil {
		return fail(err)
	}
	request, err := netx.NewRequest(
		ctx,
		http.MethodGet,
		origin+"/robots.txt",
		netx.UserAgent(c.opts.RandomizeUserAgent),
	)
	if err != nil {
		return fail(err)
	}
	response, err := c.client.Do(request)
	if err != nil {
		return fail(err)
	}
	defer response.Body.Close()

	switch {
	case response.StatusCode >= 500:
		// RFC 9309: assume that everything is disallowed.
		return robots.Rules{}, fmt.Errorf("%w (status %d)", errRobotsUnavailable, response.StatusCode)
	case response.StatusCode < 200 || response.StatusCode >= 300:
		// No robots.txt, so there are no restrictions.
		return robots.Rules{}, nil
	}

	body, err := io.ReadAll(io.LimitReader(response.Body, maxRobotsBytes+1))
	if err != nil {
		return fail(err)
	}
	text := string(body)
	if len(text) > maxRobotsBytes {
		// A rule that was cut short could match too much.
		text = text[:strings.LastIndexAny(text, "\r\n")+1]
	}
	return robots.Parse(text, robotsAgent), nil
}

// robotsClient is the page client with redirects checked against robots.txt.
func (c *Crawler) robotsClient(ctx context.Context) *http.Client {
	client := *c.client
	client.CheckRedirect = func(request *http.Request, via []*http.Request) error {
		if err := c.client.CheckRedirect(request, via); err != nil {
			return err
		}
		return c.checkRobots(ctx, request.URL)
	}
	return &client
}

// robotsSkipReason returns why a page is skipped rather than failed, or an
// empty string when err is an ordinary failure.
func robotsSkipReason(err error) string {
	switch {
	case errors.Is(err, errRobotsDisallowed):
		return errRobotsDisallowed.Error()
	case errors.Is(err, errRobotsUnavailable):
		return errRobotsUnavailable.Error()
	}
	return ""
}

// postpone makes the next request to the host wait for at least delay.
func (g *hostGate) postpone(delay time.Duration) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if next := time.Now().Add(delay); next.After(g.next) {
		g.next = next
	}
}
