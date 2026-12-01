package datasource

import (
	"bytes"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"

	"github.com/ahillspace/tadx/internal/errs"
	"github.com/ahillspace/tadx/internal/output"
	"github.com/ahillspace/tadx/internal/pathspec"
	"gopkg.in/yaml.v3"
)

type EditExports struct {
	AuditFile   string `json:"audit_file,omitempty"`
	ChangesFile string `json:"changes_file,omitempty"`
}

// Only fixed diagnostics may cross the offline file-validation boundary.
// Filesystem errors can carry the leaf, a parent, or a workspace root.
type editFileProblem string

func (p editFileProblem) Error() string { return "The selected path " + string(p) + "." }

func editFileUsage(flag string, err error) error {
	reason := "could not be accessed"
	if problem, ok := errors.AsType[editFileProblem](err); ok {
		reason = string(problem)
	} else if errors.Is(err, fs.ErrNotExist) {
		reason = "does not exist"
	} else if errors.Is(err, fs.ErrPermission) {
		reason = "could not be accessed with the current file permissions"
	}
	return editUsage("The " + flag + " path " + reason + ".")
}

// editParent pins each checked directory before opening the next component.
// Callers operate on one leaf in its parent, including the final no-replace link.
func editParent(workspace, rel string) (*os.Root, string, error) {
	if workspace == "" || !fs.ValidPath(rel) || rel == "." || pathspec.IsAbs(rel) || strings.ContainsAny(rel, "\\:") {
		return nil, "", editFileProblem("must be workspace-relative and use forward slashes")
	}
	parts := strings.Split(rel, "/")
	for _, part := range parts {
		if strings.HasPrefix(part, ".") || !filepath.IsLocal(part) || strings.HasSuffix(part, " ") || strings.HasSuffix(part, ".") {
			return nil, "", editFileProblem("cannot include hidden or aliased components")
		}
	}
	info, err := os.Lstat(workspace)
	if err != nil || !editDirectory(info) {
		return nil, "", editFileProblem("requires an available, unlinked workspace root")
	}
	root, err := os.OpenRoot(workspace)
	if err != nil {
		return nil, "", err
	}
	pinned, err := root.Stat(".")
	if err != nil || !os.SameFile(info, pinned) {
		root.Close()
		return nil, "", editFileProblem("could not be opened because the workspace root changed")
	}
	for _, dir := range parts[:len(parts)-1] {
		info, err := root.Lstat(dir)
		if err != nil || !editDirectory(info) {
			root.Close()
			return nil, "", editFileProblem("contains an unavailable or linked parent directory")
		}
		next, err := root.OpenRoot(dir)
		root.Close()
		if err != nil {
			return nil, "", err
		}
		pinned, err := next.Stat(".")
		if err != nil || !os.SameFile(info, pinned) {
			next.Close()
			return nil, "", editFileProblem("could not be opened because a parent directory changed")
		}
		root = next
	}
	return root, path.Base(rel), nil
}

func readEditFile(workspace, rel string) ([]byte, error) {
	dir, name, err := editParent(workspace, rel)
	if err != nil {
		return nil, err
	}
	defer dir.Close()
	info, err := dir.Lstat(name)
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() || info.Size() > maxEditBytes {
		return nil, editFileProblem("must identify a regular file of at most 256 KiB")
	}
	f, err := openEditInput(dir, name, info)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, maxEditBytes+1))
	if len(data) > maxEditBytes {
		return nil, editFileProblem("identifies a file larger than 256 KiB")
	}
	return data, err
}

func ValidateEditExports(workspace, audit, changes string) error {
	if audit != "" && strings.EqualFold(audit, changes) {
		return editUsage("Choose distinct workspace-relative output paths for --audit-file and --changes-file.")
	}
	for _, output := range []struct{ flag, path string }{{"--audit-file", audit}, {"--changes-file", changes}} {
		if output.path == "" {
			continue
		}
		dir, name, err := editParent(workspace, output.path)
		if err != nil {
			return editFileUsage(output.flag, err)
		}
		_, err = dir.Lstat(name)
		dir.Close()
		if err == nil {
			return editUsage("The " + output.flag + " destination already exists. Choose a new output file.")
		}
		if !errors.Is(err, fs.ErrNotExist) {
			return editFileUsage(output.flag, err)
		}
	}
	return nil
}

func createEditFile(workspace, rel string, body []byte) error {
	dir, name, err := editParent(workspace, rel)
	if err != nil {
		return err
	}
	defer dir.Close()
	var nonce [12]byte
	if _, err = rand.Read(nonce[:]); err != nil {
		return err
	}
	tmp := ".tadx-tds-" + hex.EncodeToString(nonce[:])
	f, err := dir.OpenFile(tmp, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return err
	}
	defer dir.Remove(tmp)
	if _, err = f.Write(body); err == nil {
		err = f.Sync()
	}
	closeErr := f.Close()
	if err != nil {
		return err
	}
	if closeErr != nil {
		return closeErr
	}
	return dir.Link(tmp, name)
}

