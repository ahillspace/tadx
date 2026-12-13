package capability

// The public surface includes help for unqualified workflows. Only a qualified
// direct operation can acquire a command binding and enter the executable set.
func datasourceEditDefinitions() []Definition {
	const live = "Requires an authorized disposable source, exact-name reads, permission and entitlement observations, mutation acknowledgement and independent readback on a supported Tableau installation."
	const saveNew = "Requires verified destination placement and create-only protection when another publisher claims the name during submission."
	const overwrite = "Requires a documented work-copy overwrite route, original identity, and a revision check covering the entire published definition."
	const deleteColumn = "Column deletion is blocked. The tested Tableau Cloud site returned HTTP 400: Delete is unimplemented for Column Elements."
	const tags = "Requires an authorized tag addition and removal on an exact published datasource, including empty membership and independently observed readback."
	const read = "Requires authorized exact and collection reads on an eligible REST 3.30 datasource, including named absence and incomplete records."
	var defs []Definition
	for _, item := range []struct {
		verb, outcome, upstream, selectors, gate string
		mutation, files                          bool
	}{
		{"checkout", "Allocate a work copy and preserve checkout provenance.", "Create Work Copy", "Exact source LUID or name and project; optional new audit and template paths", live, true, true},
		{"elements", "Inspect published TDS columns and descriptions.", "Read Data Source Elements", "Exact published LUID; exact fields and tables or a collection with --limit or --all", read, false, false},
		{"impact", "Compare a work copy with its current original and identify Catalog evidence of changed field use.", "Read Data Source Elements, Read Work Copy Elements and Tableau Metadata API", "Exact work-copy LUID with a scoped checkout receipt", "Requires paired source and copy reads, a verified unique TDS-to-Catalog field match and downstream sheet, calculation, dashboard and workbook evidence on an authorized site.", false, false},
		{"work-copy", "Read and export an exact work copy, compare an intent file, or recover an attempt.", "Read Work Copy Elements", "Exact copy with named or bounded collection display, changes file, or authenticated attempt selection", read, false, true},
		{"set-field-description", "Set a field description on the work copy and verify its exact value.", "Add or Update Work Copy Elements", "Exact copy and field; nonempty description", live, true, false},
		{"remove-field-description", "Clear a field description on the work copy and verify it is empty.", "Delete Work Copy Elements", "Exact copy and field", live, true, false},
		{"set-table-description", "Set a table description on the work copy and verify its exact value.", "Add or Update Work Copy Elements", "Exact copy and table; nonempty description", live, true, false},
		{"remove-table-description", "Clear a table description on the work copy and verify it is empty.", "Delete Work Copy Elements", "Exact copy and table", live, true, false},
		{"set-column-caption", "Set one work-copy column caption and verify its exact value.", "Update Work Copy Elements", "Exact work-copy LUID and field; caption, or a bound changes file", live, true, false},
		{"set-column-type", "Set one work-copy column type and verify its exact value.", "Update Work Copy Elements", "Exact work-copy LUID and field; Tableau FieldType, or a bound changes file", live, true, false},
		{"set-column-role", "Set one work-copy column role and verify its exact value.", "Update Work Copy Elements", "Exact work-copy LUID and field; Tableau FieldRole, or a bound changes file", live, true, false},
		{"delete-column", "Delete one named column in a typed changes file.", "Delete Work Copy Elements", "Bound YAML target and exact field", deleteColumn, true, false},
		{"apply-changes", "Preview or apply compatible edit groups and verify each requested value.", "Add, Update and Delete Work Copy Elements", "One bound changes file with up to 50 typed edits", live, true, false},
		{"save.overwrite", "Save the work copy over its verified original.", "Unverified overwrite contract", "Exact copy or changes file and verified source revision", overwrite, true, true},
		{"save.as-new", "Save the work copy to a new datasource and verify identity, placement and selected properties.", "Publish Work Copy", "Exact copy or changes file; new datasource name and optional description", saveNew, true, true},
		{"add-tag", "Add one published datasource tag and read back membership.", "Add Tags to Data Source", "Published datasource LUID and exact tag label", tags, true, false},
		{"remove-tag", "Remove one published datasource tag and read back membership.", "Delete Tag from Data Source", "Published datasource LUID and exact tag label", tags, true, false},
	} {
		id := "datasource." + item.verb
		d := Definition{
			ID:              id,
			Surface:         "tadx content datasource " + item.verb,
			Outcome:         item.outcome,
			Type:            OperationInspect,
			Disposition:     DispositionShip,
			Owner:           OwnerCLI,
			Selectors:       item.selectors,
			Availability:    "REST 3.30+, Tableau+ Cloud or Server Data Management; provider qualification pending",
			RemoteMutation:  item.mutation,
			SupportsPreview: item.mutation,
			LocalWrite:      item.files,
			SafetyGuard:     "Exact identities, operation qualification and independent scope checks",
			ArtifactEffect:  "None",
			Upstream:        item.upstream,
			Evidence:        "docs/evidence/tds-edit-contract.md",
			EvidenceLevel:   EvidenceContractVerified,
			Verification:    VerificationBlocked,
			Implementation:  ImplementationGated,
			Validation:      item.gate,
			Blocker:         BlockerProviderQualification,
		}
		if item.mutation {
			d.Type = OperationChange
			d.SafetyGuard = "Exact target, managed policy, saved site consent, fresh preflight and readback; independent provider activation gate"
		}
		if item.files {
			d.ArtifactEffect = "Private scoped recovery receipts or explicitly requested workspace exports according to operation"
		}
		switch item.verb {
		case "delete-column":
			d.Availability = "Blocked for execution; column deletion was rejected on the tested Tableau Cloud site"
			d.Surface = "tadx content datasource apply-changes (YAML op " + item.verb + ")"
		case "save.overwrite":
			d.Surface = "tadx content datasource save overwrite"
			d.EvidenceLevel = EvidenceDocsOnly
			d.Implementation = ImplementationPlanned
		case "save.as-new":
			d.Surface = "tadx content datasource save as-new"
		case "add-tag", "remove-tag":
			d.Availability = "Tableau datasource REST tagging API 1.0+ with an authenticated TADX connection; provider qualification pending"
		}
		defs = append(defs, d)
	}
	return append(defs, Definition{
		ID:             "datasource.validate-changes",
		Surface:        "tadx content datasource validate-changes",
		Outcome:        "Validate one local changes file and list its ordered edit kinds.",
		Type:           OperationInspect,
		Disposition:    DispositionShip,
		Owner:          OwnerCLI,
		Selectors:      "Workspace and relative --from-changes path",
		Availability:   "Local",
		SafetyGuard:    "Strict typed YAML validation of a bounded local workspace file",
		ArtifactEffect: "None",
		Upstream:       "None",
		Evidence:       "docs/evidence/tds-edit-contract.md",
		EvidenceLevel:  EvidenceLocalContract,
		Verification:   VerificationReady,
		Implementation: ImplementationImplemented,
		Validation:     "Validates edit and target syntax and reports blocked column deletion. Remote eligibility requires live preflight.",
		CommandPath:    []string{"content", "datasource", "validate-changes"},
	})
}
