package group

import (
	"context"
	"testing"
)

func TestRequestedLimitUsesBoundedProviderPages(t *testing.T) {
	for _, limit := range []int{101, 1000, 10000} {
		reader := &allInventoryReader{total: 12000}
		out, err := runGroupList(context.Background(), reader, ListInput{Limit: limit})
		if err != nil || len(out.Groups) != limit || out.Page.Limit != limit || !out.Page.MoreAvailable || reader.calls != (limit+99)/100 {
			t.Fatalf("limit=%d output=%+v calls=%d err=%v", limit, out.Page, reader.calls, err)
		}
	}
	reader := &allInventoryReader{total: 12000}
	if _, err := runGroupList(context.Background(), reader, ListInput{Limit: 10001}); err == nil || reader.calls != 0 {
		t.Fatal("invalid limit read provider")
	}
}

func TestLargeCacheWindowReadsOnceAndChecksIdentities(t *testing.T) {
	reader := &allInventoryReader{total: 12000}
	out, err := runGroupList(t.Context(), reader, ListInput{Cache: true, Limit: 10000})
	if err != nil || reader.calls != 1 || len(out.Groups) != 10000 || out.Page.NextCursor != "" || !out.Page.MoreAvailable {
		t.Fatalf("page=%+v calls=%d err=%v", out.Page, reader.calls, err)
	}
	reader = &allInventoryReader{total: 101, duplicate: true}
	if _, err := runGroupList(t.Context(), reader, ListInput{Cache: true, Limit: 101}); err == nil {
		t.Fatal("duplicate cached identities accepted")
	}
}