func (inspect CopyInspection) editableDescriptionFields(allowCollectionAbsence bool) map[string]string {
	// A named read supersedes the earlier collection. A nil value records a
	// failed description read so it cannot be mistaken for confirmed absence.
	columns := map[string]bool{}
	descriptions := map[string]*string{}
	completeDescriptions := false
	for _, q := range inspect.Observations {
		switch q.ElementType {
		case "Column":
			if q.Name != "" {
				delete(columns, q.Name)
			}
			for _, e := range q.Elements {
				if e.Name != "" && e.Error == nil && e.Column != nil && !TDSGeneratedField(e.Name) {
					columns[e.Name] = true
				}
			}
		case "FieldDescription":
			if q.Name == "" {
				completeDescriptions = q.Complete && allowCollectionAbsence
			} else {
				descriptions[q.Name] = nil
				if q.Complete && q.Absent {
					descriptions[q.Name] = new("")
				}
			}
			for _, e := range q.Elements {
				descriptions[e.Name] = nil
				if e.Error == nil {
					descriptions[e.Name] = e.Description
				}
			}
		}
	}
	eligible := map[string]string{}
	for name := range columns {
		if description, known := descriptions[name]; description != nil {
			eligible[name] = *description
		} else if !known && completeDescriptions {
			eligible[name] = ""
		}
	}
	return eligible
}

// UnobservedTemplateFields selects explicit examples that still need an exact
// named read. A present row can come from a collection. For an absent explicit
// description, retain the named provider response that establishes absence.
func (inspect CopyInspection) UnobservedTemplateFields(requested []string) []string {
	if len(requested) == 0 {
		return nil
	}
	observed := inspect.editableDescriptionFields(false)
	for _, q := range inspect.Observations {
		// An explicitly inspected field already had its named reads, including
		// any refusal or missing column. Preserve that outcome without retrying.
		if q.ElementType == "Column" && q.Name != "" {
			observed[q.Name] = ""
		}
	}
	var missing []string
	for _, name := range requested {
		if _, ok := observed[name]; !ok && !TDSGeneratedField(name) {
			missing = append(missing, name)
		}
	}
	return missing
}

func editTemplate(inspect CopyInspection, fields []string, redact func(string) string) ([]byte, error) {
	eligible := inspect.editableDescriptionFields(len(fields) == 0)
	if len(fields) == 0 {
		for name := range eligible {
			fields = append(fields, name)
		}
		slices.Sort(fields)
		fields = fields[:min(len(fields), 5)]
	}
	examples := make([]EditChange, 0, len(fields))
	var exampleBytes int
	for _, name := range fields {
		if redact(name) != name {
			return nil, errors.New("an observed template binding contains protected credential material")
		}
		if TDSGeneratedField(name) {
			return nil, fmt.Errorf("template field %q is a generated Tableau field and cannot be edited", name)
		}
		description, ok := eligible[name]
		if !ok {
			return nil, fmt.Errorf("template field %q lacks an exact readable column or description observation", name)
		}
		if redact(description) != description {
			return nil, errors.New("an observed template description contains protected credential material")
		}
		if strings.TrimSpace(description) == "" {
			description = "TODO: Describe the meaning of this field."
		}
		// A provider description can exceed the entire changes-file budget.
		// Reject oversized input before YAML allocates and quotes the examples.
		exampleBytes += len(name) + len(description)
		if exampleBytes > maxEditBytes {
			return nil, errors.New("template exceeds the 256 KiB changes-file limit")
		}
		examples = append(examples, EditChange{Op: "set-field-description", Field: name, Description: description})
	}
	if len(examples) > 0 {
		if err := ValidateEditChanges(examples); err != nil {
			return nil, err
		}
	}
	for _, binding := range []string{inspect.Server, inspect.SiteLUID, inspect.WorkCopyLUID, inspect.DatasourceLUID} {
		if redact(binding) != binding {
			return nil, errors.New("an observed target binding contains protected credential material")
		}
	}
	base, err := yaml.Marshal(EditDocument{Target: inspect.EditTarget, Changes: []EditChange{}})
	if err != nil {
		return nil, err
	}

	base = append(base, []byte("# Use field + description for set-field-description, or table + description for set-table-description.\n"+
		"# To remove only a description, use remove-field-description or remove-table-description with its exact name.\n"+
		"# Column edits use field and one setting: set-column-caption (caption), set-column-type (type), set-column-role (role).\n")...)
	if len(examples) == 0 {
		return base, nil
	}
	list, err := yaml.Marshal(struct {
		Changes []EditChange `yaml:"changes"`
	}{examples})
	if err != nil {
		return nil, err
	}
	var out bytes.Buffer
	out.Write(base)
	out.WriteString("# Examples start with the observed description. TODO marks a placeholder for a blank or missing description.\n")
	out.WriteString("# Replace the active changes: [] line with the entries to apply.\n")
	for _, line := range strings.Split(strings.TrimSuffix(string(list), "\n"), "\n") {
		out.WriteString("# " + line + "\n")
	}
	if out.Len() > maxEditBytes {
		return nil, errors.New("template exceeds the 256 KiB changes-file limit")
	}
	return out.Bytes(), nil
}

