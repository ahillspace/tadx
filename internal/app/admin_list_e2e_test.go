package app_test

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/ahillspace/tadx/internal/app"
	"github.com/ahillspace/tadx/internal/cache"
	"github.com/ahillspace/tadx/internal/readsource"
)

func TestAdminListInvalidLiveFilterBeforeSetup(t *testing.T) {
	for _, tc := range []struct{ kind, flag string }{{"user", "--name"}, {"user", "--site-role"}, {"group", "--name"}, {"group", "--domain"}} {
		for _, value := range []string{"a,b", "a&b"} {
			for _, all := range []bool{false, true} {
				args := []string{"admin", tc.kind, "list", tc.flag, value, "--json"}
				if all {
					args = append(args, "--all")
				}
				var out bytes.Buffer
				calls := 0
				code := app.Run(t.Context(), args, &out, app.Options{ConfigPath: filepath.Join(t.TempDir(), "missing.yaml"), HTTPClient: &http.Client{Transport: flagValidationTransport{&calls}}})
				var result struct {
					Error struct{ Kind, Operation, Summary string }
				}
				if err := json.Unmarshal(out.Bytes(), &result); err != nil {
					t.Fatal(err)
				}
				if code != 2 || calls != 0 || result.Error.Kind != "usage" || result.Error.Operation != "admin."+tc.kind+".list" || !strings.Contains(result.Error.Summary, "comma or ampersand") {
					t.Errorf("%v: code=%d calls=%d output=%s", args, code, calls, out.String())
				}
			}
		}
	}
}

func TestAdminListCacheWindow(t *testing.T) {
	now := time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)
	old := now.Add(-24 * time.Hour)
	for _, kind := range []string{"user", "group"} {
		t.Run(kind, func(t *testing.T) {
			server := tableauFixtureServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				t.Errorf("unexpected remote request %v", r.URL)
				w.WriteHeader(500)
			}))
			defer server.Close()
			entries := make([]cache.ResourceEntry, 102)
			for i := range entries {
				id := fmt.Sprintf("item-%03d", i)
				entries[i] = cache.ResourceEntry{Environment: "test", Kind: kind, LUID: id, Name: id, ObservedAt: now.Add(-time.Hour), Coverage: "summary", Payload: []byte(fmt.Sprintf(`{"luid":%q,"name":%q}`, id, id))}
			}
			for _, tc := range []struct {
				name            string
				first, last     time.Time
				complete, stale bool
			}{
				{"stale included", old, now, false, true},
				{"stale excluded", now, old, false, false},
				{"stale generation", now, now, true, true},
			} {
				t.Run(tc.name, func(t *testing.T) {
					options := diagnosticOptions(t, server)
					options.Now = func() time.Time { return now }
					store := targetCacheFixture(t, options.ConfigPath, options.Now)
					entries[0].ObservedAt, entries[101].ObservedAt = tc.first, tc.last
					if tc.complete {
						if _, err := store.ReplaceResourceScope(t.Context(), cache.ResourceScopeReplacement{Environment: "test", Kind: kind, Source: "fixture", GeneratedAt: old, Entries: entries}); err != nil {
							t.Fatal(err)
						}
					} else if err := store.UpsertResources(t.Context(), entries); err != nil {
						t.Fatal(err)
					}
					var out bytes.Buffer
					args := []string{"admin", kind, "list", "--environment", "test", "--cache", "--limit", "101", "--json"}
					if code := app.Run(t.Context(), args, &out, options); code != 0 {
						t.Fatalf("exit=%d: %s", code, out.String())
					}
					var result struct {
						Source readsource.Metadata
						Page   struct {
							Returned, Total int
							More            bool `json:"more_available"`
						}
					}
					if err := json.Unmarshal(out.Bytes(), &result); err != nil {
						t.Fatal(err)
					}
					newest := entries[1].ObservedAt
					if tc.first.After(newest) {
						newest = tc.first
					}
					if result.Page.Returned != 101 || result.Page.Total != 102 || !result.Page.More || result.Source.Stale != tc.stale || result.Source.ObservedAt != newest.Format(time.RFC3339) || (result.Source.Coverage == "complete") != tc.complete {
						t.Errorf("unexpected window: %+v", result)
					}
				})
			}
		})
	}
}

func TestAdminListProjection(t *testing.T) {
	for _, tc := range []struct{ kind, attribute, field string }{{"user", "fullName", "full_name"}, {"group", "minimumSiteRole", "minimum_site_role"}} {
		t.Run(tc.kind, func(t *testing.T) {
			server := tableauFixtureServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if diagnosticSignIn(w, r) {
					return
				}
				total, item := 0, ""
				if r.URL.Query().Get("filter") == "" {
					total = 1
					item = fmt.Sprintf(`<%s id="one" name="One" %s="Viewer"/>`, tc.kind, tc.attribute)
				}
				fmt.Fprintf(w, `<tsResponse><pagination pageNumber="1" pageSize="25" totalAvailable="%d"/><%ss>%s</%ss></tsResponse>`, total, tc.kind, item, tc.kind)
			}))
			defer server.Close()
			options := diagnosticOptions(t, server)
			for _, full := range []bool{false, true} {
				for _, total := range []int{0, 1} {
					args := []string{"admin", tc.kind, "list", "--environment", "test", "--json"}
					if full {
						args = append(args, "--full")
					}
					if total == 0 {
						args = append(args, "--name", "missing")
					}
					var out bytes.Buffer
					if code := app.Run(t.Context(), args, &out, options); code != 0 {
						t.Fatalf("exit=%d: %s", code, out.String())
					}
					var result map[string]json.RawMessage
					if err := json.Unmarshal(out.Bytes(), &result); err != nil {
						t.Fatal(err)
					}
					var rows []map[string]string
					if err := json.Unmarshal(result[tc.kind+"s"], &rows); err != nil || rows == nil || len(rows) != total || total == 1 && (rows[0][tc.field] == "Viewer") != full {
						t.Errorf("%v: %s", args, out.String())
					}
				}
			}
		})
	}
}
