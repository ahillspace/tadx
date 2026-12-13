package artifact

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"

	"github.com/ahillspace/tadx/internal/fsreplace"
	"github.com/ahillspace/tadx/internal/pathspec"
)

// Move recovery evidence cannot be reconciled from one workspace alone: the
// other workspace may have committed. Snapshot validation shares these names.
const (
	maxMovePreviewEntries = 100000
	moveStagePrefix       = ".tadx-move-stage-"
	moveSourcePrefix      = ".tadx-move-source-"
)

// MoveRequest moves one exact managed artifact between named workspace roots.
type MoveRequest struct {
	SourceWorkspace        string
	DestinationWorkspace   string
	DestinationWorkspaceID string
	Selector               Selector
}

type moveOperations struct {
	rename    func(string, string) error
	removeAll func(string) error
}

func defaultMoveOperations() moveOperations {
	return moveOperations{rename: fsreplace.Rename, removeAll: os.RemoveAll}
}

// Move preserves one managed artifact's bytes and identity.
func Move(ctx context.Context, request MoveRequest) (Item, error) {
	item, err := moveWithOperations(ctx, request, defaultMoveOperations())
	return item, withWorkspaceRelativePaths(err, request.SourceWorkspace, request.DestinationWorkspace)
}

// PreviewMove validates source identity and destination containment/collision
// without locks, staging directories, copies, or renames.
func PreviewMove(ctx context.Context, request MoveRequest) (_ Item, err error) {
	defer func() { err = withWorkspaceRelativePaths(err, request.SourceWorkspace, request.DestinationWorkspace) }()
	sourceRoot, err := validateWorkspaceRoot(request.SourceWorkspace)
	if err != nil {
		return Item{}, err
	}
	destinationRoot, err := validateWorkspaceRoot(request.DestinationWorkspace)
	if err != nil {
		return Item{}, err
	}
	if err := requireWorkspaceIdentity(destinationRoot, request.DestinationWorkspaceID); err != nil {
		return Item{}, err
	}
	if sameFilesystemPath(sourceRoot, destinationRoot) {
		return Item{}, errors.New("source and destination workspaces must differ")
	}
	source, err := resolveArtifactSnapshot(ctx, sourceRoot, request.Selector, maxMovePreviewEntries)
	if err != nil {
		return Item{}, err
	}
	if _, err := removalBackups(ctx, sourceRoot, source); err != nil {
		return Item{}, err
	}
	if _, err := moveDestination(ctx, destinationRoot, source); err != nil {
		return Item{}, err
	}
	return source, nil
}

// moveDestination is read-only. Execution repeats the preview checks under
// both workspace locks, before creating any staging directory.
func moveDestination(ctx context.Context, root string, source Item) (string, error) {
	if pathspec.Escapes(source.Path) {
		return "", fmt.Errorf("artifact path escapes workspace root: %q", source.Path)
	}
	destination := filepath.Join(root, filepath.FromSlash(source.Path))
	if err := validateArtifactDirectory(root, source.Kind, destination); err != nil {
		return "", err
	}
	if _, err := os.Lstat(destination); err == nil {
		return "", errors.New("destination artifact already exists")
	} else if !errors.Is(err, os.ErrNotExist) {
		return "", err
	}

	// A rename can give the same Tableau source a different directory.
	// Include standalone backups without running pull recovery. Installing
	// a live identity can cause recovery to discard its displaced backup.
	parent := filepath.Dir(destination)
	if _, err := os.Lstat(parent); errors.Is(err, os.ErrNotExist) {
		return destination, nil
	} else if err != nil {
		return "", err
	}
	var existing string
	var err error
	switch source.Kind {
	case "lineage":
		existing, _, err = findStandaloneLineage(parent, filepath.Base(parent), source.ServerOrigin, source.SiteLUID, source.LUID, source.lineageScope)
	case "workbook":
		existing, _, err = findWorkbookIdentity(parent, source.ServerOrigin, source.SiteLUID, source.LUID, true)
	case "datasource":
		lookup := newDatasourceLookup(source.LUID)
		lookup.includeBackups = true
		existing, _, err = lookup.findManaged(ctx, parent, source.ServerOrigin, source.SiteLUID, source.LUID)
	case "flow":
		existing, _, err = findFlow(parent, source.ServerOrigin, source.SiteLUID, source.LUID)
	case "pulse-definition":
		existing, _, err = findPulseDefinition(parent, source.ServerOrigin, source.SiteLUID, source.LUID)
	}
	if err != nil {
		return "", err
	}
	if existing != "" {
		if hiddenArtifactEntry(filepath.Base(existing)) {
			return "", fmt.Errorf("destination %s backup %q has the same Tableau source identity. Complete recovery before moving", source.Kind, filepath.Base(existing))
		}
		return "", fmt.Errorf("destination already contains a %s artifact with the same Tableau source identity", source.Kind)
	}
	return destination, nil
}

