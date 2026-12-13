package admin_test

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"

	resource "github.com/ahillspace/tadx/internal/resources/admin"
	tableau "github.com/ahillspace/tadx/internal/tableau/admin"
)

type fakeClient struct {
	users        []tableau.User
	groups       []tableau.Group
	members      []tableau.User
	userPages    int
	groupPages   int
	memberPages  int
	userFilters  []string
	groupFilters []string
	filterUsers  bool
}

func (f *fakeClient) ListUsers(_ context.Context, in tableau.ListUsersRequest) (tableau.UserPage, error) {
	f.userPages++
	f.userFilters = append(f.userFilters, in.Name)
	items := f.users
	if f.filterUsers && in.Name != "" {
		items = nil
		for _, user := range f.users {
			if user.Name == in.Name {
				items = append(items, user)
			}
		}
	}
	page := userPage(items, in.PageNumber, in.PageSize)
	page.RequestID = fmt.Sprintf("request-%d", in.PageNumber)
	return page, nil
}
func (f *fakeClient) GetUser(_ context.Context, luid string) (tableau.User, error) {
	for _, item := range f.users {
		if item.LUID == luid {
			return item, nil
		}
	}
	return tableau.User{}, nil
}
func (f *fakeClient) ListGroups(_ context.Context, in tableau.ListGroupsRequest) (tableau.GroupPage, error) {
	f.groupPages++
	f.groupFilters = append(f.groupFilters, in.Name)
	page := groupPage(f.groups, in.PageNumber, in.PageSize)
	return page, nil
}
func (f *fakeClient) ListGroupUsers(_ context.Context, _ string, in tableau.PageRequest) (tableau.UserPage, error) {
	f.memberPages++
	return userPage(f.members, in.PageNumber, in.PageSize), nil
}
func (f *fakeClient) CreateUser(context.Context, tableau.CreateUserRequest) (tableau.User, error) {
	return tableau.User{}, nil
}
func (f *fakeClient) UpdateUser(context.Context, string, tableau.UpdateUserRequest) (tableau.User, error) {
	return tableau.User{}, nil
}
func (f *fakeClient) DeleteUser(context.Context, string) (tableau.MutationResult, error) {
	return tableau.MutationResult{}, nil
}
func (f *fakeClient) CreateGroup(context.Context, tableau.CreateGroupRequest) (tableau.Group, error) {
	return tableau.Group{}, nil
}
func (f *fakeClient) UpdateGroup(context.Context, string, tableau.UpdateGroupRequest) (tableau.Group, error) {
	return tableau.Group{}, nil
}
func (f *fakeClient) DeleteGroup(context.Context, string) (tableau.MutationResult, error) {
	return tableau.MutationResult{}, nil
}
func (f *fakeClient) AddGroupUser(context.Context, string, string) (tableau.MutationResult, error) {
	return tableau.MutationResult{}, nil
}
func (f *fakeClient) RemoveGroupUser(context.Context, string, string) (tableau.MutationResult, error) {
	return tableau.MutationResult{}, nil
}
func (f *fakeClient) GetPermissions(context.Context, tableau.PermissionRequest) (tableau.PermissionSet, error) {
	return tableau.PermissionSet{}, nil
}
func (f *fakeClient) CreatePermission(context.Context, tableau.PermissionMutationRequest) (tableau.MutationResult, error) {
	return tableau.MutationResult{}, nil
}
func (f *fakeClient) DeletePermission(context.Context, tableau.PermissionMutationRequest) (tableau.MutationResult, error) {
	return tableau.MutationResult{}, nil
}

func TestAdapterResolvesExactUsersAndRejectsAmbiguity(t *testing.T) {
	client := &fakeClient{users: []tableau.User{{LUID: "u1", Name: "alex", Email: "shared@example.com"}, {LUID: "u2", Name: "jules", Email: "shared@example.com"}}}
	adapter := resource.NewAdapter(client)
	user, err := adapter.ResolveUser(context.Background(), resource.UserSelector{LUID: "u1"})
	if err != nil || user.LUID != "u1" {
		t.Fatalf("ResolveUser(LUID) = %#v, %v", user, err)
	}
	_, err = adapter.ResolveUser(context.Background(), resource.UserSelector{Username: "shared@example.com"})
	if err == nil || !strings.Contains(err.Error(), "no resource matches") {
		t.Fatalf("ResolveUser(non-username) error = %v", err)
	}
}

