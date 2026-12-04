# TDS Edit and datasource tag contracts

The local `datasource.validate-changes` capability checks a typed changes file without contacting Tableau.
Standard builds gate the remote capabilities below pending provider qualification.
Build with `-tags tds_qualification` to test checkout, reads, change impact, edits, and tags with the documented provider adapters on an authorized disposable site.
Managed policy, saved exact-site consent, and Tableau authorization apply to the qualification build.
Both save modes remain gated in this build because they need destination and dispatch guarantees.
The wire and action fixtures use simulated responses.
Raw REST 3.30 tests on one Tableau Cloud qualification site confirmed the read and write behavior below.
The test results establish observations for that site and version.

## Provider documentation

All seven TDS methods require REST 3.30 or later and Tableau+ on Cloud or Data Management on Server.
TADX uses PATs. Tableau also documents access scopes for other authentication mechanisms.
A non-administrator needs the source datasource's Connect, Write and VizqlDataApiAccess permissions, including for reads.
Checkout excludes composable and Semantic Data Model sources.
Tableau enforces a per-caller open-copy quota.
The published reference supplies neither a whole-copy discard method nor a method for listing or adopting a caller's unknown copy.
[Tableau datasource methods](https://help.tableau.com/current/api/rest_api/en-us/REST/rest_api_ref_data_sources.htm)

In the table, routes start at `/api/{version}/tds/sites/{authenticated-site}`.
`D` identifies the published source and `C` the work copy.
Both are UUIDs.

| Operation | Request and provider evidence | TADX behavior and verification |
| --- | --- | --- |
| [Create work copy](https://help.tableau.com/current/api/rest_api/en-us/REST/rest_api_ref_data_sources.htm#create_work_copy) | `POST datasource/D/workcopy` with zero body bytes and `Content-Length: 0`. HTTP 201 carries `tdsWorkCopy.workCopyLuid`. | Retain the pending attempt before dispatch. Associate the returned copy with the checked-out source. After response loss, recover the attempt by source before allocating again. |
| [Read published elements](https://help.tableau.com/current/api/rest_api/en-us/REST/rest_api_ref_data_sources.htm#read_data_source_elements) | `GET datasource/D` with `elementType` and optional exact `name`. HTTP 200 carries `tdsElementList`, including any per-record gRPC errors. | Read `Column`, `FieldDescription` and `TableDescription` by name or collection within the response byte bound. `--limit` and `--all` select returned rows for display. Read the published LUID for independent save verification. |
| [Read work-copy elements](https://help.tableau.com/current/api/rest_api/en-us/REST/rest_api_ref_data_sources.htm#read_work_copy_elements) | `GET workcopy/C` with the same query and read envelope. Raw responses omitted `elementType`, returned all tested collection rows in one response, and varied collection order. | Use the requested element type and sort collections by exact name. A per-record error or omitted property leaves the value unknown. HTTP 404 with sub-code `404065` is a missing named element, separate from an existing description whose value is empty. |
| [Add descriptions](https://help.tableau.com/current/api/rest_api/en-us/REST/rest_api_ref_data_sources.htm#add_work_copy_elements) | `POST workcopy/C` with a nonempty `tdsElementList`. Each entry carries a field or table description, name and description text. Full success returns HTTP 201 and an empty response object. | Add the exact named description after observing absence. The table-description read can establish absence of a description, but cannot independently identify its underlying table. |
| [Update elements](https://help.tableau.com/current/api/rest_api/en-us/REST/rest_api_ref_data_sources.htm#update_work_copy_elements) | `PUT workcopy/C` with a description entry or a `Column` entry changing one of `caption`, `type` or `role`. Full success returns HTTP 200 and an empty response object. | TADX accepts the observed `CONTINUOUS`, `ORDINAL` and `NOMINAL` type names and `DIMENSION` and `MEASURE` role names. Exact readback verifies applicability to each field. |
| [Delete elements](https://help.tableau.com/current/api/rest_api/en-us/REST/rest_api_ref_data_sources.htm#delete_work_copy_elements) | `DELETE workcopy/C` with `tdsElementList` entries containing a name and an element type. Raw field-description deletes returned HTTP 200 for set, cleared and never-set fields, and subsequent reads returned an empty string. | An exact empty string satisfies removal. The tested Cloud provider refused Column DELETE as unimplemented, so `delete-column` is gated. |
| [Publish work copy](https://help.tableau.com/current/api/rest_api/en-us/REST/rest_api_ref_data_sources.htm#publish_work_copy) | `POST workcopy/C/publish` takes `datasource.name` and optional `datasource.description`. The reference describes a new datasource LUID. Two raw requests, one with a name only and one with a name and description, returned HTTP 500 with sub-code `500000`. A subsequent check found no new datasource and both copies were still readable. | Save as new requires verified create-only behavior and project placement before activation. Save overwrite requires a separately evidenced wire contract. |

**Element failure handling.** The edit endpoints return failed elements in `tdsElementResult` and use the first failure's translated HTTP status.
In the raw mixed PUT tests, a single invalid element caused both edits to be rejected, regardless of entry order.
TADX groups compatible edits into one request with one property per column element.
Different HTTP methods and dependent role and type changes require separate requests.
For a refused request, named readback checks for changes and the response identifies the offending elements when possible.
TADX stops submitting further writes after failure.
After a lost or ambiguous response, exact readback reports current state and attribution stays unknown.
After an acknowledgement, TADX verifies the requested values and reports a nonzero exit for a known mismatch.
The final verification also checks values observed before a subsequent write.

**Provider observations.** A successful role change reset the observed type to `ORDINAL` for `DIMENSION` or `CONTINUOUS` for `MEASURE`.
Tableau acknowledged some table-description, type and generated-caption edits without applying the requested value.
TADX identifies generated fields with names in the `usr:…:qk` shape as read-only and excludes them from templates.
The provider returned the same `403004` for missing and inaccessible targets, and `400` with sub-code `409004` for malformed work-copy UUIDs.
On a second Cloud site, a read of a newly published datasource returned HTTP 405 with sub-code `405001` and explicitly said the TDS Edit API was disabled for the site.
The run stopped before checkout.
For that response, TADX directs the caller to ask their Tableau administrator to request access.
A generic `405001` leaves the cause unknown.

**Tags.** Published datasource tags use REST 1.0+ paths under `/api/{version}/sites/{site}/datasources/{id}/tags`.
Addition uses PUT with tag labels and returns HTTP 200 with the resulting tags.
Existing labels are ignored.
Removal uses DELETE on the encoded label and returns HTTP 204.
Tableau documents Read permission for addition and a separate removal rule for administrators, owners, project leaders and the original tagger.
The actions verify exact membership on a fresh datasource read and preserve unrelated tags.
The TDS element model exposes no field-tag property.
Tags on Catalog upstream columns have their own asset identity and are already supported by `catalog column update`.
[Datasource tagging](https://help.tableau.com/current/api/rest_api/en-us/REST/rest_api_ref_data_sources.htm#add_tags_to_data_source) · [Datasource tag removal](https://help.tableau.com/current/api/rest_api/en-us/REST/rest_api_ref_data_sources.htm#delete_tag_from_data_source) · [Catalog column tagging](https://help.tableau.com/current/api/rest_api/en-us/REST/rest_api_ref_metadata.htm)

## Work-copy change impact

In a qualification build, `tadx content datasource impact --work-copy <uuid>` uses the authenticated caller's checkout receipt to identify the original published datasource.
It reads the current source and copy separately, and compares column captions, roles and authoring types, plus field and table descriptions.
The report models a hypothetical replacement of the original.
The documented work-copy publish operation creates a separate datasource.
Existing workbook connections continue to use the original.
The source, copy and Catalog read times appear in `--full`.

The comparison retains observed differences even when another property or collection is unreadable.
For a row visible on only one side, it makes up to 50 exact reads to distinguish a confirmed absence from missing collection data.
An empty description and a confirmed absence are distinct observations.
A table description is a documentation change and produces no inferred field-use links.

For changed fields, the command requests a three-hop downstream graph from the shared Catalog lineage adapter.
It matches the TDS element name to the fully qualified name among fields contained by the published source, using the existing simple-bracket normalization.
The match requires one visible Metadata ID and a complete source field inventory.
Display captions never supply identity.
Visible calculations, sheets, dashboards and workbooks are counted once by Metadata ID across all changed fields.
The full result shows one evidence path per displayed field and asset, preferring explicit references and sheet membership over a summarized downstream relationship.
The report lists source-connected workbooks separately when the graph supplies no evidence of their use of a changed field.
A hidden sheet can be counted by Metadata ID without a REST LUID.
Unavailable Catalog, partial visibility, graph limits, unknown properties and unresolved field matches preserve the available evidence and return a nonzero exit.
The bounded graph and caller permissions determine the scope of every count.
Both output modes show up to 10 rows per section and 10 field-asset pairs by default.
Use `--limit` to request up to 100, with omission counts for larger results.
Flows, downstream datasource impact and Pulse definitions remain unchecked.
[Tableau field relationships](https://help.tableau.com/current/api/metadata_api/en-us/reference/field.doc.html) · [Tableau sheet relationships](https://help.tableau.com/current/api/metadata_api/en-us/reference/sheet.doc.html)

The [action fixtures](../../actions/datasource/tds_impact_test.go) and [CLI fixtures](../../internal/app/datasource_edit_impact_test.go) simulate duplicate captions, inaccessible data, exact identity matches and sheet membership.
Production activation requires a site-backed observation that TDS element names match Catalog field identities and return the expected direct, calculated and hidden-sheet uses under both full and restricted permissions.

## Local fixture evidence

| Boundary | What the tests exercise |
| --- | --- |
| [TDS HTTP adapter](../../internal/tableau/datasource/tds_test.go) and [REST negotiation](rest-version-negotiation-contract.md) | Negotiated route, method, payload, response envelope, named absence, failed records and malformed acknowledgement. |
| [Edit actions](../../actions/datasource/tds_edit_test.go) | Field and table descriptions, each column property, element removal, preflight, stale tokens and stale later edits, per-entry verification and interrupted responses. |
| [Workspace exports](../../actions/datasource/tds_files_test.go) | Inert YAML, multiple activated examples, verified target binding, constrained workspace paths, output conflicts, partial export and concurrent no-replace creation. |
| [Lifecycle](../../actions/datasource/tds_lifecycle_test.go) and [local attempt store](../../internal/operationrun/tds_attempt_test.go) | Checkout and save admission, preview of all affected guard scopes, and recovery after process exit with a simulated provider. |
| [Journal retention and migration](../../internal/operationrun/tds_retention_test.go) | Concurrent checkout and save receipts against near-capacity legacy history, exact caller-scoped provenance after history expiry, interrupted migration and rollback of a failed acknowledgement link. |
| [Tag actions](../../actions/datasource/tags_test.go) and [wire requests](../../internal/tableau/datasource/tags_test.go) | Exact membership, preflight and readback, refusal, mismatches and response loss. |

The [CLI workflow fixtures](../../internal/app/tds_workflow_e2e_test.go) exercise command entry points with a disposable HTTP server and a fixture-scoped provider.
The [session redaction tests](../../internal/auth/session_redaction_test.go) cover environment credentials, a simulated native credential store, saved session adoption and renewed session tokens.
A checkout or save acknowledgement preview includes each matched attempt ID, operation, submit status and guard resource.
An overwrite can clear an earlier overwrite's guard on a different work copy of the same original.
Save preview tokens cover the matched attempts and their guard resources.
The CLI fixture rejects stale approval before publication and accepts a fresh approval with equivalent acknowledgement flags in a different order. [Save approval fixture](../../internal/app/tds_acknowledged_preview_test.go)
The private journal commits the fresh pending attempt with every acknowledgement link in one transaction.
A lifecycle fixture starts with 24,780 acknowledged checkout attempts older than 30 days in a 16,776,733-byte legacy journal and recovers the newly allocated copy by source and attempt ID after reopening the store.
The same fixture resolves an older copy's original source and revision after its attempt history has expired.

An acknowledged checkout receipt retains the exact source LUID, observed name and project, source observation time and acknowledgement time.
A later audit labels those historical observations separately from its current TDS read and optional Metadata API observations of the published source.
Receiptless copies can still identify their own observed fields and export candidates.
The checkout preview reports the negotiated REST version.
Entitlement, permission, source compatibility and quota stay unknown until a provider response supplies evidence for that specific request.
Named and collection reads report their own scope.
The CLI retains known refusal reasons and leaves ambiguous 403 and 429 responses unclassified when the provider supplies insufficient evidence.
The [eligibility fixtures](../../internal/app/tds_eligibility_test.go) exercise these distinctions with simulated responses.

Direct edits and saves check the retained source fields they use against the current session's credentials before building the target or save plan. [Rotated credential fixtures](../../internal/app/datasource_edit_credentials_test.go)
Checkout preserves redacted refusal diagnostics in command output and the saved command receipt.
After a successful lookup under a renewed session, checkout rejects a source name containing the retired token before creating an attempt or allocating a work copy.
The audit masks tokens used earlier in the same command when exporting indexed field descriptions. [Checkout and audit redaction fixtures](../../internal/app/tds_read_diagnostics_test.go)

Audit and template exports use the authenticated session's redactor.
Bindings containing protected values cannot be exported as actionable selectors.

When `datasource.schema` is allowed, the audit requests indexed field properties and calculated-field formulas.
If `lineage.pull` is also allowed, the audit requests referenced fields and downstream sheets.
The audit reads one page of up to 100 indexed fields, with up to 100 upstream columns, referenced fields and downstream sheets per field.
It records each requested connection's reported total, next-page flag and count of omitted identities.
Missing coverage is shown as unknown, and a provider failure remains visible alongside independently observed data.
Explicit starter fields reuse exact column and description rows from the TDS collections.
When those observations are missing, the CLI uses named reads, including a named absence response for a missing explicit description.
The CLI fixtures verify the GraphQL request on the checkout session, indexed fields outside the TDS selection, redacted output, projected limits, partial responses and absence of shared schema cache writes. [Audit CLI fixtures](../../internal/app/tds_audit_e2e_test.go)

## Evidence needed for activation

Obtain permission for the exact disposable site, datasource, project, operations and cleanup.
Record the negotiated REST version, entitlement, permissions, actual method, sanitized request and response, named readback, failure attribution and usable recovery route for each capability being qualified.
Preserve upstream request IDs in private run evidence and remove credentials and private identities from tracked evidence.

- For checkout and reads, establish quota handling, exact element-name and case behavior, duplicate-name handling, collection coverage, missing-element responses and the copy's lifecycle.
- For edits, verify add, update, no-op, deletion and readback independently for each element type and property. Establish role and type constants and the effects of deleting a column on dependent fields.
- For as-new save, prove project placement and create-only behavior on a preexisting name and a name claimed after preflight. Verify a distinct published LUID, full requested destination metadata, selected properties and post-save copy state.
- For overwrite, obtain a released provider request for preserving the original LUID, plus a revision marker covering the complete source definition. Verify stale-source refusal, dependent workbook identity, published readback and the concurrency window between preflight and submission.
- For datasource tags, verify membership before and after add and remove, an empty resulting tag set, ownership-dependent refusals and unrelated tag preservation.
- Field-level tag editing requires an official field-owned write and readback contract. Native datasource file publishing continues to use its own upload, conflict and verification contracts.
