package app_test

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ahillspace/tadx/internal/app"
	"github.com/ahillspace/tadx/internal/cache"
	tableaupulse "github.com/ahillspace/tadx/internal/tableau/pulse"
)

func TestPulseFollowerSnapshotReplacesAndSurvivesFailedReadThroughCLI(t *testing.T) {
	response := `{"subscriptions":[{"id":"old-subscription","follower":{"user_id":"old-user"}}]}`
	requests := 0
	server := tableauFixtureServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests++
		switch r.URL.Path {
		case "/api/3.29/auth/signin":
			_, _ = io.WriteString(w, `{"credentials":{"token":"fixture-session","site":{"id":"site-1"},"user":{"id":"user-1"}}}`)
		case "/api/-/pulse/metrics/metric-1":
			_, _ = io.WriteString(w, `{"id":"metric-1","definition_id":"definition-1","specification":{}}`)
		case "/api/-/pulse/subscriptions":
			w.Header().Set("X-Tableau-Request-Id", "follower-request")
			_, _ = io.WriteString(w, response)
		default:
			t.Errorf("unexpected request %s", r.URL.Path)
			w.WriteHeader(404)
		}
	}))
	defer server.Close()
	options := pulseEfficiencyOptions(t, server)
	run := func(cached bool) (int, string) {
		args := []string{"pulse", "metric", "followers", "--id", "metric-1", "--full"}
		if cached {
			args = append(args, "--cache")
		}
		var output bytes.Buffer
		code := app.Run(context.Background(), args, &output, options)
		return code, output.String()
	}
	for _, next := range []string{response, `{"subscriptions":{"subscription":{"id":"new-subscription","follower":{"user_id":"new-user"}}}}`} {
		response = next
		code, live := run(false)
		if code != 0 {
			t.Fatalf("live code=%d output=%s", code, live)
		}
		before := requests
		code, cached := run(true)
		if code != 0 || requests != before {
			t.Fatalf("cached code=%d requests=%d output=%s", code, requests-before, cached)
		}
		if strings.Contains(next, "new-subscription") && (strings.Contains(cached, "old-subscription") || !strings.Contains(cached, "new-subscription")) {
			t.Fatalf("snapshot not replaced: %s", cached)
		}
		if !strings.Contains(live, "follower-request") || strings.Contains(cached, "follower-request") {
			t.Fatalf("request ID should appear only live: live=%s cached=%s", live, cached)
		}
	}
	for _, invalid := range []string{
		`{"subscriptions":[],"next_page_token":"incomplete"}`,
		`{"subscriptions":null}`,
		`{"subscriptions":{"subscription":null}}`,
		`{"subscriptions":[{"id":"wrong","metric_id":"other","follower":{"user_id":"u"}}]}`,
		`{"subscriptions":[{"id":"invalid"}]}`,
	} {
		response = invalid
		if code, output := run(false); code == 0 {
			t.Fatalf("incomplete read succeeded: %s", output)
		}
		before := requests
		if code, output := run(true); code != 0 || requests != before || !strings.Contains(output, "new-subscription") {
			t.Fatalf("failed read damaged snapshot: code=%d output=%s", code, output)
		}
	}
	for _, empty := range []string{`{"subscriptions":[]}`, `{"subscriptions":{"subscription":[]}}`} {
		response = empty
		if code, output := run(false); code != 0 {
			t.Fatalf("empty read failed: %s", output)
		}
		before := requests
		if code, output := run(true); code != 0 || requests != before || !strings.Contains(output, "count: 0") {
			t.Fatalf("empty snapshot lost: %s", output)
		}
	}
}

func TestPulseFollowerSnapshotIgnoresLegacyIndividualRowsThroughCLI(t *testing.T) {
	requests := 0
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { requests++; w.WriteHeader(403) }))
	defer server.Close()
	options := pulseEfficiencyOptions(t, server)
	payload, _ := json.Marshal(tableaupulse.Subscription{LUID: "legacy-subscription", MetricLUID: "metric-1", FollowerType: "USER", FollowerLUID: "legacy-user"})
	store := targetCacheFixture(t, options.ConfigPath, nil)
	if err := store.UpsertResources(context.Background(), []cache.ResourceEntry{{Environment: "test", Site: "test", Kind: "pulse_subscription", LUID: "legacy-subscription", Name: "legacy", ProjectPath: "metric-1", Payload: payload, ObservedAt: time.Now().UTC(), Coverage: "detail"}}); err != nil {
		t.Fatal(err)
	}
	var output bytes.Buffer
	code := app.Run(context.Background(), []string{"pulse", "metric", "followers", "--id", "metric-1", "--cache"}, &output, options)
	if code == 0 || requests != 0 || strings.Contains(output.String(), "legacy-user") {
		t.Fatalf("legacy cache accepted: code=%d requests=%d %s", code, requests, output.String())
	}
}

func TestPulseFollowerSnapshotCacheWriteFailureWarnsThroughCLI(t *testing.T) {
	server := tableauFixtureServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/3.29/auth/signin":
			_, _ = io.WriteString(w, `{"credentials":{"token":"fixture-session","site":{"id":"site-1"},"user":{"id":"user-1"}}}`)
		case "/api/-/pulse/metrics/metric-1":
			_, _ = io.WriteString(w, `{"id":"metric-1","definition_id":"definition-1","specification":{}}`)
		case "/api/-/pulse/subscriptions":
			_, _ = io.WriteString(w, `{"subscriptions":[]}`)
		default:
			t.Errorf("unexpected path %s", r.URL.Path)
			w.WriteHeader(404)
		}
	}))
	defer server.Close()
	options := pulseEfficiencyOptions(t, server)
	store := targetCacheFixture(t, options.ConfigPath, nil)
	if err := os.MkdirAll(filepath.Join(filepath.Dir(options.ConfigPath), filepath.FromSlash(store.RelativePath())), 0700); err != nil {
		t.Fatal(err)
	}
	var output bytes.Buffer
	code := app.Run(context.Background(), []string{"pulse", "metric", "followers", "--id", "metric-1"}, &output, options)
	if code != 0 || !strings.Contains(output.String(), "count: 0") || !strings.Contains(output.String(), "could not be cached") {
		t.Fatalf("cache failure code=%d %s", code, output.String())
	}
}

