//nolint:gosec // lab command that never ships: G101 reads the names of the token environment variables as credentials
package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"time"
)

const (
	// tokenEnv holds the administrator's access token or API key.
	tokenEnv = "SILO_LAB_TOKEN"
	// profileEnv holds the profile ID a household with profile limits needs.
	profileEnv = "SILO_LAB_PROFILE_ID"
	// requestTimeout bounds one call to the instance.
	requestTimeout = 30 * time.Second
	// errorBodyBytes is how much of an error answer an error keeps.
	errorBodyBytes = 4 << 10
)

// apiClient calls the lab instance's /api/v2.
type apiClient struct {
	base    *url.URL
	token   string
	profile string
	http    *http.Client
}

// apiError is an answer outside 2xx.
type apiError struct {
	Method     string
	Path       string
	Status     int
	Detail     string
	RetryAfter time.Duration
}

func (e *apiError) Error() string {
	return fmt.Sprintf("%s %s answered %d: %s", e.Method, e.Path, e.Status, e.Detail)
}

// newAPIClient builds a client for the instance at the given base URL, with
// the credentials the environment holds.
func newAPIClient(instance string) (*apiClient, error) {
	base, err := url.Parse(strings.TrimRight(instance, "/"))
	if err != nil || base.Scheme == "" || base.Host == "" {
		return nil, fmt.Errorf("-instance %q is not a URL such as http://host:8080", instance)
	}
	token := os.Getenv(tokenEnv)
	if token == "" {
		return nil, errors.New("set $" + tokenEnv + " to an administrator's access token or API key")
	}
	return &apiClient{base: base, token: token, profile: os.Getenv(profileEnv), http: &http.Client{Timeout: requestTimeout}}, nil
}

// do sends one request to /api/v2/<segments...>. A JSON body is sent for in
// when it is not nil, and a 2xx answer is decoded into out when out is not
// nil. Any other answer is an *apiError.
func (c *apiClient) do(ctx context.Context, method string, query url.Values, in, out any, segments ...string) error {
	u := c.base.JoinPath(append([]string{"api", "v2"}, segments...)...)
	u.RawQuery = query.Encode()
	var body io.Reader
	if in != nil {
		raw, err := json.Marshal(in)
		if err != nil {
			return fmt.Errorf("encode the request: %w", err)
		}
		body = bytes.NewReader(raw)
	}
	req, err := http.NewRequestWithContext(ctx, method, u.String(), body)
	if err != nil {
		return fmt.Errorf("build the request: %w", err)
	}
	req.Header.Set("Authorization", "Bearer "+c.token)
	req.Header.Set("Accept", "application/json")
	if c.profile != "" {
		req.Header.Set("X-Profile-Id", c.profile)
	}
	if in != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return fmt.Errorf("%s %s: %w", method, u.Path, err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		detail, _ := io.ReadAll(io.LimitReader(resp.Body, errorBodyBytes))
		apiErr := &apiError{Method: method, Path: u.Path, Status: resp.StatusCode, Detail: strings.TrimSpace(string(detail))}
		if secs, err := strconv.Atoi(resp.Header.Get("Retry-After")); err == nil && secs > 0 {
			apiErr.RetryAfter = time.Duration(secs) * time.Second
		}
		return apiErr
	}
	if out == nil {
		return nil
	}
	if err := json.NewDecoder(resp.Body).Decode(out); err != nil {
		return fmt.Errorf("%s %s: decode the answer: %w", method, u.Path, err)
	}
	return nil
}
