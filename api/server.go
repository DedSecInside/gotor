package api

import (
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/DedSecInside/gotor/v4/internal/crawl"
)

const APIBasePath = "/api/v1"

type ServerOptions struct {
	TorHost      string
	TorPort      int
	AllowPrivate bool
}

// Server exposes crawl job control over a local HTTP API.
type Server struct {
	options     ServerOptions
	token       string
	host        string
	port        int
	manager     *JobManager
	readyWriter io.Writer
}

func NewServer(host string, port int) *Server {
	return NewConfiguredServer(host, port, ServerOptions{TorHost: "127.0.0.1", TorPort: 9050})
}

func NewConfiguredServer(host string, port int, options ServerOptions) *Server {
	return &Server{
		options:     options,
		token:       os.Getenv("GOTOR_API_TOKEN"),
		host:        host,
		port:        port,
		manager:     NewJobManager(),
		readyWriter: os.Stdout,
	}
}

func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /_healthz", s.handleHealth)
	mux.HandleFunc("GET /_readyz", s.handleReady)
	protected := http.NewServeMux()
	protected.HandleFunc("GET "+APIBasePath+"/tor/status", s.handleTorStatus)
	protected.HandleFunc("POST "+APIBasePath+"/jobs", s.handleStartJob)
	protected.HandleFunc("GET "+APIBasePath+"/jobs/{id}", s.handleGetJob)
	protected.HandleFunc("POST "+APIBasePath+"/jobs/{id}/cancel", s.handleCancelJob)
	mux.Handle(APIBasePath+"/", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		scheme, token, ok := strings.Cut(r.Header.Get("Authorization"), " ")
		validBearer := ok && strings.EqualFold(scheme, "Bearer") && len(r.Header.Values("Authorization")) == 1
		if !validBearer || s.token == "" || subtle.ConstantTimeCompare([]byte(s.token), []byte(token)) != 1 {
			w.Header().Set("WWW-Authenticate", "Bearer")
			writeAPIError(w, http.StatusUnauthorized, "valid bearer token required")
			return
		}
		protected.ServeHTTP(w, r)
	}))
	return loggingMiddleware(mux)
}

func loggingMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		startedAt := time.Now()
		next.ServeHTTP(writer, request)
		slog.Info("api request",
			"method", request.Method,
			"path", request.URL.Path,
			"duration_ms", time.Since(startedAt).Milliseconds(),
		)
	})
}

func (s *Server) Run(ctx context.Context) error {
	if strings.TrimSpace(s.token) == "" {
		return errors.New("set GOTOR_API_TOKEN before starting the API")
	}
	if s.options.TorHost == "" || s.options.TorPort < 1 || s.options.TorPort > 65535 {
		return errors.New("invalid configured Tor endpoint")
	}
	address := net.JoinHostPort(s.host, strconv.Itoa(s.port))
	listener, err := net.Listen("tcp", address)
	if err != nil {
		return err
	}

	httpServer := &http.Server{
		Handler:           s.Handler(),
		ReadHeaderTimeout: 5 * time.Second,
		IdleTimeout:       60 * time.Second,
	}
	serverURL := "http://" + listener.Addr().String()
	if s.readyWriter != nil {
		_ = json.NewEncoder(s.readyWriter).Encode(map[string]string{
			"event": "ready",
			"url":   serverURL,
		})
	}
	slog.Info("gotor API ready", "url", serverURL)

	stopped := make(chan error, 1)
	go func() {
		stopped <- httpServer.Serve(listener)
	}()

	select {
	case <-ctx.Done():
		s.manager.CancelAll()
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err := httpServer.Shutdown(shutdownCtx); err != nil {
			return err
		}
		err = <-stopped
	case err = <-stopped:
	}
	if errors.Is(err, http.ErrServerClosed) {
		return nil
	}
	return err
}

func (s *Server) handleHealth(writer http.ResponseWriter, _ *http.Request) {
	writeJSON(writer, http.StatusOK, map[string]string{
		"status": "ok",
		"engine": "gotor",
	})
}

func (s *Server) handleReady(writer http.ResponseWriter, _ *http.Request) {
	writeJSON(writer, http.StatusOK, map[string]string{"status": "ready"})
}

func (s *Server) handleStartJob(writer http.ResponseWriter, request *http.Request) {
	body := http.MaxBytesReader(writer, request.Body, 1<<20)
	defer body.Close()

	var crawlRequest crawl.Request
	decoder := json.NewDecoder(body)
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&crawlRequest); err != nil {
		writeAPIError(writer, http.StatusBadRequest, "invalid request body: "+err.Error())
		return
	}

	if crawlRequest.AllowPrivate && !s.options.AllowPrivate {
		writeAPIError(writer, http.StatusBadRequest, "private crawling is disabled on this service")
		return
	}
	if crawlRequest.UseTor {
		hostMismatch := crawlRequest.SOCKS5Host != "" && crawlRequest.SOCKS5Host != s.options.TorHost
		portMismatch := crawlRequest.SOCKS5Port != 0 && crawlRequest.SOCKS5Port != s.options.TorPort
		if hostMismatch || portMismatch {
			writeAPIError(writer, http.StatusBadRequest, "use the configured Tor endpoint")
			return
		}
		crawlRequest.SOCKS5Host = s.options.TorHost
		crawlRequest.SOCKS5Port = s.options.TorPort
	}
	job, err := s.manager.Start(crawlRequest)
	if err != nil {
		status := http.StatusBadRequest
		if errors.Is(err, errCapacity) {
			status = http.StatusTooManyRequests
		}
		writeAPIError(writer, status, err.Error())
		return
	}
	writeJSON(writer, http.StatusAccepted, job)
}

func (s *Server) handleGetJob(writer http.ResponseWriter, request *http.Request) {
	job, ok := s.manager.Get(request.PathValue("id"))
	if !ok {
		writeAPIError(writer, http.StatusNotFound, "job not found")
		return
	}
	writeJSON(writer, http.StatusOK, job)
}

func (s *Server) handleCancelJob(writer http.ResponseWriter, request *http.Request) {
	job, ok := s.manager.Cancel(request.PathValue("id"))
	if !ok {
		writeAPIError(writer, http.StatusNotFound, "job not found")
		return
	}
	writeJSON(writer, http.StatusOK, job)
}

func writeAPIError(writer http.ResponseWriter, status int, message string) {
	writeJSON(writer, status, map[string]string{"error": message})
}

func writeJSON(writer http.ResponseWriter, status int, value any) {
	writer.Header().Set("Content-Type", "application/json")
	writer.WriteHeader(status)
	if err := json.NewEncoder(writer).Encode(value); err != nil {
		slog.Error("encode API response", "error", err)
	}
}

func (s *Server) String() string {
	return fmt.Sprintf("%s:%d", s.host, s.port)
}
