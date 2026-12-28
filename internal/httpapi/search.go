package httpapi

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"time"

	trawlv1 "github.com/Aditya-Tripuraneni/trawl/gen/trawl/v1"
	"github.com/Aditya-Tripuraneni/trawl/internal/api"
	"github.com/Aditya-Tripuraneni/trawl/internal/cluster"
)

// maxLimit caps the files, and the lines per file, that one search can ask for.
// It is the protocol's own cap.
const maxLimit = 1000

// ordinaryLines is how many lines a search can ask for, files times lines per
// file, without counting as large. The page and the command line ask for 500.
const ordinaryLines = 1000

// largeWait is how long a large search waits for others of its kind to end.
const largeWait = time.Second

var (
	errNoRoom         = errors.New("too many searches are running")
	errNoRoomForLarge = errors.New("too many searches with large answers are running")
)

func (h *handler) search(w http.ResponseWriter, r *http.Request) {
	req, timeout, err := h.parseSearch(r.URL.RawQuery)
	if err != nil {
		h.metrics.searches.WithLabelValues(outcomeInvalid).Inc()
		h.writeError(w, http.StatusBadRequest, api.CodeInvalidRequest, "The request is not valid: "+err.Error())
		return
	}

	// The request's context ends when the client disconnects.
	ctx, cancel := context.WithTimeout(r.Context(), timeout)
	defer cancel()

	leave, err := h.enter(ctx, req)
	if err != nil {
		h.searchFailed(w, err)
		return
	}
	defer leave() // once the answer is sent, as it takes up memory until then
	start := time.Now()
	result, err := h.Backend.Search(ctx, req)
	elapsed := time.Since(start)
	if err != nil {
		h.searchFailed(w, err)
		return
	}

	outcome := outcomeComplete
	if result.Incomplete() {
		outcome = outcomeIncomplete
		h.Log.Debug("incomplete search", "problems", result.Problems)
	}
	h.metrics.searches.WithLabelValues(outcome).Inc()
	h.metrics.latency.Observe(elapsed.Seconds())
	h.writeJSON(w, http.StatusOK, toResponse(result, elapsed))
}

// enter makes sure that there is room for a search. The caller must call leave
// when the search is over.
func (h *handler) enter(ctx context.Context, req *trawlv1.SearchRequest) (leave func(), err error) {
	leaveLarge := func() {}
	if isLarge(req) {
		// Waits here first, so that it does not take the place of another search.
		select {
		case h.large <- struct{}{}:
			leaveLarge = func() { <-h.large }
		case <-time.After(largeWait):
			return nil, errNoRoomForLarge
		case <-ctx.Done():
			if errors.Is(ctx.Err(), context.DeadlineExceeded) {
				return nil, errNoRoomForLarge // it has not even begun
			}
			return nil, ctx.Err()
		}
	}
	select {
	case h.slots <- struct{}{}:
		return func() { <-h.slots; leaveLarge() }, nil
	default:
		leaveLarge()
		return nil, errNoRoom
	}
}

func isLarge(req *trawlv1.SearchRequest) bool {
	// Zero stands for the protocol's defaults.
	return cmp.Or(req.MaxFiles, 50)*cmp.Or(req.MaxLinesPerFile, 10) > ordinaryLines
}

