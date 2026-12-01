package datasource

import (
	"errors"
	"slices"
	"testing"

	"github.com/ahillspace/tadx/internal/value"
)

func TestImpactComparesCurrentSourceAndCopyAndConfirmsNamedAbsence(t *testing.T) {
	target := editTarget
	target.DatasourceLUID = "00000000-0000-4000-8000-000000000003"
	var exact []string
	reader := inspectionReader(func(kind, id, typ, name string) (value.TDSRead, error) {
		var rows []value.TDSElement
		switch typ {
		case "Column":
			role, behavior := "MEASURE", "CONTINUOUS"
			if kind == "workcopy" {
				role, behavior = "DIMENSION", "ORDINAL"
			}
			rows = []value.TDSElement{{Name: "Sales", Column: &value.TDSColumn{Caption: new("Shared"), Role: &role, Type: &behavior}}}
		case "FieldDescription":
			if name != "" {
				exact = append(exact, kind+"/"+name)
				switch name {
				case "Gone":
					return value.TDSRead{Absent: true}, nil
				case "Unavailable":
					return value.TDSRead{}, errors.New("read refused")
				}
			}
			if kind == "datasource" {
				rows = []value.TDSElement{{Name: "Gone", Description: new("")}, {Name: "Unavailable", Description: new("private")}}
			}
		case "TableDescription":
			s := "Orders"
			if kind == "workcopy" {
				s = "Orders grouped by order date"
			}
			rows = []value.TDSElement{{Name: "Sales", Description: &s}}
		}
		return value.TDSRead{Elements: rows}, nil
	})
	out, _ := CompareImpact(t.Context(), reader, target, "dev")
	if out.Complete || len(out.Differences) != 4 || len(out.Unknown) != 1 || out.Unknown[0].Name != "Unavailable" || !slices.Equal(exact, []string{"workcopy/Gone", "workcopy/Unavailable"}) {
		t.Fatalf("comparison %+v exact %v", out, exact)
	}
	if out.Differences[0].Property != "role" || out.Differences[1].Property != "type" || *out.Differences[2].Before != (EditState{"present", ""}) || out.Differences[2].After.Presence != "absent" || out.Differences[3].Category != "documentation" {
		t.Fatalf("differences %+v", out.Differences)
	}
	if len(out.FieldUse) != 2 || out.FieldUse[0].Field != "Gone" || out.FieldUse[1].Field != "Sales" || out.CopyObservedAt == "" || out.SourceObservedAt == "" {
		t.Fatalf("field review %+v", out)
	}
}

func TestImpactUsesExactScopedFieldIdentityAndRecordedPaths(t *testing.T) {
	target := editTarget
	target.DatasourceLUID = "00000000-0000-4000-8000-000000000003"
	root := value.LineageNode{MetadataID: "ds", Kind: "published_datasource", RESTLUID: target.DatasourceLUID, Name: "Orders"}
	node := func(id, kind, concrete string) value.LineageNode {
		return value.LineageNode{MetadataID: id, Kind: kind, TableauType: concrete, Name: id}
	}
	field := func(id, typ, fqn string) value.LineageNode {
		return value.LineageNode{MetadataID: id, Kind: "field", TableauType: typ, FullyQualifiedName: fqn, Name: "Shared caption"}
	}
	nodes := []value.LineageNode{
		root, field("sales", "ColumnField", "[Sales]"), field("units", "ColumnField", "[Units]"),
		field("other", "ColumnField", "[Other]"), field("a", "ColumnField", "[Duplicated]"),
		field("b", "ColumnField", "Duplicated"), field("local", "DatasourceField", "[Sales]"),
		field("calc", "CalculatedField", "[Margin]"), node("hidden", "sheet", "Sheet"),
		node("direct", "sheet", "Sheet"), node("dash", "dashboard", "Dashboard"),
		node("owner", "workbook", "Workbook"), node("connected", "workbook", "Workbook"),
		node("unrelated", "sheet", "Sheet"),
	}
	e := func(from, to, rel string) value.LineageEdge {
		return value.LineageEdge{FromMetadataID: from, ToMetadataID: to, Relationship: rel}
	}
	edges := []value.LineageEdge{
		e("ds", "sales", "contains"), e("ds", "units", "contains"), e("ds", "other", "contains"),
		e("ds", "a", "contains"), e("ds", "b", "contains"), e("ds", "owner", "downstream"),
		e("ds", "connected", "downstream"), e("sales", "local", "remote_field"),
		e("local", "calc", "references"), e("units", "calc", "references"), e("calc", "hidden", "direct_sheet"),
		e("sales", "hidden", "downstream"), e("sales", "direct", "direct_sheet"), e("other", "unrelated", "direct_sheet"),
		e("dash", "direct", "contains"), e("dash", "hidden", "contains"), e("owner", "hidden", "contains"),
		e("owner", "dash", "contains"), e("connected", "unrelated", "contains"),
	}
	for _, inventoryComplete := range []bool{true, false} {
		out := Impact{Complete: true, EditTarget: target, LineageStatus: "observed", FieldUse: []ImpactFieldUse{{Field: "Sales"}, {Field: "Duplicated"}, {Field: "Shared caption"}, {Field: "Units"}}}
		out.TraceFieldUse("ds", inventoryComplete, nodes, edges)
		if out.Complete || out.FieldUse[1].Match != "ambiguous" {
			t.Fatal("ambiguous match accepted", out)
		}
		if !inventoryComplete {
			if out.FieldUse[0].Match != "unknown" || out.Confirmed != (ImpactCounts{}) || len(out.ConnectedOnly) != 2 {
				t.Fatal("incomplete identity inventory was used", out)
			}
			continue
		}
		if out.FieldUse[0].Match != "exact" || out.FieldUse[0].MetadataID != "sales" || out.FieldUse[2].Match != "unmatched" || out.Confirmed != (ImpactCounts{1, 2, 1, 1}) || out.FieldUse[3].UseCount != 4 || len(out.ConnectedOnly) != 1 || out.ConnectedOnly[0].MetadataID != "connected" {
			t.Fatalf("identity and counts %+v", out)
		}
		i := slices.IndexFunc(out.FieldUse[0].Uses, func(use ImpactUse) bool { return use.Asset.MetadataID == "hidden" })
		if i < 0 || !slices.Equal(out.FieldUse[0].Uses[i].Path, []value.LineageEdge{e("sales", "local", "remote_field"), e("local", "calc", "references"), e("calc", "hidden", "direct_sheet")}) {
			t.Fatal("lost hidden sheet or explicit calculation path", out.FieldUse[0])
		}
		full := out.projectImpact(true)
		compact := out.projectImpact(false)
		if len(full.FieldUse[0].Uses[i].Path) != 3 || len(compact.FieldUse[0].Uses[i].Path) != 0 || compact.Confirmed != full.Confirmed {
			t.Fatal("projections changed evidence")
		}
	}
}
