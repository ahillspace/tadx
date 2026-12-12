package workspace_test

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"

	workspaceaction "github.com/ahillspace/tadx/actions/workspace"
	"github.com/ahillspace/tadx/internal/config"
	"github.com/ahillspace/tadx/internal/errs"
)

var errInstalled = fmt.Errorf("update workspace registry: %w", &config.InstalledError{Err: errors.New("sync failed")})

const installedID = "ws_22222222222222222222222222222222"

type installedCreator struct{ copyFailed bool }

func (installedCreator) Create(_ context.Context, input workspaceaction.CreateInput) (workspaceaction.Registration, error) {
	return workspaceaction.Registration{Workspace: workspaceaction.Workspace{Name: input.Name, ID: installedID, Root: "root"}, Registered: true}, errInstalled
}

func (c installedCreator) Clone(_ context.Context, input workspaceaction.CloneInput) (workspaceaction.Registration, error) {
	return workspaceaction.Registration{Workspace: workspaceaction.Workspace{Name: input.Name, ID: installedID, Root: "root"}, Registered: !c.copyFailed}, errInstalled
}

type installedDeleteStore struct{ deleteWorkspaceStore }

func (*installedDeleteStore) DeleteWorkspace(context.Context, workspaceaction.WorkspaceDeleteRequest) error {
	return errInstalled
}

func assertConfirmedPersistence(t *testing.T, err error, id, resource, verb string) {
	t.Helper()
	payload := errs.Structure(err).Error
	if !errors.Is(err, errInstalled) {
		t.Fatalf("lost installed configuration error: %v", err)
	}
	if payload.Retryable == nil || *payload.Retryable || !strings.Contains(payload.CorrectiveAction, "tadx workspace list --full") || strings.Contains(payload.CorrectiveAction, "rerun") {
		t.Fatalf("expected nonretryable workspace verification, got %#v", payload)
	}
	if payload.ID != id || payload.Resource != resource || payload.Outcome != errs.OutcomeConfirmed || payload.Phase != errs.PhasePersistence || strings.Contains(payload.Summary, "failed") || !strings.Contains(payload.Summary, verb) {
		t.Fatalf("error = %#v", payload)
	}
}

func TestCreateReportsInstalledRegistrationAsConfirmed(t *testing.T) {
	_, err := (&workspaceaction.Service{Creator: installedCreator{}}).Create(t.Context(), workspaceaction.CreateInput{Name: "dev"})
	assertConfirmedPersistence(t, err, "workspace.create.failed", installedID, "created")
}

func TestCloneReportsInstalledRegistrationAsConfirmed(t *testing.T) {
	_, err := (&workspaceaction.Service{Cloner: installedCreator{}}).Clone(t.Context(), workspaceaction.CloneInput{Source: "source", Name: "copy"})
	assertConfirmedPersistence(t, err, "workspace.clone.failed", installedID, "cloned")
}

func TestDeleteReportsInstalledUnregistrationAsConfirmed(t *testing.T) {
	_, err := (&workspaceaction.Service{WorkspaceStore: &installedDeleteStore{}}).DeleteWorkspace(t.Context(), workspaceaction.DeleteWorkspaceInput{Name: "dev"}, false)
	assertConfirmedPersistence(t, err, "workspace.delete.failed", "ws_1", "unregistered")
}

func TestCloneReportsInstalledRegistrationWithoutCopy(t *testing.T) {
	_, err := (&workspaceaction.Service{Cloner: installedCreator{copyFailed: true}}).Clone(t.Context(), workspaceaction.CloneInput{Source: "source", Name: "copy"})
	payload := errs.Structure(err).Error
	if !strings.Contains(payload.CorrectiveAction, "check the destination") {
		t.Fatalf("missing clone recovery guidance: %q", payload.CorrectiveAction)
	}
	if payload.ID != "workspace.clone.failed" || payload.Resource != installedID || payload.Phase != errs.PhasePersistence || payload.Outcome != errs.OutcomeUnknown || payload.Retryable == nil || *payload.Retryable || !strings.Contains(payload.Summary, "registration") || !strings.Contains(payload.Summary, "not installed") || strings.Contains(payload.Summary, "durable") {
		t.Fatalf("error = %#v", payload)
	}
}

type installedRegistry struct{ workspaceaction.Workspace }

func (r installedRegistry) Register(context.Context, workspaceaction.RegisterInput) (workspaceaction.Registration, error) {
	return workspaceaction.Registration{Workspace: r.Workspace, Registered: true}, errInstalled
}

func (r installedRegistry) SetDefault(context.Context, workspaceaction.SetDefaultInput) (workspaceaction.Workspace, error) {
	return r.Workspace, errInstalled
}

func (r installedRegistry) Unregister(context.Context, workspaceaction.UnregisterInput) (workspaceaction.Workspace, error) {
	return r.Workspace, errInstalled
}

func TestRegisterReportsInstalledRegistrationAsConfirmed(t *testing.T) {
	registry := installedRegistry{workspaceaction.Workspace{Name: "dev", ID: installedID, Root: "root"}}
	_, err := (&workspaceaction.Service{Registrar: registry}).Register(t.Context(), workspaceaction.RegisterInput{Path: "root"})
	assertConfirmedPersistence(t, err, "workspace.register.failed", installedID, "registered")
}

func TestSetDefaultReportsInstalledSelectionAsConfirmed(t *testing.T) {
	registry := installedRegistry{workspaceaction.Workspace{Name: "dev", ID: installedID, Root: "root"}}
	_, err := (&workspaceaction.Service{Setter: registry}).SetDefault(t.Context(), workspaceaction.SetDefaultInput{Name: "dev"})
	assertConfirmedPersistence(t, err, "workspace.set-default.failed", installedID, "default")
}

func TestUnregisterReportsInstalledRemovalAsConfirmed(t *testing.T) {
	registry := installedRegistry{workspaceaction.Workspace{Name: "dev", ID: installedID, Root: "root"}}
	_, err := (&workspaceaction.Service{Registry: registry}).Unregister(t.Context(), workspaceaction.UnregisterInput{Name: "dev"})
	assertConfirmedPersistence(t, err, "workspace.unregister.failed", installedID, "unregistered")
}

func TestUnregisterReportsInvalidRegistrationByName(t *testing.T) {
	registry := installedRegistry{workspaceaction.Workspace{Name: "broken", Status: "invalid", Violations: []string{"id"}}}
	_, err := (&workspaceaction.Service{Registry: registry}).Unregister(t.Context(), workspaceaction.UnregisterInput{Name: "broken"})
	assertConfirmedPersistence(t, err, "workspace.unregister.failed", "broken", "unregistered")
}
