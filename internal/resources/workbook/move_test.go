package workbook_test

import (
	"context"
	"errors"
	"strings"
	"testing"

	workbookops "github.com/ahillspace/tadx/actions/workbook"
	"github.com/ahillspace/tadx/internal/errs"
	"github.com/ahillspace/tadx/internal/identity"
	resource "github.com/ahillspace/tadx/internal/resources/workbook"
	wb "github.com/ahillspace/tadx/internal/tableau/workbook"
)

type moveClient struct {
	projectFilterInventoryClient
	late bool
}

func (c *moveClient) Get(ctx context.Context, id string) (wb.Workbook, error) {
	if c.late {
		c.pages[2].Items[0].ProjectLUID = "dst"
	}
	return c.client.Get(ctx, id)
}

func (c *moveClient) MoveWorkbook(context.Context, string, string) (workbookops.MoveResult, error) {
	panic("unexpected move")
}

func TestNamedWorkbookMoveScansOncePerPhase(t *testing.T) {
	source := wb.Workbook{LUID: "wb", Name: "Sales", ProjectLUID: "src"}
	for _, tc := range []struct {
		name, destination string
		first, last       wb.Workbook
		execute           bool
		wantErr           string
	}{
		{"replayed source", "dst", source, source, false, "workbook.move.resolve"},
		{"clear", "dst", source, wb.Workbook{LUID: "other", Name: "sales", ProjectLUID: "src"}, false, ""},
		{"later collision", "dst", source, wb.Workbook{LUID: "other", Name: "SALES", ProjectLUID: "dst"}, false, "workbook.move.collision"},
		{"new collision", "dst", source, wb.Workbook{LUID: "other", Name: "sales", ProjectLUID: "src"}, true, "workbook.move.collision"},
		{"same project", "src", source, wb.Workbook{Name: "sales"}, false, ""},
		{"missing destination", "missing", source, wb.Workbook{Name: "sales"}, false, "workbook.move.project"},
		{"ambiguous source", "missing", source, wb.Workbook{LUID: "other", Name: "Sales", ProjectLUID: "src"}, false, "workbook.move.resolve"},
		{"conflicting folded name first", "dst", wb.Workbook{LUID: "wb", Name: "sales", ProjectLUID: "src"}, source, false, "workbook.move.resolve"},
		{"conflicting exact identity", "dst", source, wb.Workbook{LUID: "wb", Name: "Sales", ProjectLUID: "dst"}, false, "workbook.move.resolve"},
		{"conflicting identity", "dst", source, wb.Workbook{LUID: "wb", Name: "sales", ProjectLUID: "dst"}, false, "workbook.move.resolve"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			gets := 0
			c := &moveClient{late: tc.execute}
			c.client = client{
				getCalls:  &gets,
				workbooks: map[string]wb.Workbook{"wb": source},
				projectPages: map[int]wb.ProjectPage{1: {
					Page:  wb.Page{Number: 1, Size: 2, Total: 2},
					Items: []wb.Project{{LUID: "src", Name: "A"}, {LUID: "dst", Name: "B"}},
				}},
			}
			c.pages = map[int]wb.WorkbookPage{
				1: {Page: wb.Page{Number: 1, Size: 1, Total: 2}, Items: []wb.Workbook{tc.first}},
				2: {Page: wb.Page{Number: 2, Size: 1, Total: 2}, Items: []wb.Workbook{tc.last}},
			}
			in := workbookops.MoveInput{
				Environment: "dev", Site: "site",
				WorkbookSelector: identity.Selector{Name: "Sales", ProjectPath: "A"},
				ProjectSelector:  identity.Selector{LUID: identity.LUID(tc.destination)},
			}
			out, err := workbookops.Move(t.Context(), resource.NewAdapter(c), c, in, !tc.execute)
			if tc.wantErr != "" {
				var op *errs.Error
				if !errors.As(err, &op) || op.ID != tc.wantErr {
					t.Fatalf("want %s, got %v", tc.wantErr, err)
				}
			} else if err != nil || out.Plan.Source.LUID != "wb" || out.Plan.NoOp != (tc.destination == "src") {
				t.Fatalf("plan=%+v err=%v", out.Plan, err)
			}
			wantGets := 0
			if tc.execute {
				wantGets = 1
			}
			if gets != wantGets || len(c.requests) != 2*(1+wantGets) {
				t.Fatalf("gets=%d pages=%d", gets, len(c.requests))
			}
			if tc.first.LUID == tc.last.LUID && tc.first.Name != tc.last.Name {
				if err == nil || !strings.Contains(err.Error(), "conflicting records") {
					t.Fatalf("missing folded-name conflict: %v", err)
				}
				// On one page the same conflict affects only the collision check.
				c.pages = map[int]wb.WorkbookPage{1: {
					Page:  wb.Page{Number: 1, Size: 2, Total: 2},
					Items: []wb.Workbook{tc.first, tc.last},
				}}
				_, err := workbookops.Move(t.Context(), resource.NewAdapter(c), c, in, true)
				var op *errs.Error
				if !errors.As(err, &op) || op.ID != "workbook.move.collision" || !strings.Contains(err.Error(), "conflicting records") {
					t.Fatalf("same-page conflict = %v", err)
				}
			}
		})
	}
}
