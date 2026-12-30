// Package api defines the JSON that trawl-server speaks, and a client for it.
//
// Source files and git paths can hold any bytes, but JSON only text. Every byte
// that is not part of valid UTF-8 therefore arrives as U+FFFD, the replacement
// character. Offsets in a Range are counted in the text as it arrives, so they
// stay right whatever was replaced.
package api

import (
	"net/url"
	"strconv"
	"time"
)

// SearchResponse is the answer to GET /api/search.
type SearchResponse struct {
	// Files holds the best matches, best first. Stats counts all of them, also
	// those left out here because of a limit.
	Files []File `json:"files"`
	Stats Stats  `json:"stats"`
	// Incomplete means that matches may be missing, or counted twice if the index
	// was just being replaced; Problems says why.
	Incomplete bool      `json:"incomplete"`
	Problems   []Problem `json:"problems,omitempty"`
	// Generations names the versions of the index that answered. A complete answer
	// is from exactly one.
	Generations []string `json:"generations"`
	ElapsedMS   float64  `json:"elapsed_ms"`
}

// File is one file with matches.
type File struct {
	Repo  string  `json:"repo"`
	Path  string  `json:"path"`
	Score float64 `json:"score"`
	// MatchingLines counts all matching lines. Lines may hold fewer, or none.
	MatchingLines uint32 `json:"matching_lines"`
	Lines         []Line `json:"lines"`
}

// Line is one matching line, without its line ending.
type Line struct {
	Number    uint32  `json:"number"` // from 1
	Text      string  `json:"text"`
	Ranges    []Range `json:"ranges"`    // in order, not overlapping
	Truncated bool    `json:"truncated"` // the line was too long to send whole
}

// Range is a match: the bytes from Begin up to but not including End of the
// line's text in UTF-8. It never splits a character. Languages whose strings
// are not UTF-8, such as JavaScript, have to convert.
type Range struct {
	Begin int `json:"begin"`
	End   int `json:"end"`
}

// Stats are totals over all shards that answered.
type Stats struct {
	FilesMatched uint64 `json:"files_matched"`
	LinesMatched uint64 `json:"lines_matched"`
	FilesScanned uint64 `json:"files_scanned"` // files the index could not rule out
	FilesTotal   uint64 `json:"files_total"`
	EngineMicros uint64 `json:"engine_micros"` // processing time added up over shards and their threads
}

// Problem explains why one shard's part of an answer is missing or partial, or
// does not fit the rest.
type Problem struct {
	Shard   int    `json:"shard"`
	Message string `json:"message"`
}

// InfoResponse is the answer to GET /api/info: the size of the index.
type InfoResponse struct {
	Shards       int       `json:"shards"`
	Files        uint64    `json:"files"`
	ContentBytes uint64    `json:"content_bytes"`
	IndexBytes   uint64    `json:"index_bytes"` // without the file contents
	Generations  []string  `json:"generations"`
	Incomplete   bool      `json:"incomplete"` // some shards are not counted
	Problems     []Problem `json:"problems,omitempty"`
}

// ErrorResponse is the body of every answer that is not a success.
type ErrorResponse struct {
	Error Error `json:"error"`
}

// ErrorCode names a kind of error, for programs to act on.
type ErrorCode string

// The error codes, with the HTTP status that each comes with.
const (
	CodeInvalidRequest ErrorCode = "invalid_request" // 400: a parameter is malformed
	CodeInvalidQuery   ErrorCode = "invalid_query"   // 400: empty, or a pattern that does not parse
	CodeOverloaded     ErrorCode = "overloaded"      // 503: too many searches at once
	CodeUnavailable    ErrorCode = "unavailable"     // 503: no shard could answer
	CodeTimeout        ErrorCode = "timeout"         // 504: no shard answered in time
	CodeInternal       ErrorCode = "internal"        // 500
)

// Error says what went wrong.
type Error struct {
	Code    ErrorCode `json:"code"`
	Message string    `json:"message"` // fit to show to the user
}

func (e *Error) Error() string { return e.Message }

// MaxLimit is the most files, and lines per file, that one search can ask for. The
// totals count all of them.
const MaxLimit = 1000

// Query holds the parameters of GET /api/search. Zero values are left to the
// server, which has a default for each.
type Query struct {
	Pattern         string
	Literal         bool
	CaseInsensitive bool
	Repo, File      string // patterns that must match somewhere in the name
	MaxFiles        int
	MaxLines        int // per file
	Timeout         time.Duration
}

// Values encodes q as URL parameters.
func (q Query) Values() url.Values {
	v := url.Values{"q": {q.Pattern}}
	if q.Literal {
		v.Set("literal", "1")
	}
	if q.CaseInsensitive {
		v.Set("i", "1")
	}
	if q.Repo != "" {
		v.Set("repo", q.Repo)
	}
	if q.File != "" {
		v.Set("file", q.File)
	}
	if q.MaxFiles != 0 {
		v.Set("files", strconv.Itoa(q.MaxFiles))
	}
	if q.MaxLines != 0 {
		v.Set("lines", strconv.Itoa(q.MaxLines))
	}
	if q.Timeout != 0 {
		v.Set("timeout", q.Timeout.String())
	}
	return v
}
