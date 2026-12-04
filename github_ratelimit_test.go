package main

import (
	"context"
	"errors"
	"io"
	"net/http"
	"strconv"
	"strings"
	"testing"
	"testing/synctest"
	"time"
)

type githubTestTransport func(*http.Request) (*http.Response, error)

func (f githubTestTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	return f(req)
}

func TestGithubRateLimit(t *testing.T) {
	const limited = `{"errors":[{"type":"RATE_LIMITED","message":"API rate limit already exceeded for user ID 245435."}]}`
	const success = `{"data":{"viewer":{"login":"caarlos0"}}}`
	for _, tt := range []struct {
		name   string
		status int
		header http.Header
		body   string
		calls  int
		wait   time.Duration
	}{
		{"primary limit", 200, nil, limited, 2, 11 * time.Second},
		{"primary limit without type", 200, nil, `{"errors":[{"message":"API rate limit already exceeded for user ID 245435."}]}`, 2, 11 * time.Second},
		{"forbidden primary limit", 403, nil, `{"message":"API rate limit exceeded"}`, 2, 11 * time.Second},
		{"retry after", 429, http.Header{"Retry-After": {"15"}}, `{}`, 2, 15 * time.Second},
		{"secondary limit", 200, http.Header{}, `{"errors":[{"message":"You have exceeded a secondary rate limit."}]}`, 2, time.Minute},
		{"exhausted retries", 429, http.Header{}, `{}`, 4, 7 * time.Minute},
		{"last successful request", 200, nil, success, 1, 0},
		{"graphql error", 200, nil, `{"errors":[{"type":"NOT_FOUND","message":"not found"}]}`, 1, 0},
		{"permission error", 403, http.Header{}, `{"message":"Resource not accessible by integration"}`, 1, 0},
		{"invalid JSON", 200, nil, `not JSON`, 1, 0},
		{"server error", 502, nil, `bad gateway`, 1, 0},
	} {
		t.Run(tt.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				start := time.Now()
				calls := 0
				const query = `{"query":"query($cursor:String){viewer{login}}","variables":{"cursor":"page2"}}`
				transport := githubRateLimitTransport{base: githubTestTransport(func(req *http.Request) (*http.Response, error) {
					calls++
					body, err := io.ReadAll(req.Body)
					req.Body.Close()
					if err != nil || string(body) != query {
						t.Fatalf("request body=%q error=%v, want %q", body, err, query)
					}
					if calls > 1 && tt.calls != 4 {
						return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(success))}, nil
					}
					header := tt.header
					if header == nil {
						header = http.Header{}
						header.Set("X-RateLimit-Remaining", "0")
						header.Set("X-RateLimit-Reset", strconv.FormatInt(start.Add(10*time.Second).Unix(), 10))
					}
					return &http.Response{StatusCode: tt.status, Header: header, Body: io.NopCloser(strings.NewReader(tt.body))}, nil
				})}
				req, err := http.NewRequest(http.MethodPost, "https://api.github.com/graphql", strings.NewReader(query))
				if err != nil {
					t.Fatal(err)
				}
				resp, err := transport.RoundTrip(req)
				if err != nil {
					t.Fatal(err)
				}
				defer resp.Body.Close()
				body, err := io.ReadAll(resp.Body)
				if err != nil {
					t.Fatal(err)
				}
				wantBody, wantStatus := tt.body, tt.status
				if tt.calls == 2 {
					wantBody, wantStatus = success, http.StatusOK
				}
				if calls != tt.calls || time.Since(start) != tt.wait || resp.StatusCode != wantStatus || string(body) != wantBody {
					t.Fatalf("calls=%d wait=%s status=%d body=%q; want %d, %s, %d, %q", calls, time.Since(start), resp.StatusCode, body, tt.calls, tt.wait, wantStatus, wantBody)
				}
			})
		})
	}
}

func TestGithubRateLimitCancellation(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		calls := 0
		transport := githubRateLimitTransport{base: githubTestTransport(func(*http.Request) (*http.Response, error) {
			calls++
			return &http.Response{StatusCode: http.StatusTooManyRequests, Body: io.NopCloser(strings.NewReader(`{}`))}, nil
		})}
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, "https://api.github.com/graphql", strings.NewReader("query"))
		if err != nil {
			t.Fatal(err)
		}
		done := make(chan error, 1)
		go func() {
			_, err := transport.RoundTrip(req)
			done <- err
		}()
		synctest.Wait()
		cancel()
		if err := <-done; !errors.Is(err, context.Canceled) {
			t.Fatalf("got %v, want context cancellation", err)
		}
		if calls != 1 {
			t.Fatalf("got %d requests, want 1", calls)
		}
	})
}