// searchFailed answers a search that has no result. What the shards cause is
// logged only at debug level, here and above: in an outage every search would
// add a line, while the cluster reports each failing replica once and the
// metrics count the rest.
func (h *handler) searchFailed(w http.ResponseWriter, err error) {
	var (
		outcome string
		invalid *cluster.InvalidQueryError
		down    *cluster.UnavailableError
	)
	switch {
	case errors.Is(err, context.Canceled):
		outcome = outcomeCancelled // nobody is left to read an answer
	case errors.As(err, &invalid):
		outcome = outcomeInvalid
		h.writeError(w, http.StatusBadRequest, api.CodeInvalidQuery, "The query is not valid: "+invalid.Reason)
	case errors.Is(err, errNoRoom), errors.Is(err, cluster.ErrBusy):
		outcome = outcomeOverloaded
		h.Log.Debug("no room for a search", "error", err)
		h.writeOverloaded(w, "Too many searches are running. Try again in a moment.")
	case errors.Is(err, errNoRoomForLarge):
		outcome = outcomeOverloaded
		h.writeOverloaded(w, "Too many searches with large answers are running. Try again in a moment.")
	case errors.Is(err, context.DeadlineExceeded):
		outcome = outcomeTimeout
		h.Log.Debug("search timed out", "error", err)
		h.writeError(w, http.StatusGatewayTimeout, api.CodeTimeout, "The search took too long. A longer or rarer pattern is faster.")
	case errors.As(err, &down):
		outcome = outcomeUnavailable
		h.Log.Debug("no shard answered", "error", err)
		message := "The search index cannot be reached. Try again in a moment."
		if errors.Is(err, cluster.ErrWrongShard) {
			message = "The search servers are set up for another index than this one. Trying again will not help."
		}
		h.writeError(w, http.StatusServiceUnavailable, api.CodeUnavailable, message)
	default:
		outcome = outcomeError
		h.Log.Error("search failed", "error", err)
		h.writeError(w, http.StatusInternalServerError, api.CodeInternal, "Something went wrong on the server.")
	}
	h.metrics.searches.WithLabelValues(outcome).Inc()
}

func (h *handler) writeOverloaded(w http.ResponseWriter, message string) {
	w.Header().Set("Retry-After", "1")
	h.writeError(w, http.StatusServiceUnavailable, api.CodeOverloaded, message)
}

// parseSearch reads the parameters that api.Query writes. Numbers above a limit
// are lowered to it, since asking for "as many as possible" is reasonable;
// anything that makes no sense is an error, worded for the user.
func (h *handler) parseSearch(rawQuery string) (*trawlv1.SearchRequest, time.Duration, error) {
	v, err := url.ParseQuery(rawQuery)
	if err != nil {
		return nil, 0, fmt.Errorf("malformed address: %w", err)
	}
	literal, err := parseBool(v, "literal")
	if err != nil {
		return nil, 0, err
	}
	caseInsensitive, err := parseBool(v, "i")
	if err != nil {
		return nil, 0, err
	}
	files, err := parseLimit(v, "files")
	if err != nil {
		return nil, 0, err
	}
	lines, err := parseLimit(v, "lines")
	if err != nil {
		return nil, 0, err
	}
	timeout := h.DefaultTimeout
	if s := v.Get("timeout"); s != "" {
		if timeout, err = time.ParseDuration(s); err != nil || timeout <= 0 {
			return nil, 0, fmt.Errorf("timeout must be a duration such as 500ms or 2s, not %q", s)
		}
	}
	return &trawlv1.SearchRequest{
		Pattern:         v.Get("q"),
		Literal:         literal,
		CaseInsensitive: caseInsensitive,
		RepoFilter:      v.Get("repo"),
		PathFilter:      v.Get("file"),
		MaxFiles:        files,
		MaxLinesPerFile: lines,
	}, min(timeout, h.MaxTimeout), nil
}

func parseBool(v url.Values, name string) (bool, error) {
	s := v.Get(name)
	if s == "" {
		return false, nil
	}
	b, err := strconv.ParseBool(s)
	if err != nil {
		return false, fmt.Errorf("%s must be 1 or 0, not %q", name, s)
	}
	return b, nil
}

func parseLimit(v url.Values, name string) (uint32, error) {
	s := v.Get(name)
	if s == "" {
		return 0, nil // the protocol's default
	}
	n, err := strconv.ParseUint(s, 10, 64)
	if err != nil {
		return 0, fmt.Errorf("%s must be a whole number, not %q", name, s)
	}
	return uint32(min(n, maxLimit)), nil
}
