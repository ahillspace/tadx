package app_test

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	jobactions "github.com/ahillspace/tadx/actions/job"
	"github.com/ahillspace/tadx/internal/app"
	"github.com/ahillspace/tadx/internal/errs"
	"github.com/ahillspace/tadx/internal/jobmonitor"
	"github.com/ahillspace/tadx/internal/value"
)

func TestJobWaitObservationFailures(t *testing.T) {
	t.Setenv("PROD_PAT_NAME", "fixture-name")
	t.Setenv("PROD_PAT_SECRET", "fixture-secret")
	for _, test := range []struct {
		id, failure string
		phase       errs.Phase
		outcome     errs.Outcome
	}{
		{"missing", "job.wait.inspect", "verification", "unknown"},
		{"alias", "job.wait.persistence", "persistence", "confirmed"},
		{"alias-conflict", "job.wait.persistence", "persistence", "unknown"},
		{"blocked", "job.wait.persistence", "persistence", "confirmed"},
		{"active", "job.wait.persistence", "persistence", "confirmed"},
		{"conflict", "job.wait.persistence", "persistence", "unknown"},
		{"recovered", "job.wait.persistence", "persistence", "confirmed"},
	} {
		t.Run(test.id, func(t *testing.T) {
			store := jobmonitor.Store{Directory: t.TempDir()}
			var reads atomic.Int32
			server := tableauFixtureServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch {
				case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/auth/signin"):
					_, _ = io.WriteString(w, `{"credentials":{"token":"fixture-session","site":{"id":"site-1"},"user":{"id":"user-1"}}}`)
				case r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/jobs/"+test.id):
					read := reads.Add(1)
					w.Header().Set("X-Tableau-Request-Id", "req-job")
					if test.id == "missing" {
						http.Error(w, "missing", http.StatusNotFound)
						return
					}
					if test.id == "active" && read == 1 {
						_, _ = io.WriteString(w, `<tsResponse><job id="active" type="RefreshExtract" progress="20" finishCode="0"/></tsResponse>`)
						return
					}
					if test.id != "blocked" && !strings.HasPrefix(test.id, "alias") {
						saved, path, err := store.FindByJobID(r.Context(), test.id, "production", "team-site")
						if err != nil {
							t.Error(err)
							return
						}
						if test.id == "active" && (saved.NextCheck.Sub(saved.TrackingStartedAt) != 2*time.Second || time.Now().Before(saved.NextCheck)) {
							t.Errorf("second read before first interval: saved=%+v", saved)
						}
						if test.id == "conflict" {
							saved.Observation.Status = "failed"
							if _, err := store.Save(r.Context(), saved); err != nil {
								t.Error(err)
							}
						} else {
							if err := os.Remove(path + ".lock"); err != nil {
								t.Error(err)
							}
							if err := os.Mkdir(path+".lock", 0700); err != nil {
								t.Error(err)
							}
						}
					}
					_, _ = fmt.Fprintf(w, `<tsResponse><job id="%s" type="RefreshExtract" progress="100" finishCode="0"/></tsResponse>`, test.id)
				default:
					t.Errorf("unexpected %s %s", r.Method, r.URL.Path)
				}
			}))
			defer server.Close()
			cfg := writePhaseOneConfigWithSite(t, server.URL, "team-site")
			receipt := jobmonitor.Receipt{Version: 1, Operation: "job.wait", Environment: "production", Server: server.URL, Site: "team-site", SiteID: "site-1", ConfigPath: cfg, CoordinationKey: "fixture", TrackingStartedAt: time.Now().UTC(), NextCheck: time.Now().Add(time.Hour), Observation: value.JobStatus{ID: test.id, Type: "RefreshExtract", Status: "pending"}}
			path := store.Path(receipt)
			switch test.id {
			case "alias", "alias-conflict":
				receipt.ConfigPath = filepath.Join(t.TempDir(), "publisher.yml")
				if test.id == "alias-conflict" {
					receipt.Observation.Status = "failed"
				}
				receipt.Environment, receipt.Operation = "publisher", "workbook.publish"
				receipt.Name, receipt.ProjectID = "Report", "project-1"
				receipt.AcceptedAt, receipt.TrackingStartedAt = receipt.TrackingStartedAt, time.Time{}
				receipt.NextCheck = time.Time{}
				if _, err := store.Register(t.Context(), receipt); err != nil {
					t.Fatal(err)
				}
			case "blocked":
				if err := os.Mkdir(path, 0700); err != nil {
					t.Fatal(err)
				}
			case "recovered", "conflict":
				if _, err := store.Save(t.Context(), receipt); err != nil {
					t.Fatal(err)
				}
			}
			var out strings.Builder
			ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
			defer cancel()
			code := app.Run(ctx, []string{"job", "wait", "--environment", "production", "--id", test.id, "--json"}, &out, app.Options{ConfigPath: cfg, HTTPClient: server.Client(), JobDirectory: store.Directory})
			var got struct {
				Error  errs.Payload
				Output jobactions.WaitOutput
			}
			if err := json.Unmarshal([]byte(out.String()), &got); err != nil {
				t.Fatal(err)
			}
			if strings.HasPrefix(test.id, "alias") {
				if saved, err := store.ReadPath(path); err != nil || saved != receipt {
					t.Fatalf("original publication changed: saved=%+v err=%v", saved, err)
				}
			}
			failure := got.Error
			wantReads := int32(1)
			if test.id == "active" {
				wantReads = 2
			}
			if code == 0 || reads.Load() != wantReads || failure.ID != test.failure || failure.Phase != test.phase || failure.Outcome != test.outcome || failure.TableauJobID != test.id || failure.TableauRequestID != "req-job" || failure.Environment != "production" || failure.Site != "team-site" {
				t.Fatalf("code=%d reads=%d output=%s", code, reads.Load(), out.String())
			}
			if test.id == "missing" {
				if got.Output.Job.ID != "" {
					t.Fatal(out.String())
				}
				return
			}
			result := got.Output
			if result.Job.ID != test.id || result.Job.Status != "succeeded" || result.Job.RequestID != "req-job" || result.Environment != "production" || result.Site != "team-site" {
				t.Fatal(out.String())
			}
			if test.id == "blocked" {
				if result.ReceiptPath != "" || strings.Contains(failure.CorrectiveAction, "--receipt") || !strings.Contains(failure.CorrectiveAction, "--id blocked") || !strings.Contains(failure.CorrectiveAction, "--environment production") || !strings.Contains(failure.CorrectiveAction, "--site team-site") {
					t.Fatal(out.String())
				}
			} else if result.ReceiptPath != filepath.ToSlash(path) {
				t.Fatal(out.String())
			} else if test.id == "alias" && (!strings.Contains(failure.CorrectiveAction, receipt.ConfigPath) || strings.Contains(failure.CorrectiveAction, cfg)) {
				t.Fatal(out.String())
			} else if test.id == "conflict" || test.id == "alias-conflict" {
				if !strings.Contains(failure.CorrectiveAction, "job inspect --id "+test.id) || !strings.Contains(failure.CorrectiveAction, "--environment production") {
					t.Fatal(out.String())
				}
			} else if !strings.Contains(failure.CorrectiveAction, "--receipt") {
				t.Fatal(out.String())
			}
		})
	}
}
