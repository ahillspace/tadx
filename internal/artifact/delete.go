package artifact

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/ahillspace/tadx/internal/fsreplace"
	"github.com/ahillspace/tadx/internal/pathspec"
)

// A retained tombstone can follow either completed deletion or failed restore.
// Snapshot validation shares this producer-owned name without inferring outcome.
const deleteTombstonePrefix = ".tadx-delete-"

// DeleteRequest removes one exact revalidated managed artifact.
type DeleteRequest struct {
	Workspace           string
	ExpectedWorkspaceID string
	Expected            Item
}

type deleteOperations struct {
	rename    func(string, string) error
	removeAll func(string) error
}

func defaultDeleteOperations() deleteOperations {
	return deleteOperations{rename: fsreplace.Rename, removeAll: os.RemoveAll}
}

// ResolveRemovalSource checks a delete or move source without changing its
// recovery state. Execution rechecks under the source workspace lock.
func ResolveRemovalSource(ctx context.Context, workspace string, selector Selector) (Item, error) {
	source, err := Resolve(ctx, workspace, selector)
	if err != nil {
		return Item{}, err
	}
	if _, err := removalBackups(ctx, workspace, source); err != nil {
		return Item{}, withWorkspaceRelativePaths(err, workspace)
	}
	return source, nil
}

// Delete revalidates and removes one exact managed artifact.
func Delete(ctx context.Context, request DeleteRequest) (Item, error) {
	item, err := deleteWithOperations(ctx, request, defaultDeleteOperations())
	return item, withWorkspaceRelativePaths(err, request.Workspace)
}

func deleteWithOperations(ctx context.Context, request DeleteRequest, operations deleteOperations) (Item, error) {
	if operations.rename == nil {
		operations.rename = fsreplace.Rename
	}
	if operations.removeAll == nil {
		operations.removeAll = os.RemoveAll
	}
	if request.Expected.Path == "" || request.Expected.Kind == "" || request.Expected.LUID == "" {
		return Item{}, errors.New("artifact delete requires an exact planned identity")
	}
	root, err := validateWorkspaceRoot(request.Workspace)
	if err != nil {
		return Item{}, err
	}
	handle, err := lockWorkspace(ctx, root, defaultDirectoryOperations())
	if err != nil {
		return Item{}, err
	}
	defer func() { _ = handle.Release() }()
	root = handle.Root()
	current, err := Resolve(ctx, root, Selector{Path: request.Expected.Path, Kind: request.Expected.Kind, LUID: request.Expected.LUID, ExpectedWorkspaceID: request.ExpectedWorkspaceID})
	if err != nil {
		return Item{}, err
	}
	if !sameArtifactSnapshot(current, request.Expected) {
		return Item{}, errors.New("artifact changed after deletion was planned")
	}
	// Defense in depth: Resolve only ever yields a validated, within-root
	// artifacts/<kind>/<component> path, but this is a destructive mutation
	// boundary, so assert non-escape locally before joining onto the root.
	if pathspec.Escapes(current.Path) {
		return Item{}, fmt.Errorf("artifact path escapes workspace root: %q", current.Path)
	}
	if err := retireRefreshBackups(ctx, root, current, operations.removeAll); err != nil {
		return Item{}, err
	}
	target := filepath.Join(root, filepath.FromSlash(current.Path))
	parent := filepath.Dir(target)
	tombstone, err := os.MkdirTemp(parent, deleteTombstonePrefix)
	if err != nil {
		return Item{}, err
	}
	// Until the artifact is renamed into the tombstone, the reserved temp
	// directory is transient scaffolding; clean it up on any early error path so
	// it cannot leak. Once staged, the artifact lives there and the explicit
	// restore/removeAll logic below owns its lifecycle, so leave it untouched.
	tombstoneStaged := false
	defer func() {
		if !tombstoneStaged {
			_ = operations.removeAll(tombstone)
		}
	}()
	if err := os.Remove(tombstone); err != nil {
		return Item{}, err
	}
	if err := operations.rename(target, tombstone); err != nil {
		return Item{}, fmt.Errorf("stage artifact deletion: %w", err)
	}
	tombstoneStaged = true
	seized, err := inspectArtifact(ctx, root, current.Kind, tombstone)
	if err != nil || !sameArtifactSnapshot(seized, request.Expected) {
		if restoreErr := operations.rename(tombstone, target); restoreErr != nil {
			return Item{}, fmt.Errorf("artifact changed while deletion was staged and restoration failed: %v", restoreErr)
		}
		return Item{}, errors.New("artifact changed while deletion was staged")
	}
	if err := operations.removeAll(tombstone); err != nil {
		current.Warnings = append(current.Warnings, "The artifact was deleted, but transaction cleanup is incomplete.")
	}
	return current, nil
}

// Recovery treats a backup without a live source as an interrupted refresh.
// Resolve every matching backup while the current generation is still present.
// An unconfirmed backup may contain an edit that was never installed.
func removalBackups(ctx context.Context, workspace string, source Item) ([]string, error) {
	var prefix, pending string
	switch source.Kind {
	case "workbook":
		prefix, pending = backupPrefix, workbookPendingSuffix
	case "datasource":
		prefix, pending = datasourceBackupPrefix, datasourcePendingSuffix
	default:
		return nil, nil
	}
	root := filepath.Join(workspace, "artifacts", source.Kind)
	entries, err := os.ReadDir(root)
	if err != nil {
		return nil, err
	}
	var backups []string
	for _, entry := range entries {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if !strings.HasPrefix(entry.Name(), prefix) || !isRealDirectory(entry) {
			continue
		}
		backup := filepath.Join(root, entry.Name())
		var matches bool
		var err error
		if source.Kind == "workbook" {
			var metadata WorkbookMetadata
			metadata, err = readMetadata(backup)
			matches = sameSourceIdentity(metadata, source.ServerOrigin, source.SiteLUID, source.LUID)
		} else {
			var metadata DatasourceMetadata
			metadata, err = readDatasourceMetadata(backup)
			matches = sameDatasourceSourceIdentity(metadata, source.ServerOrigin, source.SiteLUID, source.LUID)
		}
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return nil, fmt.Errorf("inspect %s backup %q: %w", source.Kind, entry.Name(), err)
		}
		if !matches {
			continue
		}
		if strings.HasSuffix(entry.Name(), pending) {
			return nil, fmt.Errorf("unconfirmed %s backup %q conflicts with this artifact. Complete recovery before moving or deleting it", source.Kind, entry.Name())
		}
		backups = append(backups, backup)
	}
	return backups, nil
}

// The caller holds the source workspace lock. Persist cleanup before removing
// the live source so a later pull cannot restore an obsolete generation.
func retireRefreshBackups(ctx context.Context, workspace string, source Item, removeAll func(string) error) error {
	backups, err := removalBackups(ctx, workspace, source)
	if err != nil || len(backups) == 0 {
		return err
	}
	for _, backup := range backups {
		if err := removeAll(backup); err != nil {
			return fmt.Errorf("remove committed %s backup %q: %w", source.Kind, filepath.Base(backup), err)
		}
	}
	if err := fsreplace.SyncDir(filepath.Dir(backups[0])); err != nil {
		return fmt.Errorf("sync %s backup cleanup: %w", source.Kind, err)
	}
	return nil
}