func TestAdapterUsernameFilterCoversAllMatchingPagesAndFallsBackForUnsafeValues(t *testing.T) {
	users := make([]tableau.User, 1001)
	for index := range users {
		users[index] = tableau.User{LUID: fmt.Sprintf("u-%04d", index), Name: "duplicate"}
	}
	client := &fakeClient{users: users, filterUsers: true}
	adapter := resource.NewAdapter(client)
	if _, err := adapter.ResolveUser(t.Context(), resource.UserSelector{Username: "duplicate"}); err == nil || !strings.Contains(err.Error(), "ambiguous") {
		t.Fatal("duplicate username was not rejected as ambiguous")
	}
	if client.userPages != 2 || fmt.Sprint(client.userFilters) != "[duplicate duplicate]" {
		t.Fatalf("matching pages=%d filters=%v", client.userPages, client.userFilters)
	}
	client.users = []tableau.User{{LUID: "u-sensitive", Name: "user,&"}, {LUID: "u-other", Name: "other", Email: "user,&"}}
	client.userPages, client.userFilters = 0, nil
	user, err := adapter.ResolveUser(t.Context(), resource.UserSelector{Username: "user,&"})
	if err != nil || user.LUID != "u-sensitive" || client.userPages != 1 || fmt.Sprint(client.userFilters) != "[]" {
		t.Fatalf("filter-sensitive resolution = %#v, error=%v, pages=%d, filters=%v", user, err, client.userPages, client.userFilters)
	}
	exists, err := adapter.UserExists(t.Context(), "user,&")
	if err != nil || !exists || client.userFilters[len(client.userFilters)-1] != "" {
		t.Fatalf("name/email collision check = %t, error=%v, filters=%v", exists, err, client.userFilters)
	}
	client.users = client.users[1:]
	if exists, err := adapter.UserExists(t.Context(), "user,&"); err != nil || !exists {
		t.Fatalf("email-only collision = %t, error=%v", exists, err)
	}
}

func TestAdapterUserLookupPreservesRequestIDAndAmbiguityOrder(t *testing.T) {
	users := make([]tableau.User, 1001)
	for i := range users {
		users[i] = tableau.User{LUID: fmt.Sprintf("u-%04d", len(users)-i), Name: "other"}
	}
	users[0].Name, users[1000].Name = "first,", "last,"
	users[1000].Email = "last@example.com"
	adapter := resource.NewAdapter(&fakeClient{users: users})
	for name, request := range map[string]string{"first,": "request-1", "last,": "request-2"} {
		user, err := adapter.ResolveUser(t.Context(), resource.UserSelector{Username: name})
		if err != nil || user.RequestID != request {
			t.Fatalf("%q: request = %q, error = %v", name, user.RequestID, err)
		}
	}
	if exists, err := adapter.UserExists(t.Context(), "last@example.com"); err != nil || !exists {
		t.Fatalf("email collision = %t, error = %v", exists, err)
	}
	users[0].Name = "last,"
	if _, err := adapter.ResolveUser(t.Context(), resource.UserSelector{Username: "last,"}); err == nil || !strings.Contains(err.Error(), "matches LUIDs [u-0001, u-1001]") {
		t.Fatalf("ambiguous username error = %v", err)
	}
}

func TestAdapterGroupNameFiltersPreserveExactResolution(t *testing.T) {
	groups := make([]tableau.Group, 1001)
	for i := range groups {
		groups[i] = tableau.Group{LUID: fmt.Sprintf("g-%04d", i), Name: "authors"}
	}
	client := &fakeClient{groups: groups}
	adapter := resource.NewAdapter(client)
	for _, tc := range []struct{ name, filter string }{
		{"Authors", "Authors"},
		{"A,B", ""},
		{"A&B", ""},
	} {
		name := tc.name
		groups[0].Name, groups[1000].Name = "authors", "authors"
		client.groupFilters = nil
		if exists, err := adapter.GroupExists(t.Context(), name); err != nil || exists {
			t.Fatalf("%q inexact collision = %t, error = %v", name, exists, err)
		}
		groups[1000].Name = name
		if exists, err := adapter.GroupExists(t.Context(), name); err != nil || !exists {
			t.Fatalf("%q exact collision = %t, error = %v", name, exists, err)
		}
		detail, err := adapter.ResolveGroup(t.Context(), resource.GroupSelector{Name: name}, false)
		if err != nil || detail.Group.LUID != groups[1000].LUID {
			t.Fatalf("%q resolution = %#v, error = %v", name, detail, err)
		}
		groups[0].Name = name
		if _, err := adapter.ResolveGroup(t.Context(), resource.GroupSelector{Name: name}, false); err == nil || !strings.Contains(err.Error(), "ambiguous") {
			t.Fatalf("%q ambiguity error = %v", name, err)
		}
		if !slices.Equal(client.groupFilters, slices.Repeat([]string{tc.filter}, 8)) {
			t.Fatalf("%q filters = %q", name, client.groupFilters)
		}
	}
	client.groupFilters = nil
	detail, err := adapter.ResolveGroup(t.Context(), resource.GroupSelector{LUID: groups[0].LUID, Name: "ignored"}, false)
	if err != nil || detail.Group.LUID != groups[0].LUID || !slices.Equal(client.groupFilters, []string{"", ""}) {
		t.Fatalf("ID resolution = %#v, error = %v, filters = %q", detail, err, client.groupFilters)
	}
}

