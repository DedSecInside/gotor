package crawl

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/DedSecInside/gotor/v4/internal/robots"
)

// robotsSite serves a robots.txt and pages, and counts the requests it gets.
type robotsSite struct {
	*httptest.Server
	mu   sync.Mutex
	hits map[string]int
}

func newRobotsSite(t *testing.T, robotsStatus int, robotsBody string, pages map[string]http.HandlerFunc) *robotsSite {
	t.Helper()
	site := &robotsSite{hits: map[string]int{}}
	site.Server = httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		site.mu.Lock()
		site.hits[request.URL.Path]++
		site.mu.Unlock()
		if request.URL.Path == "/robots.txt" {
			writer.WriteHeader(robotsStatus)
			fmt.Fprint(writer, robotsBody)
			return
		}
		if handler, ok := pages[request.URL.Path]; ok {
			handler(writer, request)
			return
		}
		writer.Header().Set("Content-Type", "text/html")
		fmt.Fprint(writer, "<title>Page</title>")
	}))
	t.Cleanup(site.Close)
	return site
}

func (s *robotsSite) count(path string) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.hits[path]
}

func htmlPage(body string) http.HandlerFunc {
	return func(writer http.ResponseWriter, _ *http.Request) {
		writer.Header().Set("Content-Type", "text/html")
		fmt.Fprint(writer, body)
	}
}

func skipReasons(t *testing.T, request Request) map[string]string {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	report, err := Execute(ctx, request)
	if err != nil {
		t.Fatal(err)
	}
	if len(report.Errors) != 0 {
		t.Fatalf("unexpected crawl errors: %#v", report.Errors)
	}
	reasons := map[string]string{}
	for _, page := range report.Pages {
		reasons[page.Metadata.URL] = page.SkippedReason
	}
	return reasons
}

func TestExecuteFollowsRobots(t *testing.T) {
	t.Parallel()
	site := newRobotsSite(t, http.StatusOK, "User-agent: *\nDisallow: /private\n", map[string]http.HandlerFunc{
		"/": htmlPage(`<a href="/private/a">a</a><a href="/public">b</a><a href="/c">c</a>`),
	})

	request := directRequest(site.URL+"/", 1)
	request.RandomizeHeaders = true
	reasons := skipReasons(t, request)
	if len(reasons) != 4 || reasons[site.URL+"/private/a"] != "disallowed by robots.txt" || reasons[site.URL+"/public"] != "" {
		t.Fatalf("unexpected pages: %#v", reasons)
	}
	if site.count("/private/a") != 0 || site.count("/public") != 1 || site.count("/robots.txt") != 1 {
		t.Fatalf("unexpected requests: %v", site.hits)
	}
}

func TestExecuteIgnoresRobotsWhenAsked(t *testing.T) {
	t.Parallel()
	site := newRobotsSite(t, http.StatusOK, "User-agent: *\nDisallow: /\n", nil)

	request := directRequest(site.URL+"/", 0)
	request.IgnoreRobots = true
	if reasons := skipReasons(t, request); reasons[site.URL+"/"] != "" {
		t.Fatalf("unexpected pages: %#v", reasons)
	}
	if site.count("/") != 1 || site.count("/robots.txt") != 0 {
		t.Fatalf("unexpected requests: %v", site.hits)
	}
}

func TestExecuteHandlesRobotsStatus(t *testing.T) {
	t.Parallel()
	const disallowAll = "User-agent: *\nDisallow: /\n"
	for status, reason := range map[int]string{
		http.StatusOK:                 "disallowed by robots.txt",
		http.StatusNotFound:           "",
		http.StatusForbidden:          "",
		http.StatusServiceUnavailable: "robots.txt is unavailable",
	} {
		t.Run(http.StatusText(status), func(t *testing.T) {
			t.Parallel()
			site := newRobotsSite(t, status, disallowAll, nil)
			if got := skipReasons(t, directRequest(site.URL+"/", 0))[site.URL+"/"]; got != reason {
				t.Errorf("skip reason = %q, want %q", got, reason)
			}
		})
	}
}

func TestExecuteReportsUnreachableRobots(t *testing.T) {
	t.Parallel()
	server := httptest.NewServer(http.NotFoundHandler())
	server.Close()
	report, err := Execute(context.Background(), directRequest(server.URL+"/", 0))
	if err != nil {
		t.Fatal(err)
	}
	if len(report.Pages) != 0 || len(report.Errors) != 1 || !strings.Contains(report.Errors[0].Message, "robots.txt") {
		t.Fatalf("unexpected report: %#v", report)
	}
}

