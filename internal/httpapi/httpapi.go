// Package httpapi serves code search over HTTP: a JSON API, a web page, health
// checks and metrics. Package api describes the JSON.
package httpapi

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promhttp"

	trawlv1 "github.com/Aditya-Tripuraneni/trawl/gen/trawl/v1"
	"github.com/Aditya-Tripuraneni/trawl/internal/api"
	"github.com/Aditya-Tripuraneni/trawl/internal/cluster"
)

// Backend is the part of cluster.Cluster that the handlers need.
type Backend interface {
	Search(context.Context, *trawlv1.SearchRequest) (*cluster.Result, error)
	Info(context.Context) (*cluster.Info, error)
	Ready(context.Context) error
}

// Config holds what the handlers need. Everything but Log is required.
type Config struct {
	Backend Backend
	// Log receives errors, never what people search for. Nil discards them.
	Log *slog.Logger
	// Registry is where the search metrics go and what /metrics shows.
	Registry *prometheus.Registry
	// DefaultTimeout is for searches that do not ask for one of their own, and
	// MaxTimeout is the most that they can ask for.
	DefaultTimeout, MaxTimeout time.Duration
	// MaxConcurrent searches run at once. More are refused right away: under
	// overload, a queue would only make every answer late.
	MaxConcurrent int
	// MaxLarge of them may be searches that ask for more than ordinaryLines.
	// Their answers take so much memory that a few dozen at once could be too
	// much for the machine. More of them wait for a moment, without keeping any
	// other search from running, and are then refused as well.
	MaxLarge int
}

type handler struct {
	Config
	metrics *metrics
	slots   chan struct{} // holds one element per running search
	large   chan struct{} // and this one per running large search
}

// New returns the handler for all of the server's URLs.
func New(cfg Config) http.Handler {
	if cfg.Log == nil {
		cfg.Log = slog.New(slog.DiscardHandler)
	}
	h := &handler{
		Config:  cfg,
		metrics: newMetrics(cfg.Registry),
		slots:   make(chan struct{}, cfg.MaxConcurrent),
		large:   make(chan struct{}, cfg.MaxLarge),
	}
	page := newPage()
	mux := http.NewServeMux()
	mux.Handle("GET /{$}", page)
	mux.HandleFunc("GET /api/search", h.search)
	mux.HandleFunc("GET /api/info", h.info)
	mux.HandleFunc("GET /healthz", h.healthz)
	mux.HandleFunc("GET /readyz", h.readyz)
	mux.Handle("GET /metrics", promhttp.HandlerFor(cfg.Registry, promhttp.HandlerOpts{}))
	return secure(page.policy, mux)
}

// secure sets the headers that tell browsers to be strict, on every response so
// that none can be forgotten.
func secure(policy string, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("Content-Security-Policy", policy)
		h.Set("Cross-Origin-Opener-Policy", "same-origin")
		h.Set("Cross-Origin-Resource-Policy", "same-origin")
		h.Set("Referrer-Policy", "no-referrer")
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("X-Frame-Options", "DENY")
		next.ServeHTTP(w, r)
	})
}

func (h *handler) writeJSON(w http.ResponseWriter, status int, v any) {
	// Encoded in full first, so that a failure can still become a 500.
	var body bytes.Buffer
	if err := json.NewEncoder(&body).Encode(v); err != nil {
		h.Log.Error("encoding a response", "error", err)
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_, _ = w.Write(body.Bytes()) // fails only if the client has left
}

func (h *handler) writeError(w http.ResponseWriter, status int, code api.ErrorCode, message string) {
	h.writeJSON(w, status, api.ErrorResponse{Error: api.Error{Code: code, Message: message}})
}
