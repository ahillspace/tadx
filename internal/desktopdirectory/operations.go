package desktopdirectory

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
)

// MaxPublishDependencies bounds the workbook mapping view and its request.
const MaxPublishDependencies = 100

type datasourceBinding struct {
	Source     string `json:"source"`
	TargetLUID string `json:"targetLuid"`
}

type Selection struct {
	Action             string              `json:"action"`
	Source             string              `json:"source"`
	ID                 string              `json:"id"`
	Keys               []string            `json:"keys"`
	Workspace          string              `json:"workspace,omitempty"`
	Environment        string              `json:"environment,omitempty"`
	Project            string              `json:"project,omitempty"`
	Overwrite          bool                `json:"overwrite,omitempty"`
	IncludeExtract     *bool               `json:"includeExtract,omitempty"`
	IncludePds         bool                `json:"includePds,omitempty"`
	IncludeChanges     bool                `json:"includeChanges,omitempty"`
	PublishName        string              `json:"publishName,omitempty"`
	DatasourceBindings []datasourceBinding `json:"datasourceBindings,omitempty"`
}

// Confirmation carries the CLI-owned expectations for one preview into the
// request that executes it. It captures facts, never the preview request context.
type Confirmation func(context.Context) context.Context

type PreviewCommand func(ctx context.Context, action, kind string, count int, run func(context.Context) (map[string]any, error)) (map[string]any, Confirmation, error)

// The pane confirms an immutable preview by its single-use ticket. It cannot
// provide replacement arguments when confirming a previously viewed operation.
type Operations struct {
	dir       *Directory
	preview   PreviewCommand
	mu        sync.Mutex
	executing sync.Mutex
	tickets   map[string]previewTicket
}

func NewOperations(d *Directory, preview PreviewCommand) *Operations {
	return &Operations{dir: d, preview: preview, tickets: make(map[string]previewTicket)}
}

type commandGroup struct {
	kind         string
	count        int
	command      []string
	transfer     bool
	confirmation Confirmation
}

func (g commandGroup) args(preview bool) []string {
	args := slices.Clone(g.command)
	if preview {
		return append(args, "--preview")
	}
	if g.transfer {
		return append(args, "--no-wait")
	}
	return args
}

type operationPlan struct {
	selection Selection
	groups    []commandGroup
	roots     []rootIdentity
	items     []itemIdentity
}
type rootIdentity struct{ id, identity, server, site, dir string }
type itemIdentity struct{ kind, name, luid, path, canonical, state, fingerprint string }
type previewTicket struct {
	plan    operationPlan
	expires time.Time
}

// transferItem projects a saved worker result onto the selected artifact.
type transferItem struct {
	Selector  string `json:"selector,omitempty"`
	Name      string `json:"name,omitempty"`
	State     string `json:"state"`
	Message   string `json:"message,omitempty"`
	Workspace string `json:"workspace,omitempty"`
	Path      string `json:"path,omitempty"`
	LUID      string `json:"luid,omitempty"`
}

type groupResult struct {
	Kind                string          `json:"kind"`
	Count               int             `json:"count"`
	State               string          `json:"state"`
	Result              map[string]any  `json:"result,omitempty"`
	Message             string          `json:"message,omitempty"`
	OperationID         string          `json:"operationId,omitempty"`
	Items               []transferItem  `json:"items,omitempty"`
	Watching            bool            `json:"watching,omitempty"`
	Action              string          `json:"action,omitempty"`
	Dependencies        json.RawMessage `json:"dependencies,omitempty"`
	DependenciesOmitted int             `json:"dependenciesOmitted,omitempty"`
	Problem             string          `json:"problem,omitempty"`
}
type operationResult struct {
	Groups      []groupResult `json:"groups"`
	Ticket      string        `json:"ticket,omitempty"`
	Restriction string        `json:"restriction,omitempty"`
}

