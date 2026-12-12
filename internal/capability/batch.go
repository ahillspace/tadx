package capability

import (
	"slices"
	"sync"

	"github.com/ahillspace/tadx/internal/batchspec"
)

// BatchOptions returns an independent copy of the executable batch metadata.
func BatchOptions() map[string]batchspec.Options {
	source := canonicalBatchOptions()
	result := make(map[string]batchspec.Options, len(source))
	for id, options := range source {
		options.Selectors = slices.Clone(options.Selectors)
		options.NativeSelections = slices.Clone(options.NativeSelections)
		options.Identities = slices.Clone(options.Identities)
		for i := range options.Identities {
			options.Identities[i].Flags = slices.Clone(options.Identities[i].Flags)
		}
		result[id] = options
	}
	return result
}

var canonicalBatchOptions = sync.OnceValue(func() map[string]batchspec.Options {
	result := make(map[string]batchspec.Options)
	selectors := func(id string, names ...string) { result[id] = batchspec.Options{Selectors: names} }
	for _, id := range []string{
		"content.label.inspect", "content.label.delete", "catalog.audit", "datasource.schema",
		"project.move", "project.delete", "admin.group.update", "admin.group.delete",
		"pulse.definition.inspect", "pulse.definition.pull", "pulse.definition.delete",
		"pulse.metric.inspect", "pulse.metric.fork", "pulse.metric.followers", "pulse.metric.delete",
		"lineage.pull",
	} {
		selectors(id, "id")
	}
	for _, id := range []string{
		"admin.label.value.inspect", "admin.label.value.update", "admin.label.value.delete",
		"admin.label.category.inspect", "admin.label.category.create", "admin.label.category.update", "admin.label.category.delete",
	} {
		selectors(id, "name")
	}
	selectors("pulse.definition.create")
	for _, kind := range []string{"workbook", "datasource", "flow"} {
		selectors(kind+".move", "id")
		selectors(kind+".update", "id")
		selectors(kind+".delete", "id")
		selectors(kind+".inspect", "id", "name")
		selectors(kind+".pull", "id", "name")
		selectors(kind+".publish", "id", "artifact", "artifact-name", "file")
	}
	selectors("project.create", "name")
	selectors("project.inspect", "id", "project")
	selectors("project.update", "id", "project")
	// Live --all can refresh the cache, but the filters still identify independent reads.
	result["project.list"] = batchspec.Options{Selectors: []string{"parent-id"}, RequestIdentity: true}
	selectors("content.label.list", "target-id")
	selectors("content.label.update", "id", "target-id")
	for _, kind := range []string{"database", "table", "column"} {
		selectors("catalog."+kind+".update", "id")
		selectors("catalog."+kind+".inspect", "id", "metadata-id")
	}
	selectors("catalog.table.list", "database-id")
	selectors("catalog.column.list", "table-id")
	selectors("pulse.metric.list", "definition-id")
	for _, kind := range []string{"user", "group"} {
		selectors("admin."+kind+".create", "name")
	}
	selectors("admin.user.inspect", "id", "name", "username")
	selectors("admin.group.inspect", "id", "name")
	selectors("job.inspect", "id")
	selectors("admin.user.update", "id", "username")
	selectors("admin.user.delete", "id", "username")
	for _, operation := range []string{"add", "remove"} {
		selectors("admin.group.member."+operation, "user-id", "username", "group-id")
	}
	for _, operation := range []string{"inspect", "create", "delete"} {
		selectors("admin.permission."+operation, "id", "principal-id", "principal-username")
	}
	for _, operation := range []string{"create", "delete"} {
		id := "admin.permission." + operation
		options := result[id]
		options.NativeSelections = []string{"capability"}
		result[id] = options
	}
	selectors("pulse.definition.publish", "id", "artifact", "artifact-name")
	selectors("pulse.metric.follow", "id", "user-id", "group-id")
	selectors("pulse.metric.unfollow", "id", "subscription-id", "user-id", "group-id")
	selectors("workspace.move", "artifact", "id")
	selectors("workspace.artifact.delete", "artifact", "id")
	selectors("workspace.clean", "workspace")
	for _, id := range []string{"workspace.delete", "workspace.unregister"} {
		result[id] = batchspec.Options{Positional: true}
	}
	// Conflict identities describe the state an action owns, independently of
	// desired values and of the dimension used by shorthand repetition.
	identity := func(id string, names ...string) {
		options := result[id]
		options.Identities = []batchspec.Identity{{Flags: names}}
		result[id] = options
	}
	for _, kind := range []string{"workbook", "datasource", "flow"} {
		options := result[kind+".pull"]
		options.Identities = []batchspec.Identity{
			{Selector: "id", Flags: []string{"id", "workspace"}},
			{Flags: []string{"name", "project", "workspace"}},
		}
		result[kind+".pull"] = options
	}
	for _, kind := range []string{"workbook", "datasource", "flow"} {
		for _, operation := range []string{"move", "update", "delete", "publish"} {
			id := kind + "." + operation
			options := result[id]
			options.ResolveTargets = true
			result[id] = options
		}
	}
	for _, id := range []string{
		"project.create", "project.update", "project.move", "admin.user.update", "admin.user.delete", "content.label.update",
		"admin.group.member.add", "admin.group.member.remove",
		"admin.permission.create", "admin.permission.delete", "workspace.move", "workspace.artifact.delete",
		"lineage.pull", "pulse.definition.pull", "pulse.definition.create", "pulse.definition.publish",
	} {
		options := result[id]
		options.ResolveTargets = true
		result[id] = options
	}
	identity("pulse.metric.follow", "id", "user-id", "group-id")
	identity("pulse.metric.unfollow", "subscription-id", "id", "user-id", "group-id")
	identity("pulse.metric.fork", "id", "period", "days", "filter", "exclude-filter")
	identity("workspace.clean", "workspace", "class")
	// Read-only repetitions preserve their complete request semantics. Read
	// projections and filters do not create a conflicting mutation domain.
	for _, definitions := range [][]Definition{canonicalDefinitions, metadataDefinitions} {
		for _, definition := range definitions {
			options, ok := result[definition.ID]
			if ok && !definition.RemoteMutation && !definition.LocalWrite {
				options.RequestIdentity = true
				result[definition.ID] = options
			}
		}
	}
	return result
})
