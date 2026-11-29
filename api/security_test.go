package api

import (
	"context"
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"strconv"
	"testing"
	"time"

	"github.com/DedSecInside/gotor/v4/internal/crawl"
)

func TestAuthenticationAndConfiguredEndpoint(t *testing.T) {
	t.Setenv("GOTOR_API_TOKEN", "")
	if err := NewServer("127.0.0.1", 0).Run(context.Background()); err == nil {
		t.Fatal("started without a token")
	}
	t.Setenv("GOTOR_API_TOKEN", "test-token")
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	port := listener.Addr().(*net.TCPAddr).Port
	s := NewConfiguredServer("127.0.0.1", 0, ServerOptions{TorHost: "127.0.0.1", TorPort: port})
	handler := s.Handler()
	for _, route := range []struct{ method, path string }{{"GET", "/tor/status"}, {"POST", "/jobs"}, {"GET", "/jobs/unknown"}, {"POST", "/jobs/unknown/cancel"}} {
		for _, auth := range []string{"", "Basic test-token", "Bearer wrong"} {
			req := httptest.NewRequest(route.method, APIBasePath+route.path, nil)
			req.Header.Set("Authorization", auth)
			w := httptest.NewRecorder()
			handler.ServeHTTP(w, req)
			if w.Code != 401 {
				t.Fatalf("%s %s: %d", route.method, route.path, w.Code)
			}
		}
	}
	ts := httptest.NewServer(handler)
	defer ts.Close()
	for _, path := range []string{"/_healthz", "/_readyz"} {
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, httptest.NewRequest("GET", path, nil))
		if w.Code != 200 {
			t.Errorf("%s: %d", path, w.Code)
		}
	}
	for _, query := range []string{"", "?host=127.0.0.1&port=" + strconv.Itoa(port)} {
		resp, data := requestJSON(t, "GET", ts.URL+APIBasePath+"/tor/status"+query, nil)
		var status TorStatus
		if err := json.Unmarshal(data, &status); err != nil || resp.StatusCode != 200 || !status.Reachable || status.Port != port {
			t.Fatalf("status %d %s", resp.StatusCode, data)
		}
	}
	for _, query := range []string{"?port=1", "?host=other.example"} {
		resp, _ := requestJSON(t, "GET", ts.URL+APIBasePath+"/tor/status"+query, nil)
		if resp.StatusCode != 400 {
			t.Errorf("diagnostic override: %d", resp.StatusCode)
		}
	}
}

func TestAPIRejectsExcessAndPrivateRequestsBeforeAdmission(t *testing.T) {
	t.Setenv("GOTOR_API_TOKEN", "test-token")
	s := NewServer("127.0.0.1", 0)
	ts := httptest.NewServer(s.Handler())
	defer ts.Close()
	for _, r := range []crawl.Request{{Workers: 17}, {QueueSize: 2049}, {MaxResponseBytes: 5<<20 + 1}, {PerHostParallel: 17}, {AllowPrivate: true}, {URL: "http://[::1]"}, {UseTor: true, SOCKS5Host: "other.example"}} {
		if r.URL == "" {
			r.URL = "https://example.org"
		}
		resp, _ := requestJSON(t, "POST", ts.URL+APIBasePath+"/jobs", r)
		if resp.StatusCode != 400 {
			t.Errorf("request %+v: %d", r, resp.StatusCode)
		}
	}
	if len(s.manager.jobs) != 0 {
		t.Fatal("rejected job allocated")
	}
}

func TestCapacityRecoveryAndExpiry(t *testing.T) {
	t.Setenv("GOTOR_API_TOKEN", "test-token")
	release := make(chan struct{})
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-release:
		case <-r.Context().Done():
		}
	}))
	defer target.Close()
	defer close(release)
	s := NewConfiguredServer("127.0.0.1", 0, ServerOptions{AllowPrivate: true, TorHost: "127.0.0.1", TorPort: 9050})
	s.manager.ttl = 200 * time.Millisecond
	ts := httptest.NewServer(s.Handler())
	defer ts.Close()
	start := func(want int) Job {
		resp, data := requestJSON(t, "POST", ts.URL+APIBasePath+"/jobs", crawl.Request{URL: target.URL, AllowPrivate: true})
		if resp.StatusCode != want {
			t.Fatalf("start: %d %s", resp.StatusCode, data)
		}
		var job Job
		if err := json.Unmarshal(data, &job); err != nil {
			t.Fatal(err)
		}
		return job
	}
	first := start(202)
	start(202)
	start(429)
	requestJSON(t, "POST", ts.URL+APIBasePath+"/jobs/"+first.ID+"/cancel", nil)
	deadline := time.Now().Add(4 * time.Second)
	for {
		job, ok := s.manager.Get(first.ID)
		if !ok || job.CompletedAt != nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("job did not finish")
		}
		time.Sleep(time.Millisecond)
	}
	start(202)
	for {
		if _, ok := s.manager.Get(first.ID); !ok {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("job did not expire")
		}
		time.Sleep(time.Millisecond)
	}
	resp, _ := requestJSON(t, "GET", ts.URL+APIBasePath+"/jobs/"+first.ID, nil)
	if resp.StatusCode != 404 {
		t.Fatalf("expired job: %d", resp.StatusCode)
	}
	s.manager.CancelAll()
}

func TestOldestCompletedJobEvicted(t *testing.T) {
	target := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	defer target.Close()
	m := NewJobManager()
	var first string
	for i := 0; i <= maxRetainedJobs; i++ {
		j, err := m.Start(crawl.Request{URL: target.URL, AllowPrivate: true})
		if err != nil {
			t.Fatal(err)
		}
		if i == 0 {
			first = j.ID
		}
		deadline := time.Now().Add(4 * time.Second)
		for {
			snapshot, _ := m.Get(j.ID)
			if snapshot.CompletedAt != nil {
				break
			}
			if time.Now().After(deadline) {
				t.Fatal("job did not finish")
			}
			time.Sleep(5 * time.Millisecond)
		}
	}
	if _, found := m.Get(first); found {
		t.Fatal("oldest report still retained")
	}
}