func (o *Operations) Preview(ctx context.Context, s Selection) (any, error) {
	p, err := o.prepare(ctx, s)
	if err != nil {
		return nil, err
	}
	result := operationResult{Groups: make([]groupResult, 0, len(p.groups))}
	if s.Action == "upload" {
		result.Restriction, err = o.uploadRestriction(ctx, s.Environment)
		if err != nil {
			return nil, err
		}
	}
	for i, g := range p.groups {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		doc, confirmation, err := o.preview(ctx, s.Action, g.kind, g.count, func(ctx context.Context) (map[string]any, error) {
			return o.dir.run(ctx, g.args(true))
		})
		if err == nil && (s.Action == "upload" || s.Action == "delete") && confirmation == nil {
			err = errors.New("the CLI did not retain the target from the preview")
		}
		r := groupResult{Kind: g.kind, Count: g.count, State: "preview", Result: doc}
		r.Dependencies, _ = doc["desktop_dependencies"].(json.RawMessage)
		r.DependenciesOmitted, _ = doc["desktop_dependencies_omitted"].(int)
		delete(doc, "desktop_dependencies")
		delete(doc, "desktop_dependencies_omitted")
		if err != nil || !completePreview(doc, g.count) {
			r.State = "failed"
			r.Message = "The group could not be previewed."
			if err != nil {
				r.Message = err.Error()
			}
			if s.Action == "upload" {
				failure, _ := doc["error"].(map[string]any)
				r.Problem, r.Message = publishIssue(failure, r.Message)
			}
			result.Groups = append(result.Groups, r)
			result.Restriction = "A complete preview is required before confirmation."
			return result, nil
		}
		result.Groups = append(result.Groups, r)
		p.groups[i].confirmation = confirmation
	}
	if result.Restriction == "" {
		result.Ticket, err = o.save(p)
	}
	return result, err
}

// A bulk preview must account for every item. Successful submission and
// partial-result documents are not confirmation previews.
func completePreview(doc map[string]any, count int) bool {
	single := func(item map[string]any) bool {
		plan, _ := item["plan"].(map[string]any)
		return item["error"] == nil && (item["status"] == "preview" || plan["mode"] == "preview")
	}
	if doc["error"] != nil {
		return false
	}
	if rows, ok := doc["items"].([]any); ok {
		if len(rows) != count || doc["status"] != "succeeded" {
			return false
		}
		for _, raw := range rows {
			row, _ := raw.(map[string]any)
			result, _ := row["result"].(map[string]any)
			if row["status"] != "succeeded" || !single(result) {
				return false
			}
		}
		return true
	}
	return count == 1 && single(doc)
}

// Download goes straight from the current site selection and workspace to pull.
// Every other action must use its reviewed, single-use confirmation.
func (o *Operations) Download(ctx context.Context, s Selection) (any, error) {
	if s.Action != "download" {
		return nil, errors.New("choose a site item to download")
	}
	if !o.executing.TryLock() {
		return nil, errors.New("another extension operation is being submitted")
	}
	defer o.executing.Unlock()
	p, err := o.prepare(ctx, s)
	if err != nil {
		return nil, err
	}
	return operationResult{Groups: executeGroups(ctx, o.dir.run, p.groups)}, nil
}

func (o *Operations) Confirm(ctx context.Context, ticket string) (any, error) {
	if !o.executing.TryLock() {
		return nil, errors.New("another extension operation is being submitted")
	}
	defer o.executing.Unlock()
	p, err := o.take(ticket)
	if err != nil {
		return nil, err
	}
	// A configured name can be reassigned and a local payload can change in
	// place. Check both before passing the original request to the CLI guards.
	fresh, err := o.prepare(ctx, p.selection)
	if err != nil {
		return nil, err
	}
	if !slices.Equal(p.roots, fresh.roots) || !slices.Equal(p.items, fresh.items) {
		return nil, errors.New("the selected item or destination changed; preview the selection again")
	}
	if p.selection.Action == "upload" {
		restriction, err := o.uploadRestriction(ctx, p.selection.Environment)
		if err != nil {
			return nil, err
		}
		if restriction != "" {
			return nil, errors.New(restriction)
		}
	}
	return operationResult{Groups: executeGroups(ctx, o.dir.run, p.groups)}, nil
}

