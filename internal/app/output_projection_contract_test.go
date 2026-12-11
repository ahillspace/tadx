package app

import (
	"bytes"
	"context"
	"encoding/json"
	"reflect"
	"testing"

	authops "github.com/ahillspace/tadx/actions/auth"
	catalogread "github.com/ahillspace/tadx/actions/catalog/read"
	envupdate "github.com/ahillspace/tadx/actions/env/profile"
	jobactions "github.com/ahillspace/tadx/actions/job"
	"github.com/ahillspace/tadx/internal/output"
	"github.com/ahillspace/tadx/internal/toon"
	"github.com/ahillspace/tadx/internal/value"
)

func TestCrossFamilyProjectionEncodingContracts(t *testing.T) {
	for name, result := range map[string]any{
		"auth":   authops.CheckOutput{Status: "authenticated", Environment: "dev", SiteContentURL: "site", UserLUID: "user"},
		"env":    envupdate.UpdateOutput{Status: "updated", Profile: envupdate.UpdateProfile{Alias: "dev", ServerURL: "https://example.invalid", SiteContentURL: "site"}, ChangedFields: []string{"site_content_url"}},
		"table":  catalogread.TableInspectOutput{Status: "inspected", Environment: "dev", Site: "site", Item: &value.MetadataTable{MetadataIdentity: value.MetadataIdentity{LUID: "table-1"}, Database: value.MetadataIdentity{LUID: "database-1"}}},
		"column": catalogread.ColumnInspectOutput{Status: "inspected", Environment: "dev", Site: "site", Item: &value.MetadataColumn{MetadataIdentity: value.MetadataIdentity{LUID: "column-1"}, Table: value.MetadataIdentity{LUID: "table-1"}}},
		"job":    jobactions.InspectOutput{Status: "running", Environment: "dev", Site: "site", Job: value.JobStatus{ID: "job-1", Status: "running"}},
	} {
		t.Run(name, func(t *testing.T) {
			var compact map[string]any
			for _, full := range []bool{false, true} {
				var expected any
				for _, asJSON := range []bool{false, true} {
					var out bytes.Buffer
					if err := output.RenderWithOptions(&out, result, output.Options{Full: full, JSON: asJSON}); err != nil {
						t.Fatal(err)
					}
					var decoded any
					var err error
					if asJSON {
						err = json.Unmarshal(out.Bytes(), &decoded)
					} else {
						decoded, err = toon.Decode(out.Bytes())
					}
					if err != nil {
						t.Fatal(err)
					}
					encoded, err := json.Marshal(decoded)
					if err != nil {
						t.Fatal(err)
					}
					var normalized map[string]any
					if err := json.Unmarshal(encoded, &normalized); err != nil {
						t.Fatal(err)
					}
					if asJSON && !reflect.DeepEqual(expected, normalized) {
						t.Fatalf("JSON changes semantics: %v != %v", expected, normalized)
					}
					expected = normalized
					if _, duplicate := normalized["parent"]; duplicate {
						t.Errorf("redundant catalog parent: %s", out.String())
					}
					if name == "table" || name == "column" {
						parent := "database"
						if name == "column" {
							parent = "table"
						}
						if _, ok := normalized["item"].(map[string]any)[parent].(map[string]any); !ok {
							t.Errorf("missing nested parent: %s", out.String())
						}
					}
					if !full {
						compact = normalized
					} else {
						for _, key := range []string{"status", "environment", "site", "item", "job"} {
							if before, ok := compact[key]; ok {
								if reflect.TypeOf(before) != reflect.TypeOf(normalized[key]) {
									t.Errorf("%s changes type between compact and full", key)
								}
							}
						}
					}
				}
			}
		})
	}
}

type tableProjectionReader struct {
	item                  value.MetadataTable
	observedAt, requestID string
	calls                 int
}

func (r *tableProjectionReader) GetTable(context.Context, string) (value.MetadataTable, error) {
	r.calls++
	return r.item, nil
}

func (r *tableProjectionReader) DiscoverTables(context.Context, value.MetadataQuery) (value.MetadataPage[value.MetadataTable], error) {
	r.calls++
	return value.MetadataPage[value.MetadataTable]{Items: []value.MetadataTable{r.item}, Complete: true, ObservedAt: r.observedAt, TableauRequestID: r.requestID}, nil
}

func TestTableInspectProjection(t *testing.T) {
	empty := ""
	metadata := catalogread.TableInspectInput{MetadataID: "meta"}
	for _, tc := range []struct {
		name                  string
		input                 catalogread.TableInspectInput
		description           *string
		observedAt, requestID string
	}{
		{"rest", catalogread.TableInspectInput{ID: "table"}, nil, "", ""},
		{"metadata without provenance", metadata, &empty, "", ""},
		{"observation only", metadata, nil, "2026-01-01T00:00:00Z", ""},
		{"request only", metadata, &empty, "", "request"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := &tableProjectionReader{
				item:       value.MetadataTable{MetadataIdentity: value.MetadataIdentity{LUID: "table", MetadataID: "meta"}, Description: tc.description, TagsObserved: true},
				observedAt: tc.observedAt, requestID: tc.requestID,
			}
			result, err := catalogread.InspectTable(t.Context(), r, tc.input)
			if err != nil {
				t.Fatal(err)
			}
			for _, full := range []bool{false, true} {
				for _, asJSON := range []bool{false, true} {
					var out bytes.Buffer
					if err := output.RenderWithOptions(&out, result, output.Options{JSON: asJSON, Full: full, SavedResult: true}); err != nil {
						t.Fatal(err)
					}
					var decoded any
					if asJSON {
						err = json.Unmarshal(out.Bytes(), &decoded)
					} else {
						decoded, err = toon.Decode(out.Bytes())
					}
					if err != nil {
						t.Fatal(err)
					}
					got := decoded.(map[string]any)
					item := got["item"].(map[string]any)
					var wantDescription any
					if tc.description != nil {
						wantDescription = *tc.description
					}
					if d, ok := item["description"]; !ok || d != wantDescription || item["tags_observed"] != true {
						t.Errorf("incorrect table observation: %s", out.String())
					}
					wantHint := ""
					if !full && (tc.observedAt != "" || tc.requestID != "") {
						wantHint = "tadx last --full"
						if asJSON {
							wantHint += " --json"
						}
					}
					for key, want := range map[string]string{"details": wantHint, "observed_at": tc.observedAt, "tableau_request_id": tc.requestID} {
						if !full && key != "details" {
							want = ""
						}
						if v, ok := got[key]; ok != (want != "") || ok && v != want {
							t.Errorf("unexpected %s (full=%t): %s", key, full, out.String())
						}
					}
				}
			}
			if r.calls != 1 {
				t.Errorf("got %d table reads", r.calls)
			}
		})
	}
}
