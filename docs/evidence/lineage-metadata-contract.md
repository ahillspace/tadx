# Lineage Metadata API contract evidence

Standalone lineage lets callers choose which kinds of related items they need.
Pulling a workbook, datasource, or flow also records a smaller graph with the downloaded file.
The captured official Metadata API guide is `Tableau API Documentation/tableau_metadata_api.md`.
Its official source is the [Metadata API guide](https://help.tableau.com/current/api/metadata_api/en-us/).
Its SHA-256 digest is `79e5542a70484f14f5d0a8cf057f16ae7c6b7caf56a582581babb50ece745fc7`.
The captured schema reference is `Tableau API Documentation/tableau_metadata_api_reference.md`.
Its official source is the [Metadata API schema reference](https://help.tableau.com/current/api/metadata_api/en-us/reference/).
Its SHA-256 digest is `820851ed7f7172c484051d60b5deeff9eac775ecc64706f442f35fa90ec37abc`.
The local captures and their line references are historical provenance; see [capture availability](README.md).

## Captured sections

- GraphQL transport, authentication, request, and response behavior is at guide lines 139 through 263.
- Lineage shortcuts and connection pagination are at guide lines 675 through 694.
- Linked flow semantics start at guide line 819.
- Warning and error behavior is at guide lines 1015 through 1050.
- Permission modes are at guide lines 1391 through 1425.
- `DatabaseTable` and its nullable `database` relation are at schema-reference line 203; `DatabaseTablesConnection` is at line 210.
- `DatabaseTable_Filter` supports exact Metadata-ID lookup at schema-reference line 1700.
- Guide line 1575 directs containing-database lookups to `DatabaseTable.database`, rather than the table's upstream-database shortcut.
- `Flow` is at schema-reference line 347.
- `FlowsConnection` is at schema-reference line 438.
- `LinkedFlow` is at schema-reference line 529.
- `LinkedFlowsConnection` is at schema-reference line 536.
- Root `Query` is at schema-reference line 613.
- `Workbook`, `PublishedDatasource`, and their connection fields are at schema-reference lines 595 through 608 and 770 through 783.
- `Flow_Filter` is at schema-reference line 1921.
- [Workbook](https://help.tableau.com/current/api/metadata_api/en-us/reference/workbook.doc.html) defines `embeddedDatasourcesConnection` and the direct upstream datasource shortcut.
- [EmbeddedDatasource](https://help.tableau.com/current/api/metadata_api/en-us/reference/embeddeddatasource.doc.html) and [Datasource](https://help.tableau.com/current/api/metadata_api/en-us/reference/datasource.doc.html) define `fieldsConnection`.
- [EmbeddedDatasource_Filter](https://help.tableau.com/current/api/metadata_api/en-us/reference/embeddeddatasource_filter.doc.html) supports exact Metadata-ID lookup.
- [Field](https://help.tableau.com/current/api/metadata_api/en-us/reference/field.doc.html) defines its owning `datasource` and `upstreamColumnsConnection`.
- [Field_Filter](https://help.tableau.com/current/api/metadata_api/en-us/reference/field_filter.doc.html) supports exact Metadata-ID lookup for nested connection paging.
- [CalculatedField](https://help.tableau.com/current/api/metadata_api/en-us/reference/calculatedfield.doc.html) defines `fieldsConnection` as fields referenced by the calculation.
- [DatasourceField](https://help.tableau.com/current/api/metadata_api/en-us/reference/datasourcefield.doc.html) defines `remoteField` as a reference to a published datasource field.
- [Column](https://help.tableau.com/current/api/metadata_api/en-us/reference/column.doc.html) defines its containing `table`.

## Starting item

Start with a workbook, published datasource, or flow.
An exact REST LUID can identify its kind in a single Metadata API lookup across all three types.
TADX requires one visible match and checks its identity with REST.
Supplying the kind with an ID skips the cross-type lookup.
A name requires both a kind and an exact project path.
A graph node always carries its Metadata ID.
The REST LUID is a separate property when Tableau supplies one, so hidden sheets can appear with their Metadata ID alone.

## Choosing the result types

Run `tadx catalog lineage pull --list-types` to list the accepted names and group members offline.
With no filter, TADX requests every supported type reachable in the chosen direction and depth.
Repeat `--type` to combine names and groups, then use `--exclude-type` to remove any of their members.
The `views` filter selects worksheets.
The `dashboards` filter selects dashboards.
The `artifacts` group contains workbooks, published datasources, and flows.
On workbook and published datasource roots, `--fields` adds fields and columns before exclusions.
The direction defaults to both, and depth defaults to one with a maximum of three.
Each hop follows a relationship that Tableau reports.
Tableau can summarize several dependencies in one upstream or downstream relationship.

## Reading the graph

The result counts distinct matches and keeps the starting item and any intermediate items needed to connect them.
The graph records the kind of relationship and the Tableau property that supplied it.
Workbook membership, a sheet's direct use of a field, a downstream shortcut, and an owner's attachment carry different labels.
The effective filter, the requested filter names, the direction, and the depth are saved alongside the graph.
All-types pulls use the existing lineage artifact location.
Filtered pulls use a location specific to the effective types, direction, and depth.
Equivalent filter selections share a location.
Use `--full` for the IDs and edges or open the saved `lineage.json` for every retained item.

Each result type has a coverage status.

| Status | Meaning |
| --- | --- |
| observed | Tableau returned at least one matching item in the checked scope. |
| empty | The read finished and found zero visible matches. |
| unavailable | The schema has no supported route in this direction and depth. |
| incomplete | A permission warning, error, or limit kept TADX from finishing the check. Known matches are retained. |

The graph can hold up to 500 nodes and 1,000 edges.
Page cursors, changing counts, mismatched identities, and warnings limit what TADX can confirm.
Preview checks the destination without capturing the graph.
Automatic workbook, datasource, and flow pulls keep their depth-one asset scope.

## Verification status

Hermetic tests assert static query shape, cursor traversal, identity separation, bounds, deterministic ordering, warning classification, and malformed-response handling used by the executable commands.
The physical-lineage app regression supplies six databases and six tables with no published-content neighbors.
It exercises the real CLI, HTTP provider, resource normalization, compact/full output, standalone lineage artifact, and automatic flow-pull sidecar.
Physical IDs survive without invented REST LUIDs, while graph edges retain their upstream/downstream orientation.
Hermetic provider tests cover embedded datasource containment, retained workbook shortcuts, field ownership, calculated references, remote published fields, upstream columns, nested pagination past 100 nodes, and incomplete later pages.
An app test exercises `--fields` through CLI input, REST root resolution, Metadata HTTP, resource normalization, full output, the persisted lineage artifact, and the saved full result.
The app test also checks that flow `--fields` fails before workspace setup.
A read-only CLI check on one site returned 13 worksheets and two dashboards for a workbook, including ten worksheets without REST IDs.
A published datasource returned column fields and a file, and an unfiltered flow capture returned 112 nodes.
A depth-two sheet field instance pull excluded calculations and retained eleven column fields.
Four of five ID-only lookups succeeded.
One returned HTTP 400 without a field-specific diagnosis, and a later lookup for that same ID succeeded.
A build-tagged live test is available for opt-in deployment verification against a configured profile.
That test stores only the static query, issue codes, counts, and hashed identifiers.
This evidence record does not claim that the live test has run.