func (o *Operations) save(plan operationPlan) (string, error) {
	o.mu.Lock()
	defer o.mu.Unlock()
	now := time.Now()
	for key, t := range o.tickets {
		if !now.Before(t.expires) {
			delete(o.tickets, key)
		}
	}
	if len(o.tickets) >= 128 {
		return "", errors.New("too many pending previews; confirm a pending preview or wait for it to expire")
	}
	key := rand.Text()
	o.tickets[key] = previewTicket{plan: plan, expires: now.Add(15 * time.Minute)}
	return key, nil
}
func (o *Operations) take(key string) (operationPlan, error) {
	o.mu.Lock()
	defer o.mu.Unlock()
	t, ok := o.tickets[key]
	delete(o.tickets, key)
	if !ok || !time.Now().Before(t.expires) {
		return operationPlan{}, errors.New("this preview expired or was already confirmed; preview the selection again")
	}
	return t.plan, nil
}

func (o *Operations) prepare(ctx context.Context, s Selection) (operationPlan, error) {
	var p operationPlan
	if len(s.Keys) < 1 || len(s.Keys) > 100 {
		return p, errors.New("select between 1 and 100 items")
	}
	rootKind := "workspace"
	switch s.Action {
	case "download":
		rootKind = "site"
	case "upload":
	case "move", "delete":
		if len(s.Keys) != 1 {
			return p, errors.New("select one local item")
		}
	default:
		return p, errors.New("unsupported extension operation")
	}
	if s.Source != rootKind {
		return p, errors.New("the operation is unavailable for this inventory")
	}
	if s.Action != "delete" && s.IncludeChanges || s.Action != "download" && (s.IncludePds || s.IncludeExtract != nil) ||
		s.Action != "upload" && (s.PublishName != "" || len(s.DatasourceBindings) != 0) ||
		(s.Action != "download" && s.Action != "upload") && s.Overwrite {
		return p, errors.New("the selected option is unavailable for this operation")
	}
	addRoot := func(source, id string) error {
		root, err := o.dir.RequireRoot(ctx, source, id)
		if err != nil {
			return err
		}
		p.roots = append(p.roots, rootIdentity{id: root.ID, identity: root.Identity, server: root.Server, site: root.Site, dir: root.Root})
		return nil
	}
	if err := addRoot(rootKind, s.ID); err != nil {
		return p, err
	}
	items, err := o.dir.Resolve(ctx, rootKind, s.ID, s.Action, s.Keys)
	if err != nil {
		return p, err
	}
	switch s.Action {
	case "move", "download":
		if s.Action == "move" && s.Workspace == s.ID {
			return p, errors.New("choose another destination workspace")
		}
		if err := addRoot("workspace", s.Workspace); err != nil {
			return p, err
		}
	case "upload":
		if err := addRoot("site", s.Environment); err != nil {
			return p, err
		}
		if _, err := o.dir.RequireProject(ctx, s.Environment, s.Project); err != nil {
			return p, err
		}
	}
	for _, item := range items {
		p.items = append(p.items, itemIdentity{kind: item.Kind, name: item.Name, luid: item.LUID, path: item.Path, canonical: item.Canonical, state: item.State, fingerprint: item.Fingerprint})
	}
	p.groups, err = operationGroups(s, items)
	s.Keys = slices.Clone(s.Keys)
	s.DatasourceBindings = slices.Clone(s.DatasourceBindings)
	if s.IncludeExtract != nil {
		extract := *s.IncludeExtract
		s.IncludeExtract = &extract
	}
	p.selection = s
	return p, err
}

