package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
)

// Client talks to one trawl-server.
type Client struct {
	base *url.URL
	http *http.Client
}

// NewClient returns a client for the server at address, such as
// "http://localhost:8080".
func NewClient(address string, h *http.Client) (*Client, error) {
	base, err := url.Parse(address)
	if err != nil {
		return nil, fmt.Errorf("server address: %w", err)
	}
	if (base.Scheme != "http" && base.Scheme != "https") || base.Host == "" {
		return nil, fmt.Errorf("server address %q does not look like http://host:port", address)
	}
	return &Client{base: base, http: h}, nil
}

// SearchRaw runs a search and returns the JSON of the answer as it was sent. If
// the server refuses, the error is an *Error with the server's explanation.
func (c *Client) SearchRaw(ctx context.Context, q Query) ([]byte, error) {
	u := c.base.JoinPath("api/search")
	u.RawQuery = q.Values().Encode()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
	if err != nil {
		return nil, err
	}
	resp, err := c.http.Do(req)
	if err != nil {
		// The client's error quotes the whole URL, which is mostly the pattern.
		if e, ok := errors.AsType[*url.Error](err); ok {
			err = e.Err
		}
		return nil, fmt.Errorf("cannot reach %s: %w", c.base.Host, err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, fmt.Errorf("reading the answer: %w", err)
	}
	if resp.StatusCode == http.StatusOK {
		return body, nil
	}
	var e ErrorResponse
	if err := json.Unmarshal(body, &e); err != nil || e.Error.Message == "" {
		// Not our server, or a proxy in front of it.
		return nil, fmt.Errorf("server answered %s", resp.Status)
	}
	return nil, &e.Error
}

// Search runs a search and decodes the answer. Errors are as for SearchRaw.
func (c *Client) Search(ctx context.Context, q Query) (*SearchResponse, error) {
	body, err := c.SearchRaw(ctx, q)
	if err != nil {
		return nil, err
	}
	var resp SearchResponse
	if err := json.Unmarshal(body, &resp); err != nil {
		return nil, fmt.Errorf("the server's answer is not valid: %w", err)
	}
	return &resp, nil
}
