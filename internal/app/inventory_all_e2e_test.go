package app_test

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"testing"

	"github.com/ahillspace/tadx/internal/app"
)

func TestInventoryAllThroughCLI(t *testing.T) {
	for _, test := range []struct {
		kind  string
		total int
	}{
		{"workbook", 205}, {"datasource", 205}, {"flow", 205},
		{"project", 205}, {"user", 205}, {"group", 205}, {"group", 0},
	} {
		kind := test.kind
		t.Run(fmt.Sprintf("%s-%d", kind, test.total), func(t *testing.T) {
			server := tableauFixtureServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if strings.HasSuffix(r.URL.Path, "/auth/signin") {
					_, _ = io.WriteString(w, `{"credentials":{"token":"test-session-token","site":{"id":"site-1"},"user":{"id":"user-1"}}}`)
					return
				}
				resource := kind
				total := test.total
				if strings.HasSuffix(r.URL.Path, "/projects") && kind != "project" {
					resource = "project"
					total = 1
				}
				if resource == kind {
					w.Header().Set("X-Tableau-Request-Id", kind+"-request")
				}
				size, _ := strconv.Atoi(r.URL.Query().Get("pageSize"))
				if size == 0 {
					size = 1000
				}
				page, _ := strconv.Atoi(r.URL.Query().Get("pageNumber"))
				if page == 0 {
					page = 1
				}
				_, _ = fmt.Fprintf(w, `<tsResponse><pagination pageNumber="%d" pageSize="%d" totalAvailable="%d"/><%ss>`, page, size, total, resource)
				for i := (page - 1) * size; i < min(page*size, total); i++ {
					_, _ = fmt.Fprintf(w, `<%s id="%s-%03d" name="Item %03d" siteRole="Viewer" type="hyper" fileType="tflx"><project id="project-000"/><owner id="user-1"/></%s>`, resource, resource, i, i, resource)
				}
				_, _ = fmt.Fprintf(w, `</%ss></tsResponse>`, resource)
			}))
			defer server.Close()
			options := cacheResilienceOptions(t, server)
			root := "content"
			if kind == "user" || kind == "group" {
				root = "admin"
			}
			for _, cached := range []bool{false, true} {
				args := []string{root, kind, "list", "--environment", "production", "--all", "--full"}
				if cached {
					args = append(args, "--cache")
				}
				var out strings.Builder
				exit := app.Run(context.Background(), args, &out, options)
				if exit != 0 || !strings.Contains(out.String(), fmt.Sprintf("returned: %d", test.total)) || !strings.Contains(out.String(), "more_available: false") || strings.Contains(out.String(), "next_cursor") {
					t.Fatalf("args=%v exit=%d output=%s", args, exit, out.String())
				}
				if !cached && !strings.Contains(out.String(), "tableau_request_id: "+kind+"-request") {
					t.Fatalf("args=%v missing inventory request ID", args)
				}
			}
		})
	}
}
