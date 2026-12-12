package group

import (
	"context"
	"fmt"
	"strings"
	"testing"
)

type allInventoryReader struct {
	total, calls int
	duplicate    bool
}

func runGroupList(ctx context.Context, reader ListReader, input ListInput) (ListOutput, error) {
	if err := ValidateListInput(&input); err != nil {
		return ListOutput{}, err
	}
	if input.Cursor != "" {
		if err := ValidateListContinuation(&input); err != nil {
			return ListOutput{}, err
		}
	}
	return List(ctx, reader, input)
}

func (r *allInventoryReader) ListGroups(_ context.Context, input ListPageRequest) (ListPage, error) {
	r.calls++
	page := ListPage{Number: input.PageNumber, Size: input.PageSize, Total: r.total}
	for i := (input.PageNumber - 1) * input.PageSize; i < min(input.PageNumber*input.PageSize, r.total); i++ {
		id := fmt.Sprintf("item-%d", i)
		if r.duplicate {
			id = "duplicate"
		}
		page.Groups = append(page.Groups, Record{LUID: id})
	}
	return page, nil
}
func TestAllInventoryBoundsAndProgress(t *testing.T) {
	for _, tc := range []struct {
		total  int
		cached bool
		calls  int
	}{
		{0, false, 1}, {205, false, 3}, {10000, false, 100}, {10001, false, 100},
		{0, true, 1}, {205, true, 1}, {10000, true, 1}, {10001, true, 1},
	} {
		total := tc.total
		t.Run(fmt.Sprintf("%d/cache=%t", total, tc.cached), func(t *testing.T) {
			reader := &allInventoryReader{total: total}
			out, err := runGroupList(context.Background(), reader, ListInput{All: true, Cache: tc.cached})
			if total > 10000 {
				if err == nil || !strings.Contains(err.Error(), "10000") {
					t.Fatalf("expected bound failure: %v", err)
				}
			} else if err != nil || len(out.Groups) != total || out.Page.MoreAvailable || out.Page.NextCursor != "" {
				t.Fatalf("result=%+v err=%v", out.Page, err)
			}
			if reader.calls != tc.calls {
				t.Fatalf("requests=%d, want %d", reader.calls, tc.calls)
			}
		})
	}
	reader := &allInventoryReader{total: 205, duplicate: true}
	if _, err := runGroupList(context.Background(), reader, ListInput{All: true}); err == nil {
		t.Fatal("duplicate identities accepted")
	}
	for _, input := range []ListInput{{All: true, Limit: 1}, {All: true, Cursor: "legacy"}} {
		reader := &allInventoryReader{total: 205}
		if _, err := runGroupList(context.Background(), reader, input); err == nil || reader.calls != 0 {
			t.Fatalf("conflict accepted or read provider: %v", err)
		}
	}
}
