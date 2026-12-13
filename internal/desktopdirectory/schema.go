package desktopdirectory

import (
	"cmp"
	"context"
	"errors"
	"strings"
)

type schemaIdentity struct {
	LUID string `json:"luid,omitempty"`
	Name string `json:"name"`
}

type schemaFieldView struct {
	Name          string   `json:"name"`
	Table         string   `json:"table,omitempty"`
	UpstreamTable string   `json:"upstreamTable,omitempty"`
	Folder        string   `json:"folder,omitempty"`
	Role          string   `json:"role,omitempty"`
	DataType      string   `json:"dataType,omitempty"`
	Type          string   `json:"type,omitempty"`
	SemanticRole  string   `json:"semanticRole,omitempty"`
	DefaultFormat string   `json:"defaultFormat,omitempty"`
	Aggregation   string   `json:"aggregation,omitempty"`
	Formula       string   `json:"formula,omitempty"`
	Description   string   `json:"description,omitempty"`
	Hidden        bool     `json:"hidden,omitempty"`
	References    []string `json:"references,omitempty"`
	Sheets        []string `json:"sheets,omitempty"`
	Upstream      []string `json:"upstream,omitempty"`
	Tags          []string `json:"tags,omitempty"`
}

type schemaFieldRecord struct {
	Label       string `json:"label"`
	Caption     string `json:"caption"`
	Name        string `json:"name"`
	Table       string `json:"table"`
	Role        string `json:"role"`
	DataType    string `json:"data_type"`
	Aggregation string `json:"default_aggregation"`
	Formula     string `json:"formula"`
	Metadata    struct {
		Type          string           `json:"type"`
		Folder        string           `json:"folder_name"`
		Role          string           `json:"role"`
		DataType      string           `json:"data_type"`
		SemanticRole  string           `json:"semantic_role"`
		DefaultFormat string           `json:"default_format"`
		Aggregation   string           `json:"aggregation"`
		Formula       string           `json:"formula"`
		Description   string           `json:"description"`
		Hidden        bool             `json:"hidden"`
		References    []schemaIdentity `json:"referenced_fields"`
		Sheets        []schemaIdentity `json:"sheets"`
		Upstream      []struct {
			Name  string         `json:"name"`
			Table schemaIdentity `json:"table"`
			Tags  []string       `json:"tags"`
		} `json:"upstream_columns"`
	} `json:"metadata"`
}

type schemaGroupView struct {
	Name   string            `json:"name"`
	Kind   string            `json:"kind,omitempty"`
	Fields []schemaFieldView `json:"fields"`
}

type schemaView struct {
	Groups []schemaGroupView `json:"groups"`
	Notice string            `json:"notice,omitempty"`
}

func (d *Directory) siteDetails(ctx context.Context, site, key string) (schemaView, error) {
	items, err := d.Resolve(ctx, "site", site, "lineage", []string{key})
	if err != nil {
		return schemaView{}, err
	}
	item := items[0]
	if item.Kind != "datasource" && item.Kind != "workbook" {
		return schemaView{}, errors.New("Field details are available for workbooks and published data sources.")
	}
	doc, readErr := d.run(ctx, []string{"content", item.Kind, "schema", "--environment", site, "--id", item.LUID, "--catalog", "--all", "--descriptions", "--tags"})
	if ctx.Err() != nil {
		return schemaView{}, ctx.Err()
	}
	if readErr != nil {
		if partial, ok := doc["output"].(map[string]any); ok {
			doc = partial
		} else if info, ok := doc["error"].(map[string]any); ok && info["id"] == "policy.denied" {
			return schemaView{}, errors.New("Your administrator has disabled these field details in TADX.")
		} else {
			return schemaView{}, errors.New("Field details are unavailable. Check your access to this item and Tableau Catalog.")
		}
	}
	var result struct {
		Environment string         `json:"environment"`
		Datasource  string         `json:"datasource_luid"`
		Workbook    schemaIdentity `json:"workbook"`
		Complete    *bool          `json:"complete"`
		Page        struct {
			More          bool  `json:"more_available"`
			TotalComplete *bool `json:"total_complete"`
		} `json:"page"`
		Warnings    []string            `json:"warnings"`
		Fields      []schemaFieldRecord `json:"fields"`
		Datasources []struct {
			Identity schemaIdentity      `json:"identity"`
			Kind     string              `json:"kind"`
			Fields   []schemaFieldRecord `json:"fields"`
		} `json:"datasources"`
	}
	if decodeFields(doc, &result) != nil || result.Environment != site ||
		(item.Kind == "workbook" && result.Workbook.LUID != item.LUID) ||
		(item.Kind == "datasource" && result.Datasource != item.LUID) {
		return schemaView{}, errors.New("The selected item or site changed. Reload the inventory.")
	}
	view := schemaView{Groups: []schemaGroupView{}}
	if item.Kind == "workbook" {
		for _, group := range result.Datasources {
			view.Groups = append(view.Groups, schemaGroupView{
				Name: group.Identity.Name, Kind: group.Kind, Fields: projectSchemaFields(group.Fields),
			})
		}
	} else {
		view.Groups = append(view.Groups, schemaGroupView{Name: item.Name, Fields: projectSchemaFields(result.Fields)})
	}
	switch {
	case result.Page.More:
		view.Notice = "This item exceeds the field limit. Additional fields are available through the TADX schema command with filters."
	case readErr != nil || result.Complete != nil && !*result.Complete ||
		result.Page.TotalComplete != nil && !*result.Page.TotalComplete:
		view.Notice = "Tableau returned part of the field metadata for this item."
	case len(result.Warnings) > 0:
		view.Notice = "Some field attributes may be unavailable for this item."
	}
	return view, nil
}

func projectSchemaFields(records []schemaFieldRecord) []schemaFieldView {
	fields := make([]schemaFieldView, 0, len(records))
	for _, record := range records {
		meta := record.Metadata
		field := schemaFieldView{
			Name: cmp.Or(record.Label, record.Caption, record.Name), Table: record.Table, Folder: meta.Folder,
			Role: cmp.Or(meta.Role, record.Role), DataType: cmp.Or(meta.DataType, record.DataType),
			Type: meta.Type, SemanticRole: meta.SemanticRole, DefaultFormat: meta.DefaultFormat,
			Aggregation: cmp.Or(meta.Aggregation, record.Aggregation), Formula: cmp.Or(meta.Formula, record.Formula),
			Description: meta.Description, Hidden: meta.Hidden,
		}
		if field.Name == "" {
			continue
		}
		for _, ref := range meta.References {
			if ref.Name != "" {
				field.References = append(field.References, ref.Name)
			}
		}
		for _, sheet := range meta.Sheets {
			if sheet.Name != "" {
				field.Sheets = append(field.Sheets, sheet.Name)
			}
		}
		tables := make(map[string]struct{})
		for _, column := range meta.Upstream {
			if column.Name != "" {
				field.Upstream = append(field.Upstream, strings.TrimPrefix(column.Table.Name+"."+column.Name, "."))
			}
			tables[column.Table.Name] = struct{}{}
			field.Tags = append(field.Tags, column.Tags...)
		}
		if _, ok := tables[""]; !ok && len(tables) == 1 {
			for table := range tables {
				field.UpstreamTable = table
			}
		}
		fields = append(fields, field)
	}
	return fields
}
