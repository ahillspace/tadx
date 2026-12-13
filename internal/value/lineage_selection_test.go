package value

import (
	"reflect"
	"slices"
	"testing"
)

func TestLineageSelectionsExpandUnionsThenApplyExclusions(t *testing.T) {
	s, err := SelectLineageTypes([]string{"artifacts", "views", "flows", "views"}, []string{"workbooks"}, false)
	if err != nil || !slices.Equal(s.Types, []string{"flows", "published-datasources", "views"}) {
		t.Fatalf("%+v %v", s, err)
	}
	s, err = SelectLineageTypes([]string{"views"}, []string{"calculations", "columns"}, true)
	if err != nil || !slices.Contains(s.Types, "column-fields") || slices.Contains(s.Types, "columns") || slices.Contains(s.Types, "calculations") {
		t.Fatalf("%+v %v", s, err)
	}
	if _, err = SelectLineageTypes(nil, []string{"sheets"}, false); err == nil {
		t.Fatal("expected unknown selector error")
	}
	a, _ := SelectLineageTypes(nil, nil, false)
	b, _ := SelectLineageTypes([]string{"all"}, nil, true)
	if !a.IsAll() || !reflect.DeepEqual(a, b) {
		t.Fatal("default selection differs from explicit all with --fields")
	}
}
func TestLineageConcreteExclusionsConstrainSheetInstances(t *testing.T) {
	s, _ := SelectLineageTypes([]string{"sheet-field-instances"}, []string{"calculations"}, false)
	if !slices.Equal(s.Types, []string{"sheet-field-instances"}) || len(s.InstanceTypes) != 8 || slices.Contains(s.InstanceTypes, "calculations") {
		t.Fatalf("%+v", s)
	}
	a, _ := SelectLineageTypes(nil, []string{"fields", "sheet-field-instances"}, false)
	b, _ := SelectLineageTypes(nil, []string{"fields"}, false)
	if !reflect.DeepEqual(a, b) || slices.Contains(a.Types, "sheet-field-instances") || len(a.InstanceTypes) != 0 {
		t.Fatalf("not equivalent: %+v %+v", a, b)
	}
}
