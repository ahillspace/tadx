package metadataassets

import (
	"context"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"
)

func TestLabelCategoryInventoryRetriesAndReauthorizes(t *testing.T) {
	categories, values := 0, 0
	c := fixtureClient(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/3.29/sites/site-1/labelCategories":
			categories++
			if categories == 1 {
				io.WriteString(w, `<tsResponse><labelCategoryList><labelCategory name="Custom"/><labelCategory name="Custom" description="Other"/></labelCategoryList></tsResponse>`)
				return
			}
			io.WriteString(w, `<tsResponse><labelCategoryList><labelCategory name="Custom"/></labelCategoryList></tsResponse>`)
		case "/api/3.29/sites/site-1/labelValues":
			values++
			if values == 1 {
				w.WriteHeader(http.StatusForbidden)
				return
			}
			io.WriteString(w, `<tsResponse><labelValueList><labelValue name="Warning" category="Custom" internal="false" elevatedDefault="true" builtIn="false"/></labelValueList></tsResponse>`)
		default:
			t.Errorf("unexpected %s", r.URL)
		}
	})
	reader := c.NewLabelCategoryInventory()
	ctx := t.Context()
	if _, err := reader.GetLabelCategory(ctx, "Custom"); err == nil || !strings.Contains(err.Error(), "conflicting duplicate identity") {
		t.Fatalf("conflict: %v", err)
	}
	if got, err := reader.GetLabelCategory(ctx, "Custom"); err != nil || got.Name != "Custom" {
		t.Fatalf("retry: %+v %v", got, err)
	}
	if _, err := reader.LabelCategoryHasValues(ctx, "Custom"); err == nil {
		t.Fatal("accepted denied inventory")
	}
	if occupied, err := reader.LabelCategoryHasValues(ctx, "Custom"); err != nil || !occupied {
		t.Fatalf("retry: %v %v", occupied, err)
	}
	if occupied, err := reader.LabelCategoryHasValues(ctx, "custom"); err != nil || occupied {
		t.Fatalf("non-exact membership: %v %v", occupied, err)
	}
	canceled, cancel := context.WithCancel(ctx)
	cancel()
	if _, err := reader.GetLabelCategory(canceled, "Custom"); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled lookup: %v", err)
	}
	if _, err := reader.LabelCategoryHasValues(canceled, "Custom"); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled membership: %v", err)
	}
	c.checkCapability = func(id string) error { return errors.New(id) }
	if _, err := reader.GetLabelCategory(ctx, "Custom"); err == nil || err.Error() != "admin.label.category.inspect" {
		t.Fatalf("lookup authorization: %v", err)
	}
	if _, err := reader.LabelCategoryHasValues(ctx, "Custom"); err == nil || err.Error() != "admin.label.value.list" {
		t.Fatalf("membership authorization: %v", err)
	}
	if categories != 2 || values != 2 {
		t.Fatalf("reads: categories=%d values=%d", categories, values)
	}
}
