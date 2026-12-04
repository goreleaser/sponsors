package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/caarlos0/log"
)

type githubRateLimitTransport struct {
	base http.RoundTripper
}

func (t githubRateLimitTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	for attempt := 0; ; attempt++ {
		resp, err := t.base.RoundTrip(req)
		if err != nil {
			return nil, err
		}
		if resp.StatusCode != http.StatusOK && resp.StatusCode != http.StatusForbidden && resp.StatusCode != http.StatusTooManyRequests {
			return resp, nil
		}

		body, err := io.ReadAll(resp.Body)
		resp.Body.Close()
		if err != nil {
			return nil, fmt.Errorf("read github response: %w", err)
		}
		resp.Body = io.NopCloser(bytes.NewReader(body))

		var result struct {
			Message string
			Errors  []struct {
				Type    string
				Message string
			}
		}
		if err := json.Unmarshal(body, &result); err != nil && resp.StatusCode == http.StatusOK {
			return resp, nil
		}
		limited := resp.StatusCode == http.StatusTooManyRequests ||
			(resp.StatusCode == http.StatusForbidden && (resp.Header.Get("X-RateLimit-Remaining") == "0" || resp.Header.Get("Retry-After") != ""))
		messages := []string{result.Message}
		for _, e := range result.Errors {
			limited = limited || e.Type == "RATE_LIMITED"
			messages = append(messages, e.Message)
		}
		for _, message := range messages {
			limited = limited || strings.Contains(strings.ToLower(message), "api rate limit") || strings.Contains(strings.ToLower(message), "secondary rate limit")
		}
		if !limited {
			return resp, nil
		}
		if attempt == 3 || req.GetBody == nil {
			log.WithField("source", "github").Warn("rate limit reached; cannot retry further")
			return resp, nil
		}

		var wait time.Duration
		if seconds, err := strconv.ParseInt(resp.Header.Get("Retry-After"), 10, 64); err == nil && seconds > 0 {
			wait = time.Duration(seconds) * time.Second
		} else if date, err := http.ParseTime(resp.Header.Get("Retry-After")); err == nil {
			wait = time.Until(date)
		}
		if resp.Header.Get("X-RateLimit-Remaining") == "0" {
			if seconds, err := strconv.ParseInt(resp.Header.Get("X-RateLimit-Reset"), 10, 64); err == nil {
				wait = max(wait, time.Until(time.Unix(seconds, 0).Add(time.Second)))
			}
		}
		if wait <= 0 {
			wait = time.Minute << attempt
		}
		log.WithField("source", "github").
			WithField("retry", attempt+1).
			WithField("reset", time.Now().Add(wait).Format(time.RFC3339)).
			WithField("wait", wait.Round(time.Second)).
			Warn("rate limit reached; waiting before retry")
		resp.Body.Close()

		timer := time.NewTimer(wait)
		select {
		case <-req.Context().Done():
			timer.Stop()
			return nil, req.Context().Err()
		case <-timer.C:
		}
		retry := req.Clone(req.Context())
		retry.Body, err = req.GetBody()
		if err != nil {
			return nil, fmt.Errorf("replay github request: %w", err)
		}
		req = retry
	}
}