func editAudit(inspect CopyInspection, redact func(string) string) ([]byte, error) {
	var doc bytes.Buffer
	doc.WriteString("# Datasource work-copy audit\n\n")
	section := func(title string, data any) error {
		raw, err := output.SnapshotRedacted(data, 8<<20, redact)
		if err != nil {
			return err
		}
		var pretty bytes.Buffer
		if err = json.Indent(&pretty, raw, "", "  "); err != nil {
			return err
		}
		doc.WriteString("## " + title + "\n\n")
		for _, line := range strings.Split(pretty.String(), "\n") {
			doc.WriteString("    " + line + "\n")
		}
		doc.WriteByte('\n')
		return nil
	}
	if err := section("Target", inspect.EditTarget); err != nil {
		return nil, err
	}
	switch {
	case inspect.Checkout != nil:
		if err := section("Source at checkout", inspect.Checkout); err != nil {
			return nil, err
		}
		doc.WriteString("The local receipt records the published source identity at checkout and when Tableau acknowledged the work copy. Subsequent source renames and moves may change the current published identity details.\n\n")
	case inspect.DatasourceLUID != "":
		doc.WriteString("The checkout receipt identifies the source LUID. Historical source name, project and acknowledgement time were unavailable.\n\n")
	default:
		doc.WriteString("Source provenance is unknown.\n\n")
	}
	doc.WriteString("The observations below come from the work copy at " + inspect.ObservedAt + ". Each group reports its own read eligibility and coverage. Write eligibility requires evidence from the corresponding write operation.\n\n")
	if err := section("Tableau TDS observations", inspect.Observations); err != nil {
		return nil, err
	}
	doc.WriteString("## Edit support\n\nUse exact TDS column names for field descriptions and column edits. Table descriptions use exact TDS table names. The template contains inactive field-description examples. Review capability availability before applying changes.\n\n")
	names := []string{}
	for name := range inspect.editableDescriptionFields(true) {
		names = append(names, name)
	}
	slices.Sort(names)
	if err := section("Observed field-description candidates", names); err != nil {
		return nil, err
	}
	doc.WriteString("These selectors have readable TDS columns and description observations in this audit. Missing, omitted or failed observations leave other fields unqualified. Tableau checks permissions, entitlement and source eligibility independently for each request.\n\n")
	reason := inspect.MetadataWarning
	if metadata := inspect.SourceMetadata; metadata != nil {
		doc.WriteString("The audit requests the first page of up to 100 indexed fields and up to 100 items per field relationship. A true has_next_page identifies a continuation outside the audit. Each omitted count is the provider's total minus the identities shown. Null indicates unavailable coverage. A false provider_complete indicates a provider or validation failure within the requested projection.\n\n")
		if err := section("Published datasource Metadata API context", metadata); err != nil {
			reason = strings.TrimSpace(reason + " The indexed metadata could not be included in the bounded audit.")
		}
	} else if reason == "" {
		reason = "Published datasource metadata was unavailable for this inspection."
	}
	if reason != "" {
		if err := section("Published datasource Metadata API coverage", reason); err != nil {
			return nil, err
		}
	}
	if err := section("Inspect again", inspect.Help); err != nil {
		return nil, err
	}
	return doc.Bytes(), nil
}

// ExportEditCopy commits each output independently and returns committed paths
// if a sibling export fails. A late name collision never replaces another file.
func ExportEditCopy(workspace, audit, changes string, inspect CopyInspection, templateFields []string, redact func(string) string) (EditExports, error) {
	var out EditExports
	var failures []error
	if audit != "" && strings.EqualFold(audit, changes) {
		return out, editUsage("Choose distinct audit and changes paths.")
	}
	if audit != "" {
		data, err := editAudit(inspect, redact)
		if err == nil {
			err = createEditFile(workspace, audit, data)
		}
		if err != nil {
			failures = append(failures, fmt.Errorf("audit %q: %w", audit, err))
		} else {
			out.AuditFile = audit
		}
	}
	if changes != "" {
		data, err := editTemplate(inspect, templateFields, redact)
		if err == nil {
			err = createEditFile(workspace, changes, data)
		}
		if err != nil {
			failures = append(failures, fmt.Errorf("changes %q: %w", changes, err))
		} else {
			out.ChangesFile = changes
		}
	}
	if cause := errors.Join(failures...); cause != nil {
		return out, &errs.Error{ID: "datasource.tds.export_failed", Kind: errs.KindOperation, Summary: "One or more requested files could not be created.", Resource: inspect.WorkCopyLUID, Phase: errs.PhasePersistence, Cause: errs.WithWorkspaceRelativePaths(cause, workspace), Retryable: new(false)}
	}
	return out, nil
}
