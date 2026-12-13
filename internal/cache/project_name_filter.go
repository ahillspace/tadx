package cache

import (
	"context"
	"database/sql"
	"errors"
)

type projectFilterUnavailableError struct{}

func (projectFilterUnavailableError) Error() string {
	return "project-name filtering requires complete cached project and datasource scopes with canonical content project identities; refresh projects and datasources"
}
func (projectFilterUnavailableError) CacheProjectRefreshRequired() bool { return true }

// Implicit projects belong to the current generation, while an explicit
// project inventory can survive several subsequent content refreshes.
func cachedProjects(ctx context.Context, tx *sql.Tx, query ResourceQuery, meta generationMeta) (resourceScopeSnapshot, string, []any, error) {
	snapshot, err := currentResourceScopeSnapshot(ctx, tx, query.Environment, query.Site, "project")
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return snapshot, "", nil, err
	}
	if meta.generatedAt.After(snapshot.generatedAt) {
		var complete bool
		// A partial read changes observed_at without advancing the scope timestamp.
		err = tx.QueryRowContext(ctx, `SELECT complete AND NOT EXISTS (
			SELECT 1 FROM resource_entries WHERE environment=? AND site=? AND kind='project' AND observed_at>?
		) FROM generation_scopes WHERE generation_key=? AND scope='projects'`,
			query.Environment, query.Site, meta.generatedAt.UTC().Format(generationTimeLayout), meta.key).Scan(&complete)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return snapshot, "", nil, err
		}
		if complete {
			snapshot = resourceScopeSnapshot{id: meta.id, generatedAt: meta.generatedAt, complete: true}
			return snapshot, `SELECT luid AS project_id,name AS project_name,project_path AS current_path FROM catalog_records WHERE generation_key=? AND kind='project'`, []any{meta.key}, nil
		}
	}
	return snapshot, `SELECT luid AS project_id,name AS project_name,project_path AS current_path FROM resource_entries WHERE environment=? AND site=? AND kind='project'`, []any{query.Environment, query.Site}, nil
}
