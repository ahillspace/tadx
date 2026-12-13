package paging

import (
	"cmp"
	"context"
	"fmt"
	"reflect"
	"strings"

	"github.com/ahillspace/tadx/internal/value"
)

// MetadataResult retains confirmed rows and request evidence when a later page fails.
type MetadataResult[T any] struct {
	Items            []T
	Total            int
	Complete         bool
	MoreAvailable    bool
	ObservedAt       string
	TableauRequestID string
}

// MetadataRows tracks distinct rows of one resource kind across Metadata API pages.
type MetadataRows[T any] struct {
	items        []T
	byMetadataID map[string]int
	byLUID       map[string]int
}

// Len counts distinct rows before any local filtering.
func (r *MetadataRows[T]) Len() int { return len(r.items) }

// Add accepts an identical repeat without counting it again. Either identifier
// must agree with the whole row previously observed in its own namespace.
func (r *MetadataRows[T]) Add(id value.MetadataIdentity, item T) (added bool, err error) {
	if strings.TrimSpace(cmp.Or(id.MetadataID, id.LUID)) == "" {
		return false, fmt.Errorf("metadata item has no authoritative identity")
	}
	prior, ok := r.byMetadataID[id.MetadataID]
	if !ok {
		prior, ok = r.byLUID[id.LUID]
	}
	if ok {
		if !reflect.DeepEqual(r.items[prior], item) {
			return false, fmt.Errorf("conflicting duplicate metadata identity")
		}
		return false, nil
	}
	if r.byMetadataID == nil {
		r.byMetadataID = make(map[string]int)
		r.byLUID = make(map[string]int)
	}
	if id.MetadataID != "" {
		r.byMetadataID[id.MetadataID] = len(r.items)
	}
	if id.LUID != "" {
		r.byLUID[id.LUID] = len(r.items)
	}
	r.items = append(r.items, item)
	return true, nil
}

// CollectMetadata traverses bounded metadata pages and preserves confirmed partial results.
// Callers own request selectors, user-facing bounds, and error and output projections.
func CollectMetadata[T any](ctx context.Context, limit int, read func(context.Context, int, string) (value.MetadataPage[T], error), identity func(T) value.MetadataIdentity) (result MetadataResult[T], err error) {
	rows := MetadataRows[T]{items: []T{}}
	defer func() { result.Items = rows.items }()
	cursor := ""
	seen := map[string]bool{}
	var coverage MetadataCoverage
	for pageNumber := 0; pageNumber < 1000; pageNumber++ {
		size := min(100, limit-rows.Len())
		page, err := read(ctx, size, cursor)
		if err != nil {
			return result, err
		}
		result.ObservedAt = page.ObservedAt
		result.TableauRequestID = page.TableauRequestID
		if len(page.Items) > size || page.Total < 0 {
			return result, fmt.Errorf("inconsistent metadata page")
		}
		for _, item := range page.Items {
			if _, err := rows.Add(identity(item), item); err != nil {
				return result, err
			}
		}
		result.Total = page.Total
		if err := coverage.Page(page.Total, rows.Len(), page.NextCursor == ""); err != nil {
			return result, err
		}
		result.Complete = page.Complete && page.NextCursor == ""
		result.MoreAvailable = page.NextCursor != "" || !page.Complete
		if page.NextCursor == "" {
			return result, nil
		}
		if seen[page.NextCursor] {
			return result, fmt.Errorf("repeated metadata continuation")
		}
		seen[page.NextCursor] = true
		if rows.Len() >= limit {
			return result, nil
		}
		cursor = page.NextCursor
	}
	return result, fmt.Errorf("metadata traversal exceeded page bound")
}