func TestExecuteIgnoresRuleCutOffAtSizeLimit(t *testing.T) {
	t.Parallel()
	prefix := "User-agent: *\nDisallow: /private\n#"
	// The limit falls right after "Disallow: /", which would block everything.
	body := prefix + strings.Repeat("x", maxRobotsBytes-len(prefix)-len("\nDisallow: /")) + "\nDisallow: /secret\n"
	site := newRobotsSite(t, http.StatusOK, body, map[string]http.HandlerFunc{
		"/": htmlPage(`<a href="/private">a</a>`),
	})
	reasons := skipReasons(t, directRequest(site.URL+"/", 1))
	if reasons[site.URL+"/"] != "" || reasons[site.URL+"/private"] == "" {
		t.Fatalf("unexpected pages: %#v", reasons)
	}
}

func TestExecuteChecksRobotsOnRedirect(t *testing.T) {
	t.Parallel()
	other := newRobotsSite(t, http.StatusOK, "User-agent: gotor\nDisallow: /\n", nil)
	site := newRobotsSite(t, http.StatusNotFound, "", map[string]http.HandlerFunc{
		"/": func(writer http.ResponseWriter, request *http.Request) {
			http.Redirect(writer, request, other.URL+"/landing", http.StatusFound)
		},
	})
	reasons := skipReasons(t, directRequest(site.URL+"/", 0))
	if reasons[site.URL+"/"] != "redirect target: disallowed by robots.txt" {
		t.Fatalf("unexpected pages: %#v", reasons)
	}
	if other.count("/landing") != 0 {
		t.Fatal("fetched a disallowed redirect target")
	}
}

// Both sites share the host 127.0.0.1, so its only connection slot is held
// while the redirect needs the other site's robots.txt.
func TestRobotsFetchDoesNotWaitForHostSlot(t *testing.T) {
	t.Parallel()
	var first, second *robotsSite
	redirectTo := func(target **robotsSite) http.HandlerFunc {
		return func(writer http.ResponseWriter, request *http.Request) {
			time.Sleep(20 * time.Millisecond)
			http.Redirect(writer, request, (*target).URL+"/end", http.StatusFound)
		}
	}
	first = newRobotsSite(t, http.StatusOK, "", map[string]http.HandlerFunc{"/go": redirectTo(&second)})
	second = newRobotsSite(t, http.StatusOK, "", map[string]http.HandlerFunc{"/go": redirectTo(&first)})
	start := newRobotsSite(t, http.StatusOK, "", map[string]http.HandlerFunc{
		"/": func(writer http.ResponseWriter, request *http.Request) {
			htmlPage(fmt.Sprintf(`<a href="%s/go">a</a><a href="%s/go">b</a>`, first.URL, second.URL))(writer, request)
		},
	})
	request := directRequest(start.URL+"/", 1)
	request.PerHostParallel = 1
	if reasons := skipReasons(t, request); len(reasons) != 3 {
		t.Fatalf("unexpected pages: %#v", reasons)
	}
}

func TestPerHostDelayFollowsRobotsFetch(t *testing.T) {
	t.Parallel()
	var mu sync.Mutex
	var times []time.Time
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, _ *http.Request) {
		mu.Lock()
		times = append(times, time.Now())
		mu.Unlock()
		writer.Header().Set("Content-Type", "text/html")
	}))
	defer server.Close()
	request := directRequest(server.URL+"/", 0)
	request.PerHostDelayMS = 150
	skipReasons(t, request)
	if len(times) != 2 || times[1].Sub(times[0]) < 140*time.Millisecond {
		t.Fatalf("requests were not spaced: %v", times)
	}
}

func TestRobotsCacheStaysBounded(t *testing.T) {
	t.Parallel()
	rules := robots.Parse("User-agent: *\nDisallow: /"+strings.Repeat("*a", 200_000), robotsAgent)
	cache := robotsCache{entries: map[string]*robotsEntry{}}
	for index := range 50 {
		entry := &robotsEntry{rules: rules}
		origin := fmt.Sprint(index)
		cache.entries[origin] = entry
		cache.retain(origin, entry)
		if cache.entries[origin] != entry || cache.used > maxRobotsCacheBytes || len(cache.entries) > 5 {
			t.Fatalf("after %d: %d entries use %d bytes", index, len(cache.entries), cache.used)
		}
	}
}

func TestRobotsRetriedAfterCallerTimeout(t *testing.T) {
	t.Parallel()
	site := newRobotsSite(t, http.StatusOK, "", nil)
	crawler, err := NewCrawler(context.Background(), Options{AllowPrivate: true}, false, "", 0)
	if err != nil {
		t.Fatal(err)
	}
	target, err := url.Parse(site.URL)
	if err != nil {
		t.Fatal(err)
	}
	expired, cancel := context.WithCancel(context.Background())
	cancel()
	if err := crawler.checkRobots(expired, target); err == nil {
		t.Fatal("expected an error from the expired context")
	}
	if err := crawler.checkRobots(context.Background(), target); err != nil {
		t.Fatalf("earlier timeout was remembered: %v", err)
	}
}
