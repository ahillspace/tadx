package capability

var pulseUpdateDefinition = Definition{
	ID:      "pulse.definition.update",
	Surface: "tadx pulse definition update",
	Outcome: "Change the name, description or measure field of an existing Pulse definition and verify its saved configuration.",
	Type:    OperationChange, Disposition: DispositionShip, Owner: OwnerCLI,
	Selectors:      "Exact definition LUID and explicit write environment; exact field ID or unique field name on the saved datasource",
	Availability:   "Tableau Cloud / Pulse only",
	RemoteMutation: true, SupportsPreview: true,
	SafetyGuard:    "Read before PATCH, preserve omitted settings, revalidate before writing and verify saved configuration by exact definition ID",
	ArtifactEffect: "None",
	Upstream:       "GET and PATCH /api/-/pulse/definitions/{definition_id}; datasource field metadata for measure edits",
	Evidence:       "docs/evidence/pulse-update-contract.md",
	EvidenceLevel:  EvidenceContractVerified, Verification: VerificationReady, Implementation: ImplementationImplemented,
	Validation:  "Documented REST contract and CLI HTTP fixtures; live update has not been qualified",
	CommandPath: []string{"pulse", "definition", "update"},
}
