package capability

import (
	"encoding/json"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
)

func TestRegistryResultsAreIndependentAcrossConcurrentConsumers(t *testing.T) {
	want, ok := Lookup("workbook.pull")
	if !ok || len(want.CommandPath) == 0 || !want.SupportsBatch {
		t.Fatalf("missing canonical workbook pull metadata: %#v", want)
	}
	var workers sync.WaitGroup
	for range 16 {
		workers.Go(func() {
			for _, definitions := range [][]Definition{All(), Executable()} {
				index := slices.IndexFunc(definitions, func(item Definition) bool { return item.ID == want.ID })
				if index < 0 {
					t.Error("workbook.pull absent from registry")
					return
				}
				definitions[index].ID = "caller-only"
				definitions[index].CommandPath[0] = "caller-only"
				definitions[index].SupportsBatch = false
			}
			got, ok := Lookup(want.ID)
			if !ok || !reflect.DeepEqual(got, want) {
				t.Errorf("registry retained another consumer's mutation: %#v", got)
			}
			got.CommandPath[0] = "lookup-only"
		})
	}
	workers.Wait()
	got, ok := Lookup(want.ID)
	if !ok || !reflect.DeepEqual(got, want) {
		t.Fatalf("Lookup retained caller mutation: %#v", got)
	}
	for _, id := range []string{"", "Workbook.Pull", "workbook.pull.missing"} {
		if got, ok := Lookup(id); ok || !reflect.DeepEqual(got, Definition{}) {
			t.Errorf("nonexact ID %q matched %#v", id, got)
		}
	}
}

func BenchmarkLookup(b *testing.B) {
	b.ReportAllocs()
	for b.Loop() {
		if _, ok := Lookup("workbook.pull"); !ok {
			b.Fatal("missing workbook.pull")
		}
	}
}

func TestCanonicalRegistryIsValidAndComplete(t *testing.T) {
	definitions := All()
	if got, want := len(definitions), 165; got != want {
		t.Fatalf("All() returned %d definitions, want %d", got, want)
	}
	if err := Validate(definitions); err != nil {
		t.Fatalf("Validate(All()) returned error: %v", err)
	}

	var cli, delegated, ship, blocked int
	for _, definition := range definitions {
		switch definition.Owner {
		case OwnerCLI:
			cli++
		default:
			delegated++
		}
		if definition.Disposition == DispositionShip {
			ship++
		}
		if definition.Verification == VerificationBlocked {
			blocked++
		}
	}
	if cli != 152 || delegated != 13 || ship != 152 || blocked != 17 {
		t.Fatalf("registry totals = cli:%d delegated:%d ship-disposition:%d blocked:%d, want 152/13/152/17", cli, delegated, ship, blocked)
	}
}

func TestDiscoveriesAreFreshAndSorted(t *testing.T) {
	items := Registry(nil).AllDiscoveries()
	if len(items) == 0 {
		t.Fatal("empty capability registry")
	}
	for i := 1; i < len(items); i++ {
		if items[i-1].ID >= items[i].ID {
			t.Fatalf("capabilities are not in exact ID order at %d: %q, %q", i, items[i-1].ID, items[i].ID)
		}
	}
	definitions := All()
	if len(items) != len(definitions) {
		t.Fatalf("got %d discoveries for %d definitions", len(items), len(definitions))
	}
	for i, definition := range definitions {
		if !reflect.DeepEqual(items[i], FromDefinition(definition)) {
			t.Fatalf("discovery at %d differs from definition %q", i, definition.ID)
		}
	}
	items[0].ID = "changed"
	items[0].Selectors[0] = "changed"
	if got := Registry(nil).AllDiscoveries()[0]; !reflect.DeepEqual(got, FromDefinition(definitions[0])) {
		t.Fatalf("discovery source retained caller mutation: %#v", got)
	}
}

