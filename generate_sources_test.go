package main

import (
	"encoding/json"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestGenerateSources(t *testing.T) {
	const (
		ghNone = `{"data":{"repositoryOwner":{"sponsorshipsAsMaintainer":{"pageInfo":{"hasNextPage":false},"nodes":[]}}}}`
		ghOne  = `{"data":{"repositoryOwner":{"sponsorshipsAsMaintainer":{"pageInfo":{"hasNextPage":false},"nodes":[` +
			`{"sponsorEntity":{"login":"octo","name":"Octo"},"tier":{"monthlyPriceInDollars":10},"isActive":true,"privacyLevel":"PUBLIC","createdAt":"2026-01-01T00:00:00Z"}]}}}}`
		ocNone = `{"data":{"collective":{"members":{"nodes":[]}}}}`
		ocOne  = `{"data":{"collective":{"members":{"nodes":[` +
			`{"account":{"name":"Acme","slug":"acme"},"tier":{"amount":{"value":10},"frequency":"MONTHLY"},"totalDonations":{"value":10},"since":"2026-01-01T00:00:00Z","isActive":true}]}}}}`
	)

	for name, tt := range map[string]struct {
		github, opencollective string
		want                   string // id of the only expected sponsor
		wantErr                bool
	}{
		"only github":         {github: ghOne, opencollective: ocNone, want: "octo"},
		"only opencollective": {github: ghNone, opencollective: ocOne, want: "acme"},
		"none":                {github: ghNone, opencollective: ocNone, wantErr: true},
		"github error":        {github: `{"errors":[{"message":"boom"}]}`, opencollective: ocOne, wantErr: true},
	} {
		t.Run(name, func(t *testing.T) {
			original := http.DefaultTransport
			t.Cleanup(func() { http.DefaultTransport = original })
			http.DefaultTransport = roundTripFunc(func(r *http.Request) (*http.Response, error) {
				body := tt.github
				if r.URL.Host == "api.opencollective.com" {
					body = tt.opencollective
				}
				return &http.Response{
					StatusCode: http.StatusOK,
					Header:     http.Header{"Content-Type": {"application/json"}},
					Body:       io.NopCloser(strings.NewReader(body)),
					Request:    r,
				}, nil
			})

			t.Setenv("GITHUB_TOKEN", "token")
			dir := t.TempDir()
			config := filepath.Join(dir, "sponsors.yml")
			output := filepath.Join(dir, "sponsors.json")
			if err := os.WriteFile(config, []byte("github_user: foo\nopencollective_slug: foo\ntiers:\n  - id: backer\n    monthly_rate: 1\n"), 0o600); err != nil {
				t.Fatal(err)
			}

			err := generate(config, output)
			if tt.wantErr {
				if err == nil {
					t.Fatal("expected an error")
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}

			data, err := os.ReadFile(output)
			if err != nil {
				t.Fatal(err)
			}
			var got struct{ Sponsors []Sponsor }
			if err := json.Unmarshal(data, &got); err != nil {
				t.Fatal(err)
			}
			if len(got.Sponsors) != 1 || got.Sponsors[0].ID != tt.want {
				t.Fatalf("got %+v, want only %q", got.Sponsors, tt.want)
			}
		})
	}
}
