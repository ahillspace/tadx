package admin_test

import (
	"context"
	"errors"
	"testing"

	resource "github.com/ahillspace/tadx/internal/resources/admin"
	tableau "github.com/ahillspace/tadx/internal/tableau/admin"
)

type permissionReads struct {
	fakeClient
	calls int
}

func (c *permissionReads) GetPermissions(context.Context, tableau.PermissionRequest) (tableau.PermissionSet, error) {
	c.calls++
	if c.calls == 1 {
		return tableau.PermissionSet{}, errors.New("first read failed")
	}
	return tableau.PermissionSet{RequestID: "read"}, nil
}

func TestInspectorOnlySharesSuccessfulReadsAfterAuthorization(t *testing.T) {
	client := &permissionReads{fakeClient: fakeClient{groups: []tableau.Group{{LUID: "g1", Name: "First"}}}}
	var denied error
	adapter := resource.NewAdapter(client, func(string) error { return denied })
	inspector := resource.NewInspector(adapter)
	group := resource.GroupSelector{LUID: "g1"}
	request := tableau.PermissionRequest{ResourceKind: "workbook", ResourceLUID: "w1"}
	if _, err := inspector.GetPermissions(t.Context(), request); err == nil {
		t.Fatal("expected first permission failure")
	}
	if p, err := inspector.GetPermissions(t.Context(), request); err != nil || p.RequestID != "read" {
		t.Fatalf("second read = %+v, %v", p, err)
	}
	if _, err := inspector.ResolveGroup(t.Context(), group, false); err != nil {
		t.Fatal(err)
	}
	denied = errors.New("denied")
	if _, err := inspector.ResolveGroup(t.Context(), group, false); !errors.Is(err, denied) {
		t.Fatalf("cached group authorization = %v", err)
	}
	if _, err := inspector.GetPermissions(t.Context(), request); !errors.Is(err, denied) {
		t.Fatalf("cached permissions authorization = %v", err)
	}
	denied = nil
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := inspector.GetPermissions(ctx, request); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled read = %v", err)
	}
	client.groups[0].Name = "Changed"
	if g, err := adapter.ResolveGroup(t.Context(), group, false); err != nil || g.Group.Name != "Changed" {
		t.Fatalf("fresh group = %+v, %v", g, err)
	}
}