func TestCanonicalExecutableBindingsIncludeImplementedSlices(t *testing.T) {
	definitions := Executable()
	ids := make([]string, 0, len(definitions))
	for _, definition := range definitions {
		ids = append(ids, definition.ID)
	}
	// Preserve the original slice inventory and independently assert this round's additions.
	additions := []string{"job.cancel", "job.inspect", "job.wait", "last", "mutation.set", "mutation.status", "pulse.definition.publish", "session.overview", "update"}
	additions = append(additions, "policy.install", "policy.samples", "policy.status", "policy.validate", "pulse.subscription.list")
	additions = append(additions, "datasource.validate-changes", "datasource.structure", "workbook.structure", "workbook.validate", "pulse.definition.update", "lineage.inspect")
	additions = append(additions, "catalog.database.list", "catalog.database.inspect", "catalog.database.update", "catalog.table.list", "catalog.table.inspect", "catalog.table.update", "catalog.column.list", "catalog.column.inspect", "catalog.column.update", "catalog.search", "catalog.audit", "content.label.list", "content.label.inspect", "content.label.update", "content.label.delete", "admin.label.value.list", "admin.label.value.inspect", "admin.label.value.update", "admin.label.value.delete", "admin.label.category.list", "admin.label.category.inspect", "admin.label.category.create", "admin.label.category.update", "admin.label.category.delete")
	for _, id := range additions {
		if !slices.Contains(ids, id) {
			t.Fatalf("missing new executable %s", id)
		}
	}
	ids = slices.DeleteFunc(ids, func(id string) bool { return slices.Contains(additions, id) })
	if want := []string{"admin.group.create", "admin.group.delete", "admin.group.inspect", "admin.group.list", "admin.group.member.add", "admin.group.member.remove", "admin.group.update", "admin.permission.create", "admin.permission.delete", "admin.permission.inspect", "admin.user.create", "admin.user.delete", "admin.user.inspect", "admin.user.list", "admin.user.update", "agent.install", "agent.uninstall", "auth.check", "auth.login", "auth.logout", "auth.status", "cache.refresh", "cache.status", "capability.get", "capability.list", "datasource.delete", "datasource.inspect", "datasource.list", "datasource.move", "datasource.publish", "datasource.pull", "datasource.schema", "datasource.update", "desktop.install", "desktop.pair", "desktop.serve", "desktop.uninstall", "doctor.run", "env.profile.add", "env.profile.get", "env.profile.list", "env.profile.remove", "env.profile.set-default", "env.profile.update", "flow.delete", "flow.inspect", "flow.list", "flow.move", "flow.publish", "flow.pull", "flow.update", "lineage.pull", "project.create", "project.delete", "project.inspect", "project.list", "project.move", "project.update", "pulse.definition.create", "pulse.definition.delete", "pulse.definition.inspect", "pulse.definition.list", "pulse.definition.pull", "pulse.metric.delete", "pulse.metric.follow", "pulse.metric.followers", "pulse.metric.fork", "pulse.metric.inspect", "pulse.metric.list", "pulse.metric.unfollow", "search.run", "version.get", "workbook.delete", "workbook.inspect", "workbook.list", "workbook.move", "workbook.publish", "workbook.pull", "workbook.schema", "workbook.update", "workspace.artifact.delete", "workspace.clean", "workspace.clone", "workspace.create", "workspace.delete", "workspace.list", "workspace.move", "workspace.register", "workspace.set-default", "workspace.status", "workspace.unregister"}; !slices.Equal(ids, want) {
		t.Fatalf("Executable IDs = %v, want %v", ids, want)
	}
	for _, definition := range definitions {
		if definition.Implementation != ImplementationImplemented {
			t.Errorf("%s implementation = %q, want %q", definition.ID, definition.Implementation, ImplementationImplemented)
		}
		if len(definition.CommandPath) == 0 {
			t.Errorf("%s has no command path", definition.ID)
		}
	}
}

func TestExecutableCommandsUseAtMostThreeWords(t *testing.T) {
	for _, definition := range Executable() {
		if len(definition.CommandPath) > 3 {
			t.Errorf("%s has too many public command levels: %v", definition.ID, definition.CommandPath)
		}
	}
	for id, path := range map[string][]string{
		"admin.group.member.add":      {"admin", "group-member", "add"},
		"admin.label.value.inspect":   {"admin", "label-value", "inspect"},
		"admin.label.category.create": {"admin", "label-category", "create"},
	} {
		definition, ok := Lookup(id)
		if !ok || !slices.Equal(definition.CommandPath, path) {
			t.Errorf("%s path = %v, want %v", id, definition.CommandPath, path)
		}
	}
}