func operationGroups(s Selection, items []Item) ([]commandGroup, error) {
	if len(items) == 0 {
		return nil, errors.New("select an item")
	}
	first := items[0]
	if s.Action == "upload" {
		if err := validatePublishOptions(s, items); err != nil {
			return nil, err
		}
	}
	if s.Action == "delete" || s.Action == "move" {
		if len(items) != 1 {
			return nil, errors.New("select one local item")
		}
		if !relativeItemPath(first.Path) {
			return nil, errors.New("invalid managed artifact path")
		}
		var args []string
		if s.Action == "move" {
			args = []string{"workspace", "artifact", "move", "--source", s.ID, "--destination", s.Workspace, "--artifact", first.Path}
		} else {
			args = []string{"workspace", "artifact", "delete", "--workspace", s.ID, "--artifact", first.Path}
			if s.IncludeChanges != (first.State == "dirty") {
				return nil, errors.New("deleting a changed item requires explicit acknowledgement of its current state")
			}
			if s.IncludeChanges {
				args = append(args, "--force")
			}
		}
		return []commandGroup{{kind: first.Kind, count: 1, command: args}}, nil
	}

	var groups []commandGroup
	seen := map[string]int{}
	for _, item := range items {
		if item.Kind != "workbook" && item.Kind != "datasource" && item.Kind != "flow" {
			return nil, errors.New("this item cannot be transferred")
		}
		idx, ok := seen[item.Kind]
		if !ok {
			idx = len(groups)
			seen[item.Kind] = idx
			var args []string
			switch s.Action {
			case "download":
				args = []string{"content", item.Kind, "pull", "--environment", s.ID, "--workspace", s.Workspace}
			case "upload":
				args = []string{"content", item.Kind, "publish", "--environment", s.Environment, "--workspace", s.ID, "--project-id", s.Project}
			default:
				return nil, errors.New("unsupported transfer")
			}
			groups = append(groups, commandGroup{kind: item.Kind, command: args, transfer: true})
		}
		g := &groups[idx]
		if s.Action == "download" {
			if item.LUID == "" {
				return nil, errors.New("the source item has no Tableau content ID")
			}
			g.command = append(g.command, "--id", item.LUID)
		} else {
			if !relativeItemPath(item.Path) {
				return nil, errors.New("invalid managed artifact path")
			}
			g.command = append(g.command, "--artifact", item.Path)
		}
		g.count++
	}
	for i := range groups {
		g := &groups[i]
		if name := strings.TrimSpace(s.PublishName); s.Action == "upload" && name != "" {
			g.command = append(g.command, "--name", name)
		}
		if s.Action == "upload" && g.kind == "workbook" {
			for _, binding := range s.DatasourceBindings {
				g.command = append(g.command, "--datasource-binding", binding.Source+"="+binding.TargetLUID)
			}
		}
		if s.Overwrite {
			g.command = append(g.command, "--overwrite")
		} else if s.Action == "upload" && g.kind == "datasource" {
			g.command = append(g.command, "--create")
		}
		if s.Action == "download" && g.kind == "workbook" {
			include := s.IncludeExtract == nil || *s.IncludeExtract
			g.command = append(g.command, "--include-extract="+strconv.FormatBool(include))
			if s.IncludePds {
				g.command = append(g.command, "--include-pds")
			}
		}
	}
	return groups, nil
}

func validatePublishOptions(s Selection, items []Item) error {
	if s.PublishName != "" {
		if len(items) != 1 {
			return errors.New("select one item to change its published name")
		}
		if strings.TrimSpace(s.PublishName) == "" || strings.ContainsAny(s.PublishName, "\x00\r\n") {
			return errors.New("enter a valid published name")
		}
	}
	if len(s.DatasourceBindings) == 0 {
		return nil
	}
	if len(items) != 1 || items[0].Kind != "workbook" {
		return errors.New("select one workbook to map published data sources")
	}
	if len(s.DatasourceBindings) > MaxPublishDependencies {
		return errors.New("too many published data source mappings")
	}
	sources := make(map[string]bool, len(s.DatasourceBindings))
	for _, binding := range s.DatasourceBindings {
		if strings.TrimSpace(binding.Source) == "" || strings.ContainsAny(binding.Source, "\x00\r\n") ||
			binding.TargetLUID == "" || strings.TrimSpace(binding.TargetLUID) != binding.TargetLUID ||
			strings.ContainsAny(binding.TargetLUID, "=\x00\r\n") || sources[binding.Source] {
			return errors.New("choose one exact destination for each published data source")
		}
		sources[binding.Source] = true
	}
	return nil
}