func moveWithOperations(ctx context.Context, request MoveRequest, operations moveOperations) (Item, error) {
	if operations.rename == nil {
		operations.rename = fsreplace.Rename
	}
	if operations.removeAll == nil {
		operations.removeAll = os.RemoveAll
	}
	sourceRoot, err := validateWorkspaceRoot(request.SourceWorkspace)
	if err != nil {
		return Item{}, fmt.Errorf("source workspace: %w", err)
	}
	destinationRoot, err := validateWorkspaceRoot(request.DestinationWorkspace)
	if err != nil {
		return Item{}, fmt.Errorf("destination workspace: %w", err)
	}
	if sameFilesystemPath(sourceRoot, destinationRoot) {
		return Item{}, errors.New("source and destination workspaces must differ")
	}
	ownedRoots, release, err := lockWorkspaces(ctx, sourceRoot, destinationRoot)
	if err != nil {
		return Item{}, err
	}
	defer release()
	sourceRoot, destinationRoot = ownedRoots[0], ownedRoots[1]
	if err := requireWorkspaceIdentity(destinationRoot, request.DestinationWorkspaceID); err != nil {
		return Item{}, err
	}
	source, err := Resolve(ctx, sourceRoot, request.Selector)
	if err != nil {
		return Item{}, err
	}
	destinationPath, err := moveDestination(ctx, destinationRoot, source)
	if err != nil {
		return Item{}, err
	}
	if err := retireRefreshBackups(ctx, sourceRoot, source, operations.removeAll); err != nil {
		return Item{}, err
	}
	destinationParent := filepath.Dir(destinationPath)
	if err := os.MkdirAll(destinationParent, 0o700); err != nil {
		return Item{}, err
	}
	if err := validateArtifactDirectory(destinationRoot, source.Kind, destinationParent); err != nil {
		return Item{}, err
	}
	stage, err := os.MkdirTemp(destinationParent, moveStagePrefix)
	if err != nil {
		return Item{}, err
	}
	defer os.RemoveAll(stage)
	if err := copyManagedDirectory(ctx, filepath.Join(sourceRoot, filepath.FromSlash(source.Path)), stage); err != nil {
		return Item{}, err
	}
	staged, err := inspectArtifact(ctx, destinationRoot, source.Kind, stage)
	if err != nil {
		return Item{}, fmt.Errorf("verify staged artifact: %w", err)
	}
	if !sameArtifactSnapshot(staged, source) {
		return Item{}, errors.New("staged artifact identity or fingerprint changed")
	}
	currentSource, err := Resolve(ctx, sourceRoot, Selector{Path: source.Path, Kind: source.Kind, LUID: source.LUID})
	if err != nil || !sameArtifactSnapshot(currentSource, source) {
		return Item{}, errors.New("source artifact changed while the move was staged")
	}
	sourcePath := filepath.Join(sourceRoot, filepath.FromSlash(source.Path))
	tombstone, err := os.MkdirTemp(filepath.Dir(sourcePath), moveSourcePrefix)
	if err != nil {
		return Item{}, err
	}
	if err := os.Remove(tombstone); err != nil {
		return Item{}, err
	}
	if err := operations.rename(sourcePath, tombstone); err != nil {
		return Item{}, fmt.Errorf("stage source artifact removal: %w", err)
	}
	seized, err := inspectArtifact(ctx, sourceRoot, source.Kind, tombstone)
	if err != nil || !sameArtifactSnapshot(seized, source) || !sameArtifactSnapshot(seized, staged) {
		if restoreErr := operations.rename(tombstone, sourcePath); restoreErr != nil {
			return Item{}, fmt.Errorf("source artifact changed at move commit and restoration failed: %v", restoreErr)
		}
		return Item{}, errors.New("source artifact changed at move commit")
	}
	if err := operations.rename(stage, destinationPath); err != nil {
		if restoreErr := operations.rename(tombstone, sourcePath); restoreErr != nil {
			return Item{}, fmt.Errorf("install destination artifact: %w; source remains in a recovery tombstone because restoration failed: %v", err, restoreErr)
		}
		return Item{}, fmt.Errorf("install destination artifact: %w", err)
	}
	moved, err := inspectArtifact(ctx, destinationRoot, source.Kind, destinationPath)
	if err == nil && !sameArtifactSnapshot(moved, staged) {
		err = errors.New("artifact identity or fingerprint changed")
	}
	verification := "verify installed destination artifact"
	if err == nil {
		// An editor can still save through a file opened before the rename.
		verification = "verify source artifact before cleanup"
		var tree string
		tree, err = artifactTreeFingerprint(ctx, tombstone)
		if err == nil && tree != source.TreeFingerprint {
			err = errors.New("source artifact changed during destination installation")
		}
	}
	if err != nil {
		// The installed directory may contain concurrent edits. Leave it
		// in place rather than moving it back under deferred stage cleanup.
		if restoreErr := operations.rename(tombstone, sourcePath); restoreErr != nil {
			recovery := filepath.ToSlash(filepath.Join(filepath.Dir(source.Path), filepath.Base(tombstone)))
			return Item{}, fmt.Errorf("%s %q: %w. Inspect the destination. Source restoration failed, recover from %q: %v", verification, source.Path, err, recovery, restoreErr)
		}
		return Item{}, fmt.Errorf("%s %q: %w. Source restored. Inspect the destination before retrying", verification, source.Path, err)
	}
	if err := operations.removeAll(tombstone); err != nil {
		moved.Warnings = append(moved.Warnings, "The artifact moved successfully, but source transaction cleanup is incomplete.")
	}
	return moved, nil
}