func TestAdapterResolvesGroupsAndAllDirectMembers(t *testing.T) {
	client := &fakeClient{groups: []tableau.Group{{LUID: "g1", Name: "Authors"}}, members: []tableau.User{{LUID: "u2", Name: "b"}, {LUID: "u1", Name: "a"}}}
	adapter := resource.NewAdapter(client)
	detail, err := adapter.ResolveGroup(context.Background(), resource.GroupSelector{Name: "Authors"}, true)
	if err != nil || detail.Group.LUID != "g1" || len(detail.Members) != 2 || detail.Members[0].LUID != "u1" {
		t.Fatalf("ResolveGroup() = %#v, %v", detail, err)
	}
	if client.groupPages != 1 || client.memberPages != 1 {
		t.Fatalf("pages = group %d, member %d", client.groupPages, client.memberPages)
	}
}

func TestAdapterKeepsCrossPageConflictsBeforeCollisionDecisions(t *testing.T) {
	users := make([]tableau.User, 1001)
	groups := make([]tableau.Group, 1001)
	for i := range users {
		users[i] = tableau.User{LUID: fmt.Sprintf("u-%04d", i), Name: "target"}
		groups[i] = tableau.Group{LUID: fmt.Sprintf("g-%04d", i), Name: "target"}
	}
	users[1000] = tableau.User{LUID: users[0].LUID, Name: "changed"}
	groups[1000] = tableau.Group{LUID: groups[0].LUID, Name: "changed"}
	for _, kind := range []string{"user", "group", "member"} {
		t.Run(kind, func(t *testing.T) {
			client := &fakeClient{users: users, groups: groups, members: users}
			adapter := resource.NewAdapter(client)
			var err error
			switch kind {
			case "user":
				_, err = adapter.UserExists(t.Context(), "target")
			case "group":
				_, err = adapter.GroupExists(t.Context(), "target")
			case "member":
				client.groups = groups[:1]
				_, err = adapter.ResolveGroup(t.Context(), resource.GroupSelector{LUID: groups[0].LUID}, true)
			}
			if err == nil || !strings.Contains(err.Error(), "repeated identities") {
				t.Fatalf("conflicting later page was lost: %v", err)
			}
		})
	}
}

func userPage(items []tableau.User, number, size int) tableau.UserPage {
	start := (number - 1) * size
	if start > len(items) {
		start = len(items)
	}
	end := start + size
	if end > len(items) {
		end = len(items)
	}
	return tableau.UserPage{Number: number, Size: size, Total: len(items), Items: append([]tableau.User(nil), items[start:end]...)}
}
func groupPage(items []tableau.Group, number, size int) tableau.GroupPage {
	start := (number - 1) * size
	if start > len(items) {
		start = len(items)
	}
	end := start + size
	if end > len(items) {
		end = len(items)
	}
	return tableau.GroupPage{Number: number, Size: size, Total: len(items), Items: append([]tableau.Group(nil), items[start:end]...)}
}

func TestAdapterRejectsIdenticalRepeatedResolutionRows(t *testing.T) {
	users := make([]tableau.User, 1001)
	groups := make([]tableau.Group, 1001)
	for i := range users {
		users[i] = tableau.User{LUID: fmt.Sprintf("u-%04d", i), Name: "user"}
		groups[i] = tableau.Group{LUID: fmt.Sprintf("g-%04d", i), Name: "group"}
	}
	users[1000] = users[0]
	groups[1000] = groups[0]
	for _, kind := range []string{"user", "group"} {
		t.Run(kind, func(t *testing.T) {
			adapter := resource.NewAdapter(&fakeClient{users: users, groups: groups})
			var err error
			if kind == "user" {
				_, err = adapter.ResolveUser(t.Context(), resource.UserSelector{Username: "missing"})
			} else {
				_, err = adapter.GroupExists(t.Context(), "missing")
			}
			if err == nil || !strings.Contains(err.Error(), "repeated identities") {
				t.Fatalf("incomplete %s inventory trusted absence: %v", kind, err)
			}
		})
	}
}

func TestAdapterRejectsRepeatedListRows(t *testing.T) {
	adapter := resource.NewAdapter(&fakeClient{
		users:  []tableau.User{{LUID: "u1", Name: "Alex"}, {LUID: "u1", Name: "Alex"}},
		groups: []tableau.Group{{LUID: "g1", Name: "Team"}, {LUID: "g1", Name: "Team"}},
	})
	if _, err := adapter.ListUsers(t.Context(), tableau.ListUsersRequest{PageNumber: 1, PageSize: 25}); err == nil {
		t.Error("listed the same user twice")
	}
	if _, err := adapter.ListGroups(t.Context(), tableau.ListGroupsRequest{PageNumber: 1, PageSize: 25}); err == nil {
		t.Error("listed the same group twice")
	}
}
