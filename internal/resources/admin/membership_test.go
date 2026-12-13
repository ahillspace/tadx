package admin_test

import (
	"errors"
	"testing"

	resource "github.com/ahillspace/tadx/internal/resources/admin"
)

func TestGroupMembersRequiresInspectBeforeReading(t *testing.T) {
	client := &fakeClient{}
	denied := errors.New("denied")
	adapter := resource.NewAdapter(client, func(id string) error {
		if id != "admin.group.inspect" {
			t.Fatalf("unexpected capability %s", id)
		}
		return denied
	})
	if _, err := adapter.GroupMembers(t.Context(), "g"); !errors.Is(err, denied) || client.memberPages != 0 || client.groupPages != 0 {
		t.Fatalf("err=%v member pages=%d group pages=%d", err, client.memberPages, client.groupPages)
	}
}
