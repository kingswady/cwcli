package platform

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestARateLimitSaysWhenToRetry(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Retry-After", "12")
		w.WriteHeader(http.StatusTooManyRequests)
		w.Write([]byte(`{"error":{"code":"rate_limited","message":"Too many requests; retry in 12 s"}}`))
	}))
	t.Cleanup(server.Close)
	c := &Client{Base: server.URL, Token: "cwk_x", HTTP: NewHTTPClient(), UserAgent: "cw/test"}
	_, err := c.Get("/whoami", nil)
	var refused *APIError
	if !errors.As(err, &refused) || refused.Status != 429 || refused.RetryAfter != 12*time.Second {
		t.Fatalf("got %#v", err)
	}
}

func TestAPostCarriesItsKeyAndBodyAndReadsTheReason(t *testing.T) {
	var gotKey, gotType string
	var gotBody map[string]any
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotKey, gotType = r.Header.Get("Idempotency-Key"), r.Header.Get("Content-Type")
		json.NewDecoder(r.Body).Decode(&gotBody)
		if r.URL.Path == "/api/v1/runs/1/retry" {
			w.WriteHeader(http.StatusConflict)
			w.Write([]byte(`{"error":{"code":"not_retryable","message":"Newer run exists","reason":"newer_run"}}`))
			return
		}
		w.WriteHeader(http.StatusAccepted)
		w.Write([]byte(`{"data":{"state":"started","run_id":5}}`))
	}))
	t.Cleanup(server.Close)
	c := &Client{Base: server.URL, Token: "cwk_x", HTTP: NewHTTPClient()}
	data, status, err := c.Post(context.Background(), "/apps/7/backup", map[string]any{"format": "dump"}, "cw-key-1")
	if err != nil || status != http.StatusAccepted || !strings.Contains(string(data), `"run_id":5`) {
		t.Fatalf("data %s status %d err %v", data, status, err)
	}
	if gotKey != "cw-key-1" || gotType != "application/json" || gotBody["format"] != "dump" {
		t.Errorf("key %q type %q body %v", gotKey, gotType, gotBody)
	}
	_, _, err = c.Post(context.Background(), "/runs/1/retry", map[string]any{}, "cw-key-2")
	var refused *APIError
	if !errors.As(err, &refused) || refused.Code != "not_retryable" || refused.Reason != "newer_run" {
		t.Errorf("err %#v", err)
	}
	gone := &Client{Base: "http://127.0.0.1:1", Token: "cwk_x", HTTP: NewHTTPClient()}
	_, _, err = gone.Post(context.Background(), "/apps/7/backup", map[string]any{}, "k")
	var network *NetworkError
	if !errors.As(err, &network) || !strings.Contains(err.Error(), "cannot reach") {
		t.Errorf("unreachable: %v", err)
	}
}

// NoAnswer is where a linked key may stand in for the platform: only its
// silence counts, never a no of its own, whatever the status.
func TestNoAnswerIsSilenceNotARefusal(t *testing.T) {
	refusal := `{"error":{"code":"%s","message":"No"}}`
	cases := []struct {
		name   string
		status int
		body   string
		why    string // "" for an answer
	}{
		{"a proxy's page", 502, "<html>Bad Gateway</html>", "HTTP 502"},
		{"a maintenance page", 503, "<html>We'll be right back</html>", "HTTP 503"},
		{"plain text", 504, "Gateway Timeout", "HTTP 504"},
		{"nothing at all", 503, "", "HTTP 503"},
		{"no container behind the proxy", 404, "404 page not found", "HTTP 404, not from its API"},
		{"a page in place of the API", 200, "<html>login</html>", "HTTP 200, not from its API"},
		{"JSON of another's", 503, `{"message":"no upstream"}`, "HTTP 503"},
		{"access denied", 403, fmt.Sprintf(refusal, "access_denied"), ""},
		{"an unknown token", 401, fmt.Sprintf(refusal, "invalid_token"), ""},
		{"not found", 404, fmt.Sprintf(refusal, "not_found"), ""},
		{"a rate limit", 429, fmt.Sprintf(refusal, "rate_limited"), ""},
		{"the API broke down", 500, fmt.Sprintf(refusal, "internal_error"), "HTTP 500"},
		{"the API's own 503", 503, fmt.Sprintf(refusal, "unavailable"), ""},
		{"a code like one of cw's", 502, fmt.Sprintf(refusal, "bad_response"), ""},
		{"a redirect", 302, "<html>moved</html>", ""},
		{"an answer", 200, `{"data":{}}`, ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				if tc.status == http.StatusFound {
					w.Header().Set("Location", "/maintenance")
				}
				w.WriteHeader(tc.status)
				w.Write([]byte(tc.body))
			}))
			t.Cleanup(server.Close)
			c := &Client{Base: server.URL, HTTP: NewHTTPClient()}
			_, err := c.Get("/servers", nil)
			why, silent := NoAnswer(err)
			if silent != (tc.why != "") || why != tc.why {
				t.Errorf("%v: %q %v, want %q", err, why, silent, tc.why)
			}
			// A command says it with more words around it.
			if _, wrapped := NoAnswer(fmt.Errorf("%w\nand more", errors.Join(err))); err != nil && wrapped != silent {
				t.Errorf("wrapped: %v", wrapped)
			}
		})
	}
}

func TestNoAnswerSaysWhyNobodyAnswered(t *testing.T) {
	release := make(chan struct{})
	hanging := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/v1/half" {
			w.Header().Set("Content-Length", "100")
			w.Write([]byte(`{"data":`))
			w.(http.Flusher).Flush()
		}
		<-release
	}))
	t.Cleanup(hanging.Close)
	t.Cleanup(func() { close(release) })
	impatient := NewHTTPClient()
	impatient.Timeout = 50 * time.Millisecond
	soon, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	stopped, stop := context.WithCancel(context.Background())
	stop()
	for name, tc := range map[string]struct {
		client *Client
		ctx    context.Context
		path   string
		why    string
	}{
		"nobody there":        {&Client{Base: "http://127.0.0.1:1", HTTP: NewHTTPClient()}, context.Background(), "/x", "dial tcp 127.0.0.1:1: connect: connection refused"},
		"no answer in time":   {&Client{Base: hanging.URL, HTTP: impatient}, context.Background(), "/x", "timed out"},
		"half an answer":      {&Client{Base: hanging.URL, HTTP: impatient}, context.Background(), "/half", "timed out"},
		"past a deadline":     {&Client{Base: hanging.URL, HTTP: NewHTTPClient()}, soon, "/x", "timed out"},
		"stopped by a Ctrl-C": {&Client{Base: hanging.URL, HTTP: NewHTTPClient()}, stopped, "/x", ""},
	} {
		t.Run(name, func(t *testing.T) {
			_, err := tc.client.GetContext(tc.ctx, tc.path, nil)
			if why, silent := NoAnswer(err); why != tc.why || silent != (tc.why != "") || err == nil {
				t.Errorf("%v: %q %v, want %q", err, why, silent, tc.why)
			}
		})
	}
	if _, silent := NoAnswer(nil); silent {
		t.Error("no error is an answer")
	}
}
