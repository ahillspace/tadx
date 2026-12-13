package app_test

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"

	groupops "github.com/ahillspace/tadx/actions/admin/group"
	permissioninspect "github.com/ahillspace/tadx/actions/admin/permission/inspect"
	"github.com/ahillspace/tadx/internal/app"
	"github.com/ahillspace/tadx/internal/errs"
)

func TestGroupInspectSharesInventoryAndKeepsMembershipFailures(t *testing.T) {
	var pages, denied, empty atomic.Int32
	server := tableauFixtureServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if diagnosticSignIn(w, r) {
			return
		}
		switch r.URL.Path {
		case "/api/3.29/sites/site-1/groups":
			pages.Add(1)
			number := r.URL.Query().Get("pageNumber")
			start, end := 1, 1000
			if number == "2" {
				start, end = 1001, 1001
			}
			fmt.Fprintf(w, `<tsResponse><pagination pageNumber="%s" pageSize="1000" totalAvailable="1001"/><groups>`, number)
			for i := start; i <= end; i++ {
				fmt.Fprintf(w, `<group id="g%d" name="G%d"/>`, i, i)
			}
			fmt.Fprint(w, `</groups></tsResponse>`)
		case "/api/3.29/sites/site-1/groups/g1/users":
			denied.Add(1)
			w.Header().Set("X-Tableau-Request-Id", "members-denied")
			w.WriteHeader(http.StatusForbidden)
		case "/api/3.29/sites/site-1/groups/g1001/users":
			empty.Add(1)
			fmt.Fprint(w, `<tsResponse><pagination pageNumber="1" pageSize="1000" totalAvailable="0"/><users/></tsResponse>`)
		default:
			t.Errorf("unexpected request %s", r.URL)
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer server.Close()
	opts := diagnosticOptions(t, server)
	args := []string{"admin", "group", "inspect", "--environment", "test", "--json", "--full", "--members"}
	for run := int32(1); run <= 2; run++ {
		var out bytes.Buffer
		code := app.Run(t.Context(), append(args, "--id", "g1", "--id", "missing", "--id", "g1001"), &out, opts)
		var batch struct {
			Items []struct {
				Result *groupops.InspectFullResult
				Error  *errs.Payload
			}
		}
		if err := json.Unmarshal(out.Bytes(), &batch); err != nil || code != 1 || len(batch.Items) != 3 {
			t.Fatalf("code=%d err=%v output=%s", code, err, out.String())
		}
		failed, missing, ok := batch.Items[0], batch.Items[1], batch.Items[2]
		if failed.Result == nil || failed.Result.Status != "partial" || failed.Result.Group.LUID != "g1" || failed.Result.Group.Name != "G1" || failed.Result.Group.Members != nil ||
			failed.Error == nil || failed.Error.Failed != "group.members" || failed.Error.UpstreamStatus != 403 || failed.Error.TableauRequestID != "members-denied" || failed.Error.CorrectiveAction == "" {
			t.Fatalf("lost membership evidence: %s", out.String())
		}
		if missing.Result != nil || missing.Error == nil || missing.Error.Failed == "group.members" || ok.Error != nil || ok.Result == nil || ok.Result.Group.LUID != "g1001" || ok.Result.Group.Members == nil || len(ok.Result.Group.Members) != 0 {
			t.Fatalf("unexpected resolution or empty membership result: %s", out.String())
		}
		if pages.Load() != 2*run || denied.Load() != run || empty.Load() != run {
			t.Fatalf("run %d pages=%d denied=%d empty=%d", run, pages.Load(), denied.Load(), empty.Load())
		}
	}
	var out bytes.Buffer
	var single struct {
		Output groupops.InspectFullResult
		Error  errs.Payload
	}
	code := app.Run(t.Context(), append(args, "--name", "G1"), &out, opts)
	if err := json.Unmarshal(out.Bytes(), &single); err != nil || code != 1 || single.Output.Group.LUID != "g1" || single.Output.Group.Members != nil || single.Error.Failed != "group.members" {
		t.Fatalf("code=%d err=%v output=%s", code, err, out.String())
	}
}

func TestPermissionInspectSharesOnlyMatchingCollections(t *testing.T) {
	var workbooks, datasources atomic.Int32
	server := tableauFixtureServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if diagnosticSignIn(w, r) {
			return
		}
		switch r.URL.Path {
		case "/api/3.29/sites/site-1/projects/p1/default-permissions/workbooks":
			w.Header().Set("X-Tableau-Request-Id", fmt.Sprintf("workbooks-%d", workbooks.Add(1)))
		case "/api/3.29/sites/site-1/projects/p1/default-permissions/datasources":
			w.Header().Set("X-Tableau-Request-Id", fmt.Sprintf("datasources-%d", datasources.Add(1)))
		default:
			t.Errorf("unexpected request %s", r.URL)
			w.WriteHeader(http.StatusNotFound)
			return
		}
		fmt.Fprint(w, `<tsResponse><permissions><granteeCapabilities><user id="u1"/><capabilities><capability name="Read" mode="Allow"/><capability name="Write" mode="Deny"/></capabilities></granteeCapabilities></permissions></tsResponse>`)
	}))
	defer server.Close()
	path := filepath.Join(t.TempDir(), "inspect.json")
	if err := os.WriteFile(path, []byte(`{"items":[{"default-for":"workbooks","capability":"Read"},{"default-for":"workbooks","capability":"Write"},{"default-for":"datasources","capability":"Read"}]}`), 0600); err != nil {
		t.Fatal(err)
	}
	opts := diagnosticOptions(t, server)
	args := []string{"admin", "permission", "inspect", "--environment", "test", "--kind", "project", "--id", "p1", "--batch-file", path, "--json", "--full"}
	for run := int32(1); run <= 2; run++ {
		var out bytes.Buffer
		code := app.Run(t.Context(), args, &out, opts)
		var batch struct {
			Items []struct{ Result permissioninspect.FullResult }
		}
		if err := json.Unmarshal(out.Bytes(), &batch); err != nil || code != 0 || len(batch.Items) != 3 {
			t.Fatalf("code=%d err=%v output=%s", code, err, out.String())
		}
		for index, capability := range []string{"Read", "Write", "Read"} {
			result := batch.Items[index].Result
			want := fmt.Sprintf("workbooks-%d", run)
			if index == 2 {
				want = fmt.Sprintf("datasources-%d", run)
			}
			if result.RequestID != want || len(result.Permissions.Rules) != 1 || result.Permissions.Rules[0].Capability != capability {
				t.Fatalf("item %d: %+v", index, result)
			}
		}
		if workbooks.Load() != run || datasources.Load() != run {
			t.Fatalf("run %d workbooks=%d datasources=%d", run, workbooks.Load(), datasources.Load())
		}
	}
}
