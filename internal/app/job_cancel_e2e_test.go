package app_test

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/ahillspace/tadx/actions/job"
	"github.com/ahillspace/tadx/internal/app"
	"github.com/ahillspace/tadx/internal/errs"
)

func TestJobCancelTerminalObservation(t *testing.T) {
	for finish, status := range []string{"succeeded", "failed", "cancelled"} {
		for _, stage := range []string{"preview", "preflight", "confirmation"} {
			t.Run(stage+"/"+status, func(t *testing.T) {
				var gets, puts atomic.Int32
				options := cancelJobFixture(t, func(w http.ResponseWriter, r *http.Request) {
					switch r.Method {
					case http.MethodGet:
						if gets.Add(1) == 1 && stage == "confirmation" {
							io.WriteString(w, runningRefresh)
							return
						}
						fmt.Fprintf(w, `<tsResponse><job id="refresh" type="RefreshExtract" progress="100" finishCode="%d"/></tsResponse>`, finish)
					case http.MethodPut:
						puts.Add(1)
						w.Header().Set("X-Tableau-Request-Id", "cancel-request")
						w.WriteHeader(http.StatusOK)
					default:
						t.Errorf("unexpected method %s", r.Method)
					}
				})
				args := []string{"job", "cancel", "--id", "refresh", "--environment", "production", "--json"}
				wantStatus := status
				if stage == "preview" {
					args = append(args, "--preview")
					wantStatus = "preview"
				}
				var out strings.Builder
				code := app.Run(t.Context(), args, &out, options)
				var result job.CancelOutput
				if stage == "confirmation" {
					if err := json.Unmarshal([]byte(out.String()), &result); err != nil || code != 0 || gets.Load() != 2 || puts.Load() != 1 || result.RequestID != "cancel-request" || result.Confirmed != (status == "cancelled") {
						t.Fatalf("confirmation code=%d GET=%d PUT=%d output=%s", code, gets.Load(), puts.Load(), out.String())
					}
					if status == "cancelled" {
						if len(result.Warnings) != 0 {
							t.Errorf("unexpected warnings: %v", result.Warnings)
						}
					} else if len(result.Warnings) != 1 || !strings.Contains(result.Warnings[0], "finished without cancellation") || strings.Contains(result.Warnings[0], "inspect") {
						t.Errorf("incorrect terminal warning: %v", result.Warnings)
					}
				} else {
					var envelope struct {
						Output job.CancelOutput
						Error  errs.Payload
					}
					if err := json.Unmarshal([]byte(out.String()), &envelope); err != nil {
						t.Fatal(err)
					}
					result = envelope.Output
					failure := envelope.Error
					if code != 1 || gets.Load() != 1 || puts.Load() != 0 || failure.ID != "job.cancel.terminal" || failure.Phase != errs.PhaseValidation || failure.Outcome != errs.OutcomeNotAttempted || result.Confirmed || result.RequestID != "" {
						t.Fatalf("preflight code=%d GET=%d PUT=%d output=%s", code, gets.Load(), puts.Load(), out.String())
					}
				}
				if result.Environment != "production" || result.Site != "team-site" || result.Status != wantStatus || result.Job.ID != "refresh" || result.Job.Status != status || result.Job.FinishCode == nil || *result.Job.FinishCode != finish {
					t.Fatalf("lost terminal observation: %s", out.String())
				}
			})
		}
	}
}

func TestJobCancelSubmissionFailure(t *testing.T) {
	for _, tc := range []struct {
		name, requestID string
		outcome         errs.Outcome
	}{
		{"denied", "denied-request", errs.OutcomeNotApplied},
		{"truncated", "truncated-request", errs.OutcomeUnknown},
		{"disconnected", "", errs.OutcomeUnknown},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var gets, puts atomic.Int32
			options := cancelJobFixture(t, func(w http.ResponseWriter, r *http.Request) {
				switch r.Method {
				case http.MethodGet:
					gets.Add(1)
					io.WriteString(w, runningRefresh)
				case http.MethodPut:
					puts.Add(1)
					if tc.name == "disconnected" {
						panic(http.ErrAbortHandler)
					}
					if tc.name == "truncated" {
						w.Header().Set("Content-Length", "500")
					}
					w.Header().Set("X-Tableau-Request-Id", tc.requestID)
					w.WriteHeader(http.StatusForbidden)
					io.WriteString(w, `<tsResponse><error code="403004"><summary>Forbidden</summary><detail>Access denied</detail></error></tsResponse>`)
				default:
					t.Errorf("unexpected method %s", r.Method)
				}
			})
			var out strings.Builder
			code := app.Run(t.Context(), []string{"job", "cancel", "--id", "refresh", "--environment", "production", "--json"}, &out, options)
			var envelope struct {
				Output job.CancelOutput
				Error  errs.Payload
			}
			if err := json.Unmarshal([]byte(out.String()), &envelope); err != nil {
				t.Fatal(err)
			}
			result, failure := envelope.Output, envelope.Error
			if code != 1 || gets.Load() != 1 || puts.Load() != 1 || result.Job.ID != "refresh" || result.Job.Status != "running" || result.Confirmed || failure.ID != "job.cancel.request" || failure.Phase != errs.PhaseSubmission || failure.Outcome != tc.outcome || failure.Retryable == nil || *failure.Retryable {
				t.Fatalf("submission code=%d GET=%d PUT=%d output=%s", code, gets.Load(), puts.Load(), out.String())
			}
			if result.RequestID != tc.requestID || failure.TableauRequestID != tc.requestID || (tc.requestID != "" && failure.UpstreamStatus != http.StatusForbidden) {
				t.Errorf("request evidence: %s", out.String())
			}
			if tc.outcome == errs.OutcomeNotApplied {
				if failure.UpstreamCode != "403004" || !strings.Contains(failure.CorrectiveAction, "Correct") {
					t.Errorf("rejection: %s", out.String())
				}
			} else if !strings.Contains(failure.CorrectiveAction, "Inspect") {
				t.Errorf("lost response: %s", out.String())
			}
		})
	}
}

const runningRefresh = `<tsResponse><job id="refresh" type="RefreshExtract" progress="35" finishCode="0"/></tsResponse>`

func cancelJobFixture(t *testing.T, handler http.HandlerFunc) app.Options {
	t.Helper()
	server := tableauFixtureServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if diagnosticSignIn(w, r) {
			return
		}
		if !strings.HasSuffix(r.URL.Path, "/sites/site-1/jobs/refresh") {
			t.Errorf("unexpected path %s", r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
			return
		}
		handler(w, r)
	}))
	t.Cleanup(server.Close)
	t.Setenv("PROD_PAT_NAME", "fixture-name")
	t.Setenv("PROD_PAT_SECRET", "fixture-secret")
	config := writePhaseOneConfigWithSite(t, server.URL, "team-site")
	return withSiteMutationConsent(t, app.Options{ConfigPath: config, HTTPClient: server.Client()}, true)
}