func copyManagedDirectory(ctx context.Context, source, destination string) error {
	entries, err := os.ReadDir(source)
	if err != nil {
		return err
	}
	for _, entry := range entries {
		if err := ctx.Err(); err != nil {
			return err
		}
		from := filepath.Join(source, entry.Name())
		to := filepath.Join(destination, entry.Name())
		info, err := os.Lstat(from)
		if err != nil {
			return err
		}
		if info.Mode()&os.ModeSymlink != 0 {
			return fmt.Errorf("artifact entry %q must not be a symbolic link", entry.Name())
		}
		if info.IsDir() {
			if err := os.Mkdir(to, 0o700); err != nil {
				return err
			}
			if err := copyManagedDirectory(ctx, from, to); err != nil {
				return err
			}
			continue
		}
		if !info.Mode().IsRegular() {
			return fmt.Errorf("artifact entry %q must be a regular file or directory", entry.Name())
		}
		if err := copyManagedFile(ctx, from, to, info.Mode().Perm()); err != nil {
			return err
		}
	}
	return nil
}

func copyManagedFile(ctx context.Context, source, destination string, mode os.FileMode) error {
	input, err := os.Open(source)
	if err != nil {
		return err
	}
	defer input.Close()
	output, err := os.OpenFile(destination, os.O_WRONLY|os.O_CREATE|os.O_EXCL, mode)
	if err != nil {
		return err
	}
	_, copyErr := io.Copy(output, &contextReader{ctx: ctx, reader: input})
	if copyErr == nil {
		// Creation applies the process umask, but the snapshot includes permissions.
		copyErr = output.Chmod(mode)
	}
	if copyErr == nil {
		copyErr = output.Sync()
	}
	closeErr := output.Close()
	if copyErr != nil {
		return copyErr
	}
	return closeErr
}

type contextReader struct {
	ctx    context.Context
	reader io.Reader
}

func (r *contextReader) Read(buffer []byte) (int, error) {
	if err := r.ctx.Err(); err != nil {
		return 0, err
	}
	return r.reader.Read(buffer)
}

func sameFilesystemPath(left, right string) bool {
	if filepath.Clean(left) == filepath.Clean(right) {
		return true
	}
	leftInfo, leftErr := os.Stat(left)
	rightInfo, rightErr := os.Stat(right)
	return leftErr == nil && rightErr == nil && os.SameFile(leftInfo, rightInfo)
}