func TestCanonicalRegistryDoesNotPublishExternalToolMappings(t *testing.T) {
	for _, definition := range All() {
		if definition.MCPOverlap != "" {
			t.Errorf("%s publishes an external tool mapping", definition.ID)
		}
		if definition.Disposition == DispositionDelegated && len(definition.CommandPath) != 0 {
			t.Errorf("%s exposes an executable TADX command for an external capability", definition.ID)
		}
	}
}

// TestExecutableCapabilitiesAreShipAndProven guards CLI availability against
// registry disposition rather than only against non-nil dependencies. Every
// capability wired to a runnable CLI command (Executable) must be dispositioned
// to ship and verification-ready, so a future misconfiguration that wires a
// blocked or non-ship capability into the manifest fails here instead of
// exposing an unproven command through the CLI.
func TestExecutableCapabilitiesAreShipAndProven(t *testing.T) {
	for _, definition := range Executable() {
		if definition.Disposition != DispositionShip {
			t.Errorf("%s is wired to the CLI but has disposition %q, want %q", definition.ID, definition.Disposition, DispositionShip)
		}
		if definition.Verification != VerificationReady {
			t.Errorf("%s is wired to the CLI but has verification %q, want %q", definition.ID, definition.Verification, VerificationReady)
		}
		if definition.Blocker != "" {
			t.Errorf("%s is wired to the CLI but references blocker %q", definition.ID, definition.Blocker)
		}
	}
}

func TestLookupIsExactAndReturnsCopy(t *testing.T) {
	definition, ok := Lookup("capability.get")
	if !ok {
		t.Fatal("Lookup(capability.get) did not find canonical definition")
	}
	if definition.ID != "capability.get" {
		t.Fatalf("Lookup returned %q", definition.ID)
	}
	if _, ok := Lookup("Capability.Get"); ok {
		t.Fatal("Lookup accepted a non-exact ID")
	}

	definition.CommandPath[0] = "changed"
	again, _ := Lookup("capability.get")
	if again.CommandPath[0] == "changed" {
		t.Fatal("Lookup exposed mutable canonical registry storage")
	}
}

func TestDefinitionJSONContainsIndependentStatusAndSafetyFields(t *testing.T) {
	definition, _ := Lookup("datasource.publish")
	encoded, err := json.Marshal(definition)
	if err != nil {
		t.Fatalf("Marshal returned error: %v", err)
	}
	for _, field := range []string{
		`"disposition"`, `"evidence_level"`, `"verification"`, `"implementation"`,
		`"local_write"`, `"remote_mutation"`, `"supports_preview"`,
	} {
		if !strings.Contains(string(encoded), field) {
			t.Errorf("JSON does not contain %s: %s", field, encoded)
		}
	}
}

