package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/Aditya-Tripuraneni/trawl/internal/api"
)

type outcome int

const (
	ok outcome = iota
	incomplete
	timedOut
	failed
	// interrupted requests were ended by whoever runs the generator, and are not
	// counted.
	interrupted
)

// reply is how one request ended.
type reply struct {
	at      time.Time
	outcome outcome
	err     error // for timedOut and failed
}

func classify(at time.Time, body []byte, err error) reply {
	if e, isAPI := errors.AsType[*api.Error](err); isAPI && e.Code == api.CodeTimeout {
		return reply{at, timedOut, err}
	}
	switch {
	case errors.Is(err, context.Canceled):
		return reply{at, interrupted, nil}
	case errors.Is(err, context.DeadlineExceeded):
		return reply{at, timedOut, errors.New("no answer from the server in time")}
	case err != nil:
		return reply{at, failed, err}
	}
	var answer struct {
		Incomplete bool `json:"incomplete"`
	}
	if err := json.Unmarshal(body, &answer); err != nil {
		return reply{at, failed, fmt.Errorf("answer is not valid JSON: %w", err)}
	}
	if answer.Incomplete {
		return reply{at, incomplete, nil}
	}
	return reply{at, ok, nil}
}
