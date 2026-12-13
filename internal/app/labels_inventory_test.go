package app_test

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"sync/atomic"
	"testing"

	"github.com/ahillspace/tadx/internal/app"
	"github.com/ahillspace/tadx/internal/contentbatch"
)

func TestLabelCategoryBatchInventory(t *testing.T) {
	var categories, values atomic.Int32
	s := tableauFixtureServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if catalogMetadataSignIn(w, r) {
			return
		}
		switch r.Method + " " + r.URL.Path {
		case "GET /api/3.29/sites/site-1/labelCategories":
			categories.Add(1)
			io.WriteString(w, `<tsResponse><labelCategoryList><labelCategory name="Empty"/><labelCategory name="Custom"/></labelCategoryList></tsResponse>`)
		case "GET /api/3.29/sites/site-1/labelValues":
			values.Add(1)
			io.WriteString(w, "<tsResponse><labelValueList>"+valueFixture+"</labelValueList></tsResponse>")
		default:
			t.Errorf("unexpected %s %s", r.Method, r.URL)
			w.WriteHeader(500)
		}
	}))
	defer s.Close()
	opts := catalogMetadataOptions(t, s, false)
	for _, tc := range []struct {
		verb       string
		names      []string
		statuses   []string
		wantValues int32
	}{
		{"inspect", []string{"Custom", "custom", "Empty"}, []string{"succeeded", "failed", "succeeded"}, 0},
		{"delete", []string{"missing", "custom"}, []string{"failed", "failed"}, 0},
		{"delete", []string{"Empty", "missing", "Custom"}, []string{"succeeded", "failed", "failed"}, 1},
	} {
		args := []string{"admin", "label-category", tc.verb, "--env", "production", "--json"}
		if tc.verb == "delete" {
			args = append(args, "--preview")
		}
		for _, name := range tc.names {
			args = append(args, "--name", name)
		}
		for range 2 {
			var out bytes.Buffer
			code := app.Run(t.Context(), args, &out, opts)
			var batch contentbatch.Output
			if code != 1 || json.Unmarshal(out.Bytes(), &batch) != nil || len(batch.Items) != len(tc.names) {
				t.Fatalf("code=%d %s", code, &out)
			}
			for i, item := range batch.Items {
				if item.Selector != "name="+tc.names[i] || item.Status != tc.statuses[i] {
					t.Fatalf("unexpected row %d: %s", i, &out)
				}
			}
			if gotCategories, gotValues := categories.Swap(0), values.Swap(0); gotCategories != 1 || gotValues != tc.wantValues {
				t.Errorf("%v: category GETs=%d value GETs=%d", args, gotCategories, gotValues)
			}
		}
	}
}

func TestLabelCategoryDeleteRechecksInventory(t *testing.T) {
	categories := 0
	s := tableauFixtureServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if catalogMetadataSignIn(w, r) {
			return
		}
		switch r.Method + " " + r.URL.Path {
		case "GET /api/3.29/sites/site-1/labelCategories":
			categories++
			fmt.Fprintf(w, `<tsResponse><labelCategoryList><labelCategory name="Empty" description="Revision %d"/></labelCategoryList></tsResponse>`, categories)
		case "GET /api/3.29/sites/site-1/labelValues":
			io.WriteString(w, `<tsResponse><labelValueList/></tsResponse>`)
		default:
			t.Errorf("unexpected %s %s", r.Method, r.URL)
			w.WriteHeader(500)
		}
	}))
	defer s.Close()
	var out bytes.Buffer
	code := app.Run(t.Context(), []string{"admin", "label-category", "delete", "--name", "Empty", "--env", "production", "--json"}, &out, catalogMetadataOptions(t, s, true))
	if code != 1 || categories != 2 || !bytes.Contains(out.Bytes(), []byte(`"admin.label.category.delete.conflict"`)) {
		t.Fatalf("code=%d categories=%d %s", code, categories, &out)
	}
}