func (o *Operations) uploadRestriction(ctx context.Context, environment string) (string, error) {
	doc, err := o.dir.run(ctx, []string{"mutation", "status", "--environment", environment})
	if err != nil {
		return "", err
	}
	if restriction, _ := doc["restriction"].(string); restriction != "" {
		return restriction, nil
	}
	sites, _ := doc["sites"].([]any)
	for _, v := range sites {
		row, _ := v.(map[string]any)
		if row["environment"] == environment && row["enabled"] == true {
			return "", nil
		}
	}
	return "Remote mutations are disabled for this site.", nil
}

func executeGroups(ctx context.Context, run Run, groups []commandGroup) []groupResult {
	results := make([]groupResult, 0, len(groups))
	proceed := true
	for _, g := range groups {
		r := groupResult{Kind: g.kind, Count: g.count}
		if ctx.Err() != nil || !proceed {
			r.State = "skipped"
			r.Message = "This group was not submitted."
		} else {
			commandCtx := ctx
			if g.confirmation != nil {
				commandCtx = g.confirmation(ctx)
			}
			doc, err := run(commandCtx, g.args(false))
			r = transferStatus(doc)
			r.Kind, r.Count = g.kind, g.count
			if err != nil {
				failure, _ := doc["error"].(map[string]any)
				r.Message = err.Error()
				if r.Action == "upload" {
					r.Problem, r.Message = publishIssue(failure, r.Message)
				}
				switch failure["outcome"] {
				case "not_attempted", "not_applied":
					r.State = "failed"
				case "unknown":
					r.State = "unknown"
				case "partial":
					r.State = "partial"
				default:
					if r.State == "pending" || doc == nil {
						r.State = "unknown"
					} else if r.State != "partial" && r.State != "unknown" {
						r.State = "failed"
					}
				}
			}
			// A worker can have accepted a request even when submission
			// lost acknowledgement. Inspect its receipt before inferring failure.
			if err != nil && r.State == "unknown" && r.OperationID != "" {
				r.Watching = true
			}
			proceed = err == nil && (r.State == "succeeded" || r.State == "pending")
		}
		results = append(results, r)
	}
	return results
}

func findReceipt(doc map[string]any, depth int) string {
	if depth > 4 {
		return ""
	}
	if id, ok := doc["operation_id"].(string); ok && id != "" {
		return id
	}
	for _, k := range []string{"output", "tracking", "result", "operation"} {
		if child, ok := doc[k].(map[string]any); ok {
			if id := findReceipt(child, depth+1); id != "" {
				return id
			}
		}
	}
	return ""
}
func resultState(doc map[string]any) string {
	result := doc
	if sub, ok := result["output"].(map[string]any); ok {
		result = sub
	}
	status, _ := result["status"].(string)
	if status == "" {
		if sub, ok := result["result"].(map[string]any); ok {
			status, _ = sub["status"].(string)
		}
	}
	if status == "" {
		status, _ = result["state"].(string)
	}
	status = strings.ToLower(status)
	if strings.Contains(status, "partial") {
		return "partial"
	}
	switch status {
	case "queued", "running", "accepted", "pending", "started", "starting", "requested", "remote_pending", "in_progress", "submitted":
		return "pending"
	case "succeeded", "success", "completed", "complete", "finished", "moved", "deleted", "published", "pulled", "downloaded":
		return "succeeded"
	case "skipped":
		return "skipped"
	case "error", "failed", "canceled", "cancelled":
		return "failed"
	case "interrupted", "unknown", "indeterminate":
		return "unknown"
	}
	if doc["error"] != nil {
		return "failed"
	}
	return "unknown"
}

