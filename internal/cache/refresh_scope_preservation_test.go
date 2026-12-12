package cache

import (
	"context"
	"reflect"
	"testing"
	"time"
)

func TestRefreshPreservesIndependentResourceKindsAndFreshness(t *testing.T) {
	ctx := context.Background()
	old := time.Date(2026, 9, 1, 0, 0, 0, 0, time.UTC)
	store := NewStore(t.TempDir(), func() time.Time { return old.Add(48 * time.Hour) })
	kinds := []string{"datasource_schema", "pulse_definition", "pulse_metric", "pulse_follower"}
	before := map[string]ResourceResult{}
	for _, kind := range kinds {
		if err := store.UpsertResources(ctx, []ResourceEntry{{Environment: "dev", Site: "site", Kind: kind, LUID: "id", Name: "Saved", Payload: []byte(`{"saved":true}`), Coverage: "detail", ObservedAt: old}}); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := store.ReplaceResourceScope(ctx, ResourceScopeReplacement{Environment: "dev", Site: "site", Kind: "workbook", GeneratedAt: old, Source: "tableau-rest", Entries: []ResourceEntry{{LUID: "workbook", Name: "Workbook", ProjectLUID: "project", Coverage: "summary", ObservedAt: old}}}); err != nil {
		t.Fatal(err)
	}
	kinds = append(kinds, "workbook")
	for _, kind := range kinds {
		result, err := store.ReadResources(ctx, ResourceQuery{Environment: "dev", Site: "site", Kind: kind, Limit: 10})
		if err != nil {
			t.Fatal(err)
		}
		before[kind] = result
	}
	writer, err := store.BeginRefreshGeneration(ctx, GenerationMetadata{Environment: "dev", Site: "site", GeneratedAt: old.Add(48 * time.Hour), Source: "tableau-rest", RequestedScopes: []string{"projects"}})
	if err != nil {
		t.Fatal(err)
	}
	defer writer.Rollback()
	if err := writer.WriteBatch(ctx, Batch{Scope: "projects", Columns: batchColumns["projects"], Rows: [][]any{{"project", "Project", "", "", "", `{}`}}}); err != nil {
		t.Fatal(err)
	}
	if err := writer.CompleteScopes(ctx, []string{"projects"}); err != nil {
		t.Fatal(err)
	}
	if _, err := writer.Publish(ctx); err != nil {
		t.Fatal(err)
	}
	for _, kind := range kinds {
		result, err := store.ReadResources(ctx, ResourceQuery{Environment: "dev", Site: "site", Kind: kind, Limit: 10})
		if err != nil {
			t.Errorf("%s disappeared: %v", kind, err)
			continue
		}
		if !reflect.DeepEqual(result, before[kind]) {
			t.Errorf("%s changed freshness or data: before %#v after %#v", kind, before[kind], result)
		}
	}
}

func TestOlderCollectionsCannotReplaceNewerCompleteList(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 9, 1, 0, 0, 0, 0, time.UTC)
	store := NewStore(t.TempDir(), func() time.Time { return now })
	older := now.Add(-time.Nanosecond)
	scopes := []string{"projects"}
	writer, err := store.BeginRefreshGeneration(ctx, GenerationMetadata{Environment: "dev", Site: "site", GeneratedAt: older, Source: "tableau-rest", RequestedScopes: scopes})
	if err != nil {
		t.Fatal(err)
	}
	defer writer.Rollback()
	if err := writer.CompleteScopes(ctx, scopes); err != nil {
		t.Fatal(err)
	}
	list := ResourceScopeReplacement{Environment: "dev", Site: "site", Kind: "project", GeneratedAt: now, Source: "tableau-rest", Entries: []ResourceEntry{{LUID: "new", Name: "New"}}}
	published, err := store.ReplaceResourceScope(ctx, list)
	if err != nil {
		t.Fatal(err)
	}
	list.GeneratedAt = older
	list.Entries = nil
	if _, err := store.ReplaceResourceScope(ctx, list); err == nil {
		t.Error("older list reported success")
	}
	if _, err := writer.Publish(ctx); err == nil {
		t.Error("older refresh reported success")
	}
	rows, err := store.ReadResources(ctx, ResourceQuery{Environment: "dev", Site: "site", Kind: "project", Limit: 10})
	if err != nil {
		t.Fatal(err)
	}
	if rows.GenerationID != published.GenerationID || len(rows.Entries) != 1 || rows.Entries[0].LUID != "new" || rows.Coverage != "complete" {
		t.Errorf("project inventory regressed: %#v", rows)
	}
}

func TestFilteredCollectionOrder(t *testing.T) {
	ctx := t.Context()
	now := time.Date(2026, 9, 1, 0, 0, 0, 0, time.UTC)
	older := now.Add(-time.Nanosecond)
	query := ResourceQuery{Environment: "dev", Kind: "project", Limit: 10}
	entry := ResourceEntry{Environment: "dev", Kind: "project", LUID: "a", Name: "New", Coverage: "summary", ObservedAt: now}
	list := ResourceScopeReplacement{Environment: "dev", Kind: "project", GeneratedAt: now, Source: "tableau-rest"}
	t.Run("removed by empty list", func(t *testing.T) {
		store := NewStore(t.TempDir(), nil)
		published, err := store.ReplaceResourceScope(ctx, list)
		if err != nil {
			t.Fatal(err)
		}
		stale := entry
		stale.ObservedAt = older
		if err := store.UpsertResources(ctx, []ResourceEntry{stale}); err == nil {
			t.Error("older filtered list reported success")
		}
		rows, err := store.ReadResources(ctx, query)
		if err != nil || rows.GenerationID != published.GenerationID || rows.Coverage != "complete" || rows.Total != 0 {
			t.Fatalf("empty snapshot changed: %+v, %v", rows, err)
		}
	})
	t.Run("newer filtered row", func(t *testing.T) {
		store := NewStore(t.TempDir(), nil)
		if err := store.UpsertResources(ctx, []ResourceEntry{entry}); err != nil {
			t.Fatal(err)
		}
		stale := entry
		stale.ObservedAt, stale.Name = older, "Old"
		extra := stale
		extra.LUID = "b"
		if err := store.UpsertResources(ctx, []ResourceEntry{extra, stale}); err == nil {
			t.Error("older filtered list reported success")
		}
		complete := list
		complete.GeneratedAt = older
		if _, err := store.ReplaceResourceScope(ctx, complete); err == nil {
			t.Error("older complete list reported success")
		}
		rows, err := store.ReadResources(ctx, query)
		if err != nil || rows.Coverage != "partial" || len(rows.Entries) != 1 || rows.Entries[0].Name != "New" {
			t.Fatalf("filtered inventory changed: %+v, %v", rows, err)
		}
	})
}