func TestValidateRejectsEveryRegistryInvariant(t *testing.T) {
	valid := testDefinition("sample.get")
	tests := []struct {
		name string
		defs []Definition
		want string
	}{
		{name: "duplicate IDs", defs: []Definition{valid, valid}, want: "duplicate capability ID"},
		{name: "duplicate implemented command paths", defs: []Definition{implemented(testDefinition("one.get"), "one", "get"), implemented(testDefinition("two.get"), "one", "get")}, want: "duplicate implemented command path"},
		{name: "missing required fields", defs: []Definition{{ID: "incomplete"}}, want: "missing required field"},
		{name: "remote mutation without preview", defs: []Definition{with(valid, func(d *Definition) { d.RemoteMutation = true })}, want: "remote mutation must support preview"},
		{name: "preview without consequential write", defs: []Definition{with(valid, func(d *Definition) { d.SupportsPreview = true })}, want: "supports preview without consequential write"},
		{name: "delegated with binding", defs: []Definition{with(valid, func(d *Definition) {
			d.Disposition = DispositionDelegated
			d.Owner = OwnerMCP
			d.Implementation = ImplementationExternalDelegated
			d.CommandPath = []string{"sample", "get"}
		})}, want: "delegated capability has local command binding"},
		{name: "CLI-owned delegated", defs: []Definition{with(valid, func(d *Definition) {
			d.Disposition = DispositionDelegated
			d.Implementation = ImplementationExternalDelegated
		})}, want: "CLI-owned capability cannot be delegated"},
		{name: "implemented CLI without binding", defs: []Definition{with(valid, func(d *Definition) { d.Implementation = ImplementationImplemented })}, want: "implemented CLI capability has no binding"},
		{name: "blocked executable", defs: []Definition{with(implemented(valid, "sample", "get"), func(d *Definition) { d.Verification = VerificationBlocked; d.Blocker = BlockerB1 })}, want: "blocked capability is executable"},
		{name: "invalid owner", defs: []Definition{with(valid, func(d *Definition) { d.Owner = Owner("unknown") })}, want: "invalid owner"},
		{name: "invalid blocker", defs: []Definition{with(valid, func(d *Definition) { d.Verification = VerificationBlocked; d.Blocker = BlockerID("B99") })}, want: "invalid blocker"},
		{name: "ready with blocker", defs: []Definition{with(valid, func(d *Definition) { d.Blocker = BlockerB1 })}, want: "ready capability references blocker"},
		{name: "blocked without blocker", defs: []Definition{with(valid, func(d *Definition) { d.Verification = VerificationBlocked })}, want: "blocked capability has no blocker"},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			err := Validate(test.defs)
			if err == nil || !strings.Contains(err.Error(), test.want) {
				t.Fatalf("Validate() error = %v, want error containing %q", err, test.want)
			}
		})
	}
}

func TestValidateAllowsPreviewForConsequentialLocalWrite(t *testing.T) {
	definition := with(testDefinition("workspace.artifact.delete"), func(d *Definition) {
		d.LocalWrite = true
		d.SupportsPreview = true
	})
	if err := Validate([]Definition{definition}); err != nil {
		t.Fatalf("Validate() rejected consequential local write with preview: %v", err)
	}
}

func TestValidateBindingsRejectsBindingWithoutRegistryEntry(t *testing.T) {
	err := Registry(nil).ValidateBindings([]Binding{{CapabilityID: "missing.get", CommandPath: []string{"missing", "get"}}})
	if err == nil || !strings.Contains(err.Error(), "binding has no registry entry") {
		t.Fatalf("ValidateBindings() error = %v, want orphan binding error", err)
	}
}

func TestValidateBindingsRejectsNonExecutableBindings(t *testing.T) {
	tests := []struct {
		name    string
		def     Definition
		binding Binding
		want    string
	}{
		{
			name:    "planned capability",
			def:     testDefinition("sample.get"),
			binding: Binding{CapabilityID: "sample.get", CommandPath: []string{"sample", "get"}},
			want:    "binding references non-implemented capability",
		},
		{
			name:    "empty binding path",
			def:     implemented(testDefinition("sample.get"), "sample", "get"),
			binding: Binding{CapabilityID: "sample.get"},
			want:    "binding has empty command path",
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			err := Registry{test.def}.ValidateBindings([]Binding{test.binding})
			if err == nil || !strings.Contains(err.Error(), test.want) {
				t.Fatalf("ValidateBindings() error = %v, want error containing %q", err, test.want)
			}
		})
	}
}

func testDefinition(id string) Definition {
	return Definition{
		ID:             id,
		Surface:        "tadx sample get",
		Outcome:        "Inspect one sample.",
		Type:           OperationInspect,
		Disposition:    DispositionShip,
		Owner:          OwnerCLI,
		Selectors:      "Sample ID",
		Availability:   "Local / all",
		SafetyGuard:    "Exact ID",
		ArtifactEffect: "None",
		Upstream:       "Local sample store",
		Evidence:       "Test evidence",
		EvidenceLevel:  EvidenceLocalContract,
		Verification:   VerificationReady,
		Implementation: ImplementationPlanned,
		Validation:     "Local contract",
	}
}

func implemented(definition Definition, path ...string) Definition {
	definition.Implementation = ImplementationImplemented
	definition.CommandPath = path
	return definition
}

func with(definition Definition, change func(*Definition)) Definition {
	change(&definition)
	return definition
}