func (o *Operations) Inspect(ctx context.Context, id string) (any, error) {
	if id == "" || len(id) > 128 || strings.TrimSpace(id) != id || strings.ContainsAny(id, "/\\:\x00\r\n") {
		return nil, errors.New("invalid operation ID")
	}
	doc, err := o.dir.run(ctx, []string{"job", "inspect", "--operation-id", id})
	// A saved failed operation can be returned in the CLI error envelope.
	if err != nil && findReceipt(doc, 0) != id {
		return nil, err
	}
	if findReceipt(doc, 0) != id {
		return nil, errors.New("the CLI did not return the requested operation ID")
	}
	return transferStatus(doc), nil
}

// Job inspection and the first no-wait reply use the same CLI snapshots. Send
// only the status, artifact location and per-item outcome to the pane.
func transferStatus(doc map[string]any) groupResult {
	r := groupResult{State: resultState(doc), OperationID: findReceipt(doc, 0)}
	failure, _ := doc["error"].(map[string]any)
	payload := doc
	if out, ok := doc["output"].(map[string]any); ok {
		payload = out
	}
	op, _ := doc["operation"].(string)
	if op == "" {
		op, _ = payload["operation"].(string)
	}
	if op == "" {
		op, _ = failure["operation"].(string)
	}
	kind, verb, _ := strings.Cut(op, ".")
	switch verb {
	case "pull":
		r.Action, r.Kind = "download", kind
	case "publish":
		r.Action, r.Kind = "upload", kind
	}
	r.Message, _ = failure["summary"].(string)
	if r.Action == "upload" {
		r.Problem, r.Message = publishIssue(failure, r.Message)
	}
	// A saved error can include an artifact produced before a later step failed.
	switch failure["outcome"] {
	case "partial":
		r.State = "partial"
	case "unknown":
		r.State = "unknown"
	case "not_attempted", "not_applied":
		r.State = "failed"
	}
	tracking, _ := doc["tracking"].(map[string]any)
	pending, _ := payload["pending"].(float64)
	r.Watching = r.State == "pending" || (r.State == "partial" && (tracking["worker_alive"] == true || (tracking == nil && pending > 0)))
	items, batch := payload["items"].([]any)
	if !batch {
		item := transferItem{State: r.State}
		if projectedArtifact(payload, &item) {
			r.Items = []transferItem{item}
		}
		return r
	}
	for _, row := range items {
		entry, _ := row.(map[string]any)
		item := transferItem{State: resultState(entry)}
		item.Selector, _ = entry["selector"].(string)
		if fail, ok := entry["error"].(map[string]any); ok {
			item.Message, _ = fail["summary"].(string)
			if r.Action == "upload" {
				_, item.Message = publishIssue(fail, item.Message)
			}
		}
		detail, _ := entry["result"].(map[string]any)
		projectedArtifact(detail, &item)
		r.Items = append(r.Items, item)
	}
	return r
}

func publishIssue(failure map[string]any, message string) (string, string) {
	id, _ := failure["id"].(string)
	upstreamCode, _ := failure["upstream_code"].(string)
	switch {
	case strings.HasSuffix(id, ".conflict"):
		return "nameConflict", message + " Choose a different name or explicitly replace the existing item."
	case id == "workbook.publish.datasource_binding":
		return "datasourceBinding", "A selected data source could not be read on the destination site. Check your access or choose another."
	case id == "workbook.publish.datasource_unmapped":
		return "datasourceUnmapped", "Tableau could not find a published data source used by this workbook. Choose its published copy on the destination site."
	case id == "workbook.publish.failed" && upstreamCode == "403132":
		return "datasourceConnection", "Tableau could not connect to a data source used by this workbook (403132). Check the destination data source and its connection credentials."
	case id == "workbook.publish.datasource_bindings_changed", strings.HasSuffix(id, ".destination_changed"):
		return "destinationChanged", message
	default:
		return "", message
	}
}

func projectedArtifact(doc map[string]any, item *transferItem) bool {
	a, ok := doc["artifact"].(map[string]any)
	if !ok {
		return false
	}
	item.Name, _ = a["name"].(string)
	item.LUID, _ = a["source_luid"].(string)
	item.Workspace, _ = a["workspace"].(string)
	if p, _ := a["path"].(string); relativeItemPath(p) {
		item.Path = p
	}
	return true
}
