package httpapi

import (
	"context"
	"io"
	"net/http"
	"time"

	"github.com/Aditya-Tripuraneni/trawl/internal/api"
)

// statusTimeout is for questions that a healthy cluster answers right away.
const statusTimeout = 2 * time.Second

// healthz says that the process is up. It does not look at the shards: a
// restart of this server, which is what a failure here leads to, would not
// bring them back.
func (h *handler) healthz(w http.ResponseWriter, _ *http.Request) {
	_, _ = io.WriteString(w, "ok\n")
}

// readyz says whether a search would get a complete answer.
func (h *handler) readyz(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), statusTimeout)
	defer cancel()
	if err := h.Backend.Ready(ctx); err != nil {
		h.Log.Warn("not ready", "error", err)
		http.Error(w, "not every shard has a replica that is serving", http.StatusServiceUnavailable)
		return
	}
	_, _ = io.WriteString(w, "ok\n")
}

func (h *handler) info(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), statusTimeout)
	defer cancel()
	info, err := h.Backend.Info(ctx)
	if err != nil {
		h.Log.Warn("no index information", "error", err)
		h.writeError(w, http.StatusServiceUnavailable, api.CodeUnavailable, "The search index cannot be reached.")
		return
	}
	h.writeJSON(w, http.StatusOK, api.InfoResponse{
		Shards:       info.Shards,
		Files:        info.Files,
		ContentBytes: info.ContentBytes,
		IndexBytes:   info.IndexBytes,
		Generations:  info.Generations,
		Incomplete:   len(info.Problems) > 0,
		Problems:     toProblems(info.Problems),
	})
}
