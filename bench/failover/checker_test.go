package main

import (
	"errors"
	"testing"

	"github.com/Aditya-Tripuraneni/trawl/internal/api"
)

func TestExpectations(t *testing.T) {
	want := totals{Files: 2, Lines: 5}
	answer := func(files, lines uint64, missing ...int) *api.SearchResponse {
		resp := &api.SearchResponse{Stats: api.Stats{FilesMatched: files, LinesMatched: lines}, Incomplete: len(missing) > 0}
		for _, shard := range missing {
			resp.Problems = append(resp.Problems, api.Problem{Shard: shard})
		}
		return resp
	}
	for _, test := range []struct {
		name                       string
		resp                       *api.SearchResponse
		err                        error
		passesComplete, passesDown bool
	}{
		{"right", answer(2, 5), nil, true, false},
		{"wrong total", answer(2, 4), nil, false, false},
		{"marked", answer(1, 1, 0), nil, false, true},
		{"marked, blames another shard", answer(1, 1, 1), nil, false, false},
		{"marked, blames two", answer(1, 1, 0, 1), nil, false, false},
		{"marked, but too many", answer(2, 6, 0), nil, false, false},
		{"error", nil, errors.New("refused"), false, false},
	} {
		if err := complete()(want, test.resp, test.err); (err == nil) != test.passesComplete {
			t.Errorf("%s: complete() says %v", test.name, err)
		}
		if err := missing(0)(want, test.resp, test.err); (err == nil) != test.passesDown {
			t.Errorf("%s: missing(0) says %v", test.name, err)
		}
	}
}
