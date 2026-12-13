package workspace_test

import (
	"context"
	"errors"
	"strings"
	"testing"

	workspaceaction "github.com/ahillspace/tadx/actions/workspace"
	"github.com/ahillspace/tadx/internal/errs"
)

type deleteWorkspaceStore struct {
	failure error
	deleted bool
	dirty   bool
}

func (s *deleteWorkspaceStore) ResolveWorkspace(context.Context, string, bool) (workspaceaction.DeletionTarget, error) {
	return workspaceaction.DeletionTarget{Workspace: workspaceaction.Workspace{Name: "dev", ID: "ws_1", Root: "root"}, Dirty: s.dirty}, nil
}
func (s *deleteWorkspaceStore) DeleteWorkspace(context.Context, workspaceaction.WorkspaceDeleteRequest) error {
	s.deleted = true
	return s.failure
}
func TestDeleteWorkspacePreviewDoesNotDelete(t *testing.T) {
	s := &deleteWorkspaceStore{}
	out, err := (&workspaceaction.Service{WorkspaceStore: s}).DeleteWorkspace(t.Context(), workspaceaction.DeleteWorkspaceInput{Name: "dev"}, true)
	if err != nil {
		t.Fatal(err)
	}
	if s.deleted || out.Result != nil {
		t.Fatalf("output=%#v deleted=%t", out, s.deleted)
	}
}
func TestDeleteWorkspaceDirtyDeleteRequiresForce(t *testing.T) {
	s := &deleteWorkspaceStore{dirty: true}
	if _, err := (&workspaceaction.Service{WorkspaceStore: s}).DeleteWorkspace(t.Context(), workspaceaction.DeleteWorkspaceInput{Name: "dev"}, false); err == nil {
		t.Fatal("dirty delete succeeded")
	}
	if _, err := (&workspaceaction.Service{WorkspaceStore: s}).DeleteWorkspace(t.Context(), workspaceaction.DeleteWorkspaceInput{Name: "dev", Force: true}, false); err != nil {
		t.Fatal(err)
	}
}

type stagedFilesError struct{}

func (stagedFilesError) Error() string               { return "unlink failed" }
func (stagedFilesError) StagedWorkspacePath() string { return "staged" }

func TestDeleteWorkspaceReportsCleanupAndDurabilityFailures(t *testing.T) {
	store := &deleteWorkspaceStore{failure: errors.Join(errInstalled, stagedFilesError{})}
	out, err := (&workspaceaction.Service{WorkspaceStore: store}).DeleteWorkspace(t.Context(), workspaceaction.DeleteWorkspaceInput{Name: "dev"}, false)
	failure := errs.Structure(err).Error
	if !errors.Is(err, errInstalled) || !errors.Is(err, stagedFilesError{}) ||
		out.Result == nil || out.Result.StagedPath != "staged" || out.Result.Status != "unregistered" ||
		failure.Failed != "cleanup" || !strings.Contains(failure.Summary, "durable") ||
		!strings.Contains(failure.CorrectiveAction, "permissions") || !strings.Contains(failure.CorrectiveAction, "configuration") {
		t.Fatalf("partial result: %#v failure: %#v", out.Result, failure)
	}
}
