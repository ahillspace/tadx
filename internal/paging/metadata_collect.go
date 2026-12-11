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

// CollectMetadata traverses bounded metadata pages and preserves confirmed partial results.
// Callers own request selectors, user-facing bounds, and error and output projections.
func CollectMetadata[T any](ctx context.Context, limit int, read func(context.Context, int, string) (value.MetadataPage[T], error), identity func(T) value.MetadataIdentity) (result MetadataResult[T], err error) {
	result.Items = []T{}
	cursor := ""
	seen := map[string]bool{}
	byMetadataID := map[string]int{}
	byLUID := map[string]int{}
	var coverage MetadataCoverage
	for pageNumber := 0; pageNumber < 1000; pageNumber++ {
		size := min(100, limit-len(result.Items))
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
			id := identity(item)
			if strings.TrimSpace(cmp.Or(id.MetadataID, id.LUID)) == "" {
				return result, fmt.Errorf("metadata item has no authoritative identity")
			}
			prior, ok := byMetadataID[id.MetadataID]
			if !ok {
				prior, ok = byLUID[id.LUID]
			}
			if ok {
				if !reflect.DeepEqual(result.Items[prior], item) {
					return result, fmt.Errorf("conflicting duplicate metadata identity")
				}
				continue
			}
			if id.MetadataID != "" {
				byMetadataID[id.MetadataID] = len(result.Items)
			}
			if id.LUID != "" {
				byLUID[id.LUID] = len(result.Items)
			}
			result.Items = append(result.Items, item)
		}
		result.Total = page.Total
		if err := coverage.Page(page.Total, len(result.Items), page.NextCursor == ""); err != nil {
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
		if len(result.Items) >= limit {
			return result, nil
		}
		cursor = page.NextCursor
	}
	return result, fmt.Errorf("metadata traversal exceeded page bound")
}