func TestPulseUnfollowRejectsMismatchedSubscriptionThroughCLI(t *testing.T) {
	check := func(flag, row string) {
		reads := 0
		server := tableauFixtureServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if diagnosticSignIn(w, r) {
				return
			}
			if r.Method != http.MethodGet || r.URL.Path != "/api/-/pulse/subscriptions" {
				t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			reads++
			_, _ = io.WriteString(w, `{"subscriptions":[`+row+`]}`)
		}))
		var output bytes.Buffer
		code := app.Run(t.Context(), []string{"pulse", "metric", "unfollow", "--id", "metric-1", flag, "u"}, &output, pulseEfficiencyOptions(t, server))
		server.Close()
		if code == 0 || reads != 1 || !strings.Contains(output.String(), "pulse.metric.unfollow.resolve") {
			t.Errorf("mismatch accepted: code=%d reads=%d output=%s", code, reads, output.String())
		}
	}
	check("--group-id", `{"id":"sub","follower":{"user_id":"u","group_id":"u"}}`)
	for _, row := range []string{
		`{"id":"sub","metric_id":"other","follower":{"user_id":"u"}}`,
		`{"id":"sub","subscription":{"metric_id":"other","follower":{"user_id":"u"}}}`,
		`{"id":"sub","subscription":{"id":"other","follower":{"user_id":"u"}}}`,
		`{"id":"sub","subscription_id":"other","follower":{"user_id":"u"}}`,
		`{"id":"sub","follower":{"user_id":"u"},"subscription":{"follower":{"user_id":"other"}}}`,
		`{"id":"sub","follower":{"user_id":"u"},"subscription":{"follower":{"group_id":"u"}}}`,
		`{"id":"sub","follower":{"user_id":"u","userId":"other"}}`,
	} {
		check("--user-id", row)
	}
}

func TestPulseUnfollowBatchUsesResolvedSubscription(t *testing.T) {
	const direct = `{"subscription-id":"sub-1"}`
	const relation = `{"id":"metric-1","user-id":"u"}`
	for _, tc := range []struct {
		name, rows, failure string
		preview, changed    bool
		reads               int
		deleted             []string
	}{
		{name: "duplicate", rows: direct + "," + relation, failure: "batch item 2 duplicates batch item 1", reads: 1},
		{name: "reverse preview", rows: relation + "," + direct, preview: true, failure: "batch item 2 duplicates batch item 1", reads: 1},
		{name: "same relationship changes during preparation", rows: relation + "," + relation, changed: true, failure: "batch item 2 duplicates batch item 1", reads: 2},
		{name: "distinct", rows: `{"subscription-id":"sub-2"},` + relation, reads: 2, deleted: []string{"sub-1", "sub-2"}},
		{name: "distinct preview", rows: `{"subscription-id":"sub-2"},` + relation, preview: true, reads: 1},
		{name: "changed before deletion", rows: `{"subscription-id":"sub-2"},` + relation, changed: true, failure: "pulse.metric.unfollow.changed", reads: 2, deleted: []string{"sub-2"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var mu sync.Mutex
			var deleted []string
			reads := 0
			server := tableauFixtureServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if diagnosticSignIn(w, r) {
					return
				}
				mu.Lock()
				defer mu.Unlock()
				const path = "/api/-/pulse/subscriptions"
				switch {
				case r.Method == http.MethodGet && r.URL.Path == path:
					reads++
					id := "sub-1"
					if tc.changed && reads > 1 {
						id = "sub-2"
					}
					_, _ = io.WriteString(w, `{"subscriptions":[{"id":"`+id+`","follower":{"user_id":"u"}}]}`)
				case r.Method == http.MethodDelete && strings.HasPrefix(r.URL.Path, path+"/"):
					deleted = append(deleted, strings.TrimPrefix(r.URL.Path, path+"/"))
					w.WriteHeader(http.StatusNoContent)
				default:
					t.Errorf("unexpected %s %s", r.Method, r.URL.Path)
					http.NotFound(w, r)
				}
			}))
			file := filepath.Join(t.TempDir(), "batch.json")
			if err := os.WriteFile(file, []byte(`{"items":[`+tc.rows+`]}`), 0600); err != nil {
				t.Fatal(err)
			}
			args := []string{"pulse", "metric", "unfollow", "--environment", "test", "--batch-file", file, "--json"}
			if tc.preview {
				args = append(args, "--preview")
			}
			var output bytes.Buffer
			code := app.Run(t.Context(), args, &output, pulseEfficiencyOptions(t, server))
			server.Close()
			slices.Sort(deleted)
			if (code == 0) != (tc.failure == "") || !strings.Contains(output.String(), tc.failure) || reads != tc.reads || !slices.Equal(deleted, tc.deleted) {
				t.Fatalf("code=%d reads=%d deleted=%v output=%s", code, reads, deleted, output.String())
			}
		})
	}
}
