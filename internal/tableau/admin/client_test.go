package admin_test

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/iotest"

	coreauth "github.com/ahillspace/tadx/internal/auth"
	"github.com/ahillspace/tadx/internal/tableau"
	admin "github.com/ahillspace/tadx/internal/tableau/admin"
)

// errTestSessionRenewal keeps a fixed-token test session from signing in again.
var errTestSessionRenewal = errors.New("test session cannot sign in again")

func TestCreateTransportFailureAfterHTTPExecutionPreservesUnknown(t *testing.T) {
	var posts int
	client := admin.NewClient(tableau.NewTransport(&http.Client{Transport: roundTrip(func(r *http.Request) (*http.Response, error) {
		posts++
		return nil, errors.New("connection dropped after request")
	})}, "3.29", nil), session{}, "https://tableau.example")
	user, err := client.CreateUser(t.Context(), admin.CreateUserRequest{Name: "alex", SiteRole: "Viewer"})
	if err == nil || user.MutationStatus != "unknown" || user.Name != "alex" || user.RequestID != "" || !tableau.SubmissionAttempted(err) {
		t.Fatalf("CreateUser() = %#v, %v", user, err)
	}
	group, err := client.CreateGroup(t.Context(), admin.CreateGroupRequest{Name: "Authors"})
	if err == nil || group.MutationStatus != "unknown" || group.Name != "Authors" || group.RequestID != "" || !tableau.SubmissionAttempted(err) {
		t.Fatalf("CreateGroup() = %#v, %v", group, err)
	}
	if posts != 2 {
		t.Fatalf("HTTP calls = %d, want 2", posts)
	}
	user, err = client.CreateUser(t.Context(), admin.CreateUserRequest{SiteRole: "Viewer"})
	if err == nil || user.MutationStatus != "" || tableau.SubmissionAttempted(err) || posts != 2 {
		t.Fatalf("invalid local user create = %#v, %v, HTTP calls = %d", user, err, posts)
	}
	group, err = client.CreateGroup(t.Context(), admin.CreateGroupRequest{})
	if err == nil || group.MutationStatus != "" || tableau.SubmissionAttempted(err) || posts != 2 {
		t.Fatalf("invalid local group create = %#v, %v, HTTP calls = %d", group, err, posts)
	}
}

func TestClientRejectsWrongSuccessfulReadStatusWithRequestID(t *testing.T) {
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("X-Tableau-Request-Id", "read-uncertain")
		w.WriteHeader(http.StatusNoContent)
	}))
	defer server.Close()
	client := admin.NewClient(tableau.NewTransport(server.Client(), "3.29", nil), session{}, server.URL)
	checks := []func() error{
		func() error {
			_, err := client.ListUsers(context.Background(), admin.ListUsersRequest{PageNumber: 1, PageSize: 1})
			return err
		},
		func() error { _, err := client.GetUser(context.Background(), "user-1"); return err },
		func() error {
			_, err := client.ListGroups(context.Background(), admin.ListGroupsRequest{PageNumber: 1, PageSize: 1})
			return err
		},
		func() error {
			_, err := client.ListGroupUsers(context.Background(), "group-1", admin.PageRequest{PageNumber: 1, PageSize: 1})
			return err
		},
		func() error {
			_, err := client.GetPermissions(context.Background(), admin.PermissionRequest{ResourceKind: "workbook", ResourceLUID: "workbook-1"})
			return err
		},
	}
	for index, check := range checks {
		err := check()
		if err == nil || tableau.RequestID(err) != "read-uncertain" || !strings.Contains(err.Error(), "expected 200") {
			t.Errorf("check %d error = %v, request ID = %q", index, err, tableau.RequestID(err))
		}
	}
}

func TestClientRejectsWrongMutationStatusesAsUnknown(t *testing.T) {
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Tableau-Request-Id", "mutation-uncertain")
		switch {
		case r.Method == http.MethodPost && strings.Contains(r.URL.Path, "/groups/"):
			w.WriteHeader(http.StatusCreated)
		case r.Method == http.MethodPost:
			w.WriteHeader(http.StatusOK)
		case r.Method == http.MethodPut:
			w.WriteHeader(http.StatusCreated)
		case r.Method == http.MethodDelete:
			w.WriteHeader(http.StatusOK)
		}
		_, _ = io.WriteString(w, `<tsResponse><user id="user-1" name="alex"/><group id="group-1" name="Authors"/></tsResponse>`)
	}))
	defer server.Close()
	client := admin.NewClient(tableau.NewTransport(server.Client(), "3.29", nil), session{}, server.URL)
	user, err := client.CreateUser(context.Background(), admin.CreateUserRequest{Name: "alex", SiteRole: "Viewer", AuthSetting: "SAML"})
	if err == nil || user.MutationStatus != "unknown" || user.RequestID != "mutation-uncertain" || tableau.RequestID(err) != "mutation-uncertain" {
		t.Fatalf("CreateUser() = %#v, %v", user, err)
	}
	user, err = client.UpdateUser(context.Background(), "user-1", admin.UpdateUserRequest{SiteRole: new("Explorer")})
	if err == nil || user.MutationStatus != "unknown" || user.RequestID != "mutation-uncertain" {
		t.Fatalf("UpdateUser() = %#v, %v", user, err)
	}
	deleted, err := client.DeleteUser(context.Background(), "user-1")
	if err == nil || deleted.Status != "unknown" || deleted.RequestID != "mutation-uncertain" {
		t.Fatalf("DeleteUser() = %#v, %v", deleted, err)
	}
	group, err := client.CreateGroup(context.Background(), admin.CreateGroupRequest{Name: "Authors"})
	if err == nil || group.MutationStatus != "unknown" || group.RequestID != "mutation-uncertain" {
		t.Fatalf("CreateGroup() = %#v, %v", group, err)
	}
	group, err = client.UpdateGroup(context.Background(), "group-1", admin.UpdateGroupRequest{Name: new("Writers")})
	if err == nil || group.MutationStatus != "unknown" || group.RequestID != "mutation-uncertain" {
		t.Fatalf("UpdateGroup() = %#v, %v", group, err)
	}
	deleted, err = client.DeleteGroup(context.Background(), "group-1")
	if err == nil || deleted.Status != "unknown" || deleted.RequestID != "mutation-uncertain" {
		t.Fatalf("DeleteGroup() = %#v, %v", deleted, err)
	}
	member, err := client.AddGroupUser(context.Background(), "group-1", "user-1")
	if err == nil || member.Status != "unknown" || member.RequestID != "mutation-uncertain" {
		t.Fatalf("AddGroupUser() = %#v, %v", member, err)
	}
	member, err = client.RemoveGroupUser(context.Background(), "group-1", "user-1")
	if err == nil || member.Status != "unknown" || member.RequestID != "mutation-uncertain" {
		t.Fatalf("RemoveGroupUser() = %#v, %v", member, err)
	}
}

func TestClientRejectsBodiesForEmptyDeleteResponses(t *testing.T) {
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("X-Tableau-Request-Id", "body-uncertain")
		w.WriteHeader(http.StatusNoContent)
		// net/http suppresses a body for HTTP 204, so advertise an invalid body length.
		w.Header().Set("Content-Length", "1")
	}))
	defer server.Close()
	client := admin.NewClient(tableau.NewTransport(server.Client(), "3.29", nil), session{}, server.URL)
	// A custom transport is required because net/http normalizes 204 response bodies.
	client = admin.NewClient(tableau.NewTransport(&http.Client{Transport: roundTrip(func(*http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: http.StatusNoContent, Header: http.Header{"X-Tableau-Request-Id": []string{"body-uncertain"}}, Body: io.NopCloser(strings.NewReader("x"))}, nil
	})}, "3.29", nil), session{}, "https://tableau.example")
	for _, call := range []func() (admin.MutationResult, error){func() (admin.MutationResult, error) { return client.DeleteUser(context.Background(), "user-1") }, func() (admin.MutationResult, error) { return client.DeleteGroup(context.Background(), "group-1") }, func() (admin.MutationResult, error) {
		return client.RemoveGroupUser(context.Background(), "group-1", "user-1")
	}} {
		result, err := call()
		if err == nil || result.Status != "unknown" || result.RequestID != "body-uncertain" {
			t.Errorf("result = %#v, error = %v", result, err)
		}
	}
}

func TestClientRejectsEmptyOrMismatchedMemberAddResponse(t *testing.T) {
	responses := []string{"", `<tsResponse><user id="other" name="alex"/></tsResponse>`}
	for _, body := range responses {
		server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("X-Tableau-Request-Id", "member-uncertain")
			_, _ = io.WriteString(w, body)
		}))
		client := admin.NewClient(tableau.NewTransport(server.Client(), "3.29", nil), session{}, server.URL)
		result, err := client.AddGroupUser(context.Background(), "group-1", "user-1")
		server.Close()
		if err == nil || result.Status != "unknown" || result.RequestID != "member-uncertain" {
			t.Errorf("body %q result = %#v, error = %v", body, result, err)
		}
	}
}

func TestClientAddsGroupMemberWithDocumentedSingleEnvelope(t *testing.T) {
	var body string
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/api/3.29/sites/site-1/groups/group-1/users" {
			t.Errorf("request = %s %s", r.Method, r.URL.Path)
		}
		data, _ := io.ReadAll(r.Body)
		body = string(data)
		_, _ = io.WriteString(w, `<tsResponse><user id="user-1" name="alex" siteRole="Viewer"/></tsResponse>`)
	}))
	defer server.Close()
	client := admin.NewClient(tableau.NewTransport(server.Client(), "3.29", nil), session{}, server.URL)
	if _, err := client.AddGroupUser(context.Background(), "group-1", "user-1"); err != nil {
		t.Fatal(err)
	}
	want := `<tsRequest><user id="user-1"></user></tsRequest>`
	if body != want {
		t.Fatalf("request body = %q, want %q", body, want)
	}
}

type roundTrip func(*http.Request) (*http.Response, error)

func (f roundTrip) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

type session struct{}

func (session) String() string                           { return "admin test session" }
func (session) Authorize(*http.Request)                  {}
func (session) Renew(context.Context, http.Header) error { return errTestSessionRenewal }
func (session) SiteLUID() string                         { return "site-1" }
func (session) UserLUID() string                         { return "caller-1" }

var _ coreauth.Session = session{}

func TestClientListsAndGetsUsers(t *testing.T) {
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Tableau-Request-Id", "request-1")
		switch r.URL.Path {
		case "/api/3.29/sites/site-1/users":
			if r.URL.Query().Get("pageNumber") != "2" || r.URL.Query().Get("pageSize") != "25" || !strings.Contains(r.URL.Query().Get("filter"), "siteRole:eq:Viewer") {
				t.Errorf("query = %q", r.URL.RawQuery)
			}
			_, _ = io.WriteString(w, `<tsResponse><pagination pageNumber="2" pageSize="25" totalAvailable="26"/><users><user id="user-1" name="alex@example.com" fullName="Alex" email="notify@example.com" siteRole="Viewer" authSetting="SAML"><domain name="example"/></user></users></tsResponse>`)
		case "/api/3.29/sites/site-1/users/user-1":
			_, _ = io.WriteString(w, `<tsResponse><user id="user-1" name="alex@example.com" siteRole="Viewer"><domain name="example"/></user></tsResponse>`)
		default:
			t.Errorf("path = %q", r.URL.Path)
		}
	}))
	defer server.Close()
	client := admin.NewClient(tableau.NewTransport(server.Client(), "3.29", nil), session{}, server.URL)
	page, err := client.ListUsers(context.Background(), admin.ListUsersRequest{PageNumber: 2, PageSize: 25, SiteRole: "Viewer"})
	if err != nil || len(page.Items) != 1 || page.Items[0].LUID != "user-1" || page.Items[0].Domain != "example" || page.RequestID != "request-1" {
		t.Fatalf("ListUsers() = %#v, %v", page, err)
	}
	user, err := client.GetUser(context.Background(), "user-1")
	if err != nil || user.LUID != "user-1" {
		t.Fatalf("GetUser() = %#v, %v", user, err)
	}
}

func TestClientListsGroupsAndMembership(t *testing.T) {
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/3.29/sites/site-1/groups":
			_, _ = io.WriteString(w, `<tsResponse><pagination pageNumber="1" pageSize="10" totalAvailable="1"/><groups><group id="group-1" name="Authors" minimumSiteRole="Explorer"><domain name="local"/><import grantLicenseMode="onLogin" siteRole="Explorer"/></group></groups></tsResponse>`)
		case "/api/3.29/sites/site-1/groups/group-1/users":
			_, _ = io.WriteString(w, `<tsResponse><pagination pageNumber="1" pageSize="10" totalAvailable="1"/><users><user id="user-1" name="alex" siteRole="Viewer"/></users></tsResponse>`)
		default:
			t.Errorf("path = %q", r.URL.Path)
		}
	}))
	defer server.Close()
	client := admin.NewClient(tableau.NewTransport(server.Client(), "3.29", nil), session{}, server.URL)
	groups, err := client.ListGroups(context.Background(), admin.ListGroupsRequest{PageNumber: 1, PageSize: 10})
	if err != nil || len(groups.Items) != 1 || groups.Items[0].GrantLicenseMode != "onLogin" {
		t.Fatalf("ListGroups() = %#v, %v", groups, err)
	}
	members, err := client.ListGroupUsers(context.Background(), "group-1", admin.PageRequest{PageNumber: 1, PageSize: 10})
	if err != nil || len(members.Items) != 1 || members.Items[0].LUID != "user-1" {
		t.Fatalf("ListGroupUsers() = %#v, %v", members, err)
	}
}

func TestClientWritesExplicitUsersAndGroups(t *testing.T) {
	var requests []string
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		requests = append(requests, r.Method+" "+r.URL.Path+" "+string(body))
		w.Header().Set("X-Tableau-Request-Id", "mutation-1")
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/api/3.29/sites/site-1/users":
			w.WriteHeader(http.StatusCreated)
			_, _ = io.WriteString(w, `<tsResponse><user id="user-1" name="alex@example.com" siteRole="Viewer" authSetting="SAML"/></tsResponse>`)
		case r.Method == http.MethodPut && r.URL.Path == "/api/3.29/sites/site-1/users/user-1":
			_, _ = io.WriteString(w, `<tsResponse><user name="alex@example.com" fullName="Alex" siteRole="Explorer"/></tsResponse>`)
		case r.Method == http.MethodDelete:
			w.WriteHeader(http.StatusNoContent)
		case r.Method == http.MethodPost && r.URL.Path == "/api/3.29/sites/site-1/groups":
			w.WriteHeader(http.StatusCreated)
			_, _ = io.WriteString(w, `<tsResponse><group id="group-1" name="Authors"/></tsResponse>`)
		case r.Method == http.MethodPut && r.URL.Path == "/api/3.29/sites/site-1/groups/group-1":
			_, _ = io.WriteString(w, `<tsResponse><group id="group-1" name="Writers"/></tsResponse>`)
		case r.Method == http.MethodPost && r.URL.Path == "/api/3.29/sites/site-1/groups/group-1/users":
			_, _ = io.WriteString(w, `<tsResponse><user id="user-1" name="alex"/></tsResponse>`)
		default:
			t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
		}
	}))
	defer server.Close()
	client := admin.NewClient(tableau.NewTransport(server.Client(), "3.29", nil), session{}, server.URL)
	if _, err := client.CreateUser(context.Background(), admin.CreateUserRequest{Name: "alex@example.com", SiteRole: "Viewer", AuthSetting: "SAML"}); err != nil {
		t.Fatal(err)
	}
	if _, err := client.UpdateUser(context.Background(), "user-1", admin.UpdateUserRequest{FullName: new("Alex"), SiteRole: new("Explorer")}); err != nil {
		t.Fatal(err)
	}
	if _, err := client.DeleteUser(context.Background(), "user-1"); err != nil {
		t.Fatal(err)
	}
	if _, err := client.CreateGroup(context.Background(), admin.CreateGroupRequest{Name: "Authors", MinimumSiteRole: "Viewer"}); err != nil {
		t.Fatal(err)
	}
	if _, err := client.UpdateGroup(context.Background(), "group-1", admin.UpdateGroupRequest{Name: new("Writers")}); err != nil {
		t.Fatal(err)
	}
	if _, err := client.AddGroupUser(context.Background(), "group-1", "user-1"); err != nil {
		t.Fatal(err)
	}
	if _, err := client.RemoveGroupUser(context.Background(), "group-1", "user-1"); err != nil {
		t.Fatal(err)
	}
	if _, err := client.DeleteGroup(context.Background(), "group-1"); err != nil {
		t.Fatal(err)
	}
	joined := strings.Join(requests, "\n")
	for _, want := range []string{`siteRole="Viewer"`, `authSetting="SAML"`, `fullName="Alex"`, `<user id="user-1"></user>`} {
		if !strings.Contains(joined, want) {
			t.Errorf("requests missing %q:\n%s", want, joined)
		}
	}
	if strings.Contains(joined, "mapAssetsTo") {
		t.Fatalf("user delete inferred ownership transfer: %s", joined)
	}
}

func TestClientUpdateUserSendsExplicitFieldClear(t *testing.T) {
	var body string
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		data, _ := io.ReadAll(r.Body)
		body = string(data)
		_, _ = io.WriteString(w, `<tsResponse><user id="user-1" name="alex" siteRole="Viewer"/></tsResponse>`)
	}))
	defer server.Close()
	client := admin.NewClient(tableau.NewTransport(server.Client(), "3.29", nil), session{}, server.URL)
	// A clear-only update (explicit empty email) must be valid and must serialize email="".
	if _, err := client.UpdateUser(context.Background(), "user-1", admin.UpdateUserRequest{Email: new("")}); err != nil {
		t.Fatalf("clear-only update returned error: %v", err)
	}
	if !strings.Contains(body, `email=""`) {
		t.Fatalf("update request omitted explicit field clear: %q", body)
	}
	// A nil field pointer must still be omitted from the wire.
	if strings.Contains(body, "fullName") {
		t.Fatalf("update request included an unset field: %q", body)
	}
}

func TestClientNormalizesPermissionFacts(t *testing.T) {
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/3.29/sites/site-1/workbooks/workbook-1/permissions" {
			t.Errorf("path = %q", r.URL.Path)
		}
		_, _ = io.WriteString(w, `<tsResponse><permissions><parent type="Project" id="project-1"/><workbook id="workbook-1"/><granteeCapabilities><group id="group-1"/><capabilities><capability name="Read" mode="Allow"/></capabilities></granteeCapabilities></permissions></tsResponse>`)
	}))
	defer server.Close()
	client := admin.NewClient(tableau.NewTransport(server.Client(), "3.29", nil), session{}, server.URL)
	result, err := client.GetPermissions(context.Background(), admin.PermissionRequest{ResourceKind: "workbook", ResourceLUID: "workbook-1"})
	if err != nil || result.Source != "inherited" || len(result.Rules) != 1 || result.Rules[0].PrincipalType != "group" {
		t.Fatalf("GetPermissions() = %#v, %v", result, err)
	}
}

func TestGroupWritesPreserveIncompleteRejectionAsUnknown(t *testing.T) {
	client := admin.NewClient(tableau.NewTransport(&http.Client{Transport: roundTrip(func(*http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: 403, Header: http.Header{"X-Tableau-Request-Id": {"truncated"}}, Body: io.NopCloser(iotest.ErrReader(io.ErrUnexpectedEOF))}, nil
	})}, "3.29", nil), session{}, "https://tableau.example")
	created, err := client.CreateGroup(t.Context(), admin.CreateGroupRequest{Name: "Authors"})
	if err == nil || created.MutationStatus != "unknown" || created.RequestID != "truncated" {
		t.Errorf("create=%+v err=%v", created, err)
	}
	updated, err := client.UpdateGroup(t.Context(), "g", admin.UpdateGroupRequest{Name: new("Writers")})
	if err == nil || updated.MutationStatus != "unknown" || updated.RequestID != "truncated" || updated.LUID != "" {
		t.Errorf("update=%+v err=%v", updated, err)
	}
	added, err := client.AddGroupUser(t.Context(), "g", "u")
	if err == nil || added.Status != "unknown" || added.ResourceLUID != "u" || added.RequestID != "truncated" {
		t.Errorf("add=%+v err=%v", added, err)
	}
	removed, err := client.RemoveGroupUser(t.Context(), "g", "u")
	if err == nil || removed.Status != "unknown" || removed.ResourceLUID != "u" || removed.RequestID != "truncated" {
		t.Errorf("remove=%+v err=%v", removed, err)
	}
}

func TestGroupCreateSetupFailureNotSubmitted(t *testing.T) {
	client := admin.NewClient(nil, session{}, "https://tableau.example")
	created, err := client.CreateGroup(t.Context(), admin.CreateGroupRequest{Name: "Authors"})
	if err == nil || created.MutationStatus != "not_attempted" || created.RequestID != "" {
		t.Errorf("create=%+v err=%v", created, err)
	}
}

func TestClientRejectsShortListPages(t *testing.T) {
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Tableau-Request-Id", "short-page")
		rows := `<users><user id="u1" name="Alex"/></users>`
		if strings.HasSuffix(r.URL.Path, "/groups") {
			rows = `<groups><group id="g1" name="Team"/></groups>`
		}
		_, _ = io.WriteString(w, `<tsResponse><pagination pageNumber="1" pageSize="25" totalAvailable="2"/>`+rows+`</tsResponse>`)
	}))
	defer server.Close()
	client := admin.NewClient(tableau.NewTransport(server.Client(), "3.29", nil), session{}, server.URL)
	_, userErr := client.ListUsers(t.Context(), admin.ListUsersRequest{PageNumber: 1, PageSize: 25})
	_, groupErr := client.ListGroups(t.Context(), admin.ListGroupsRequest{PageNumber: 1, PageSize: 25})
	for kind, err := range map[string]error{"users": userErr, "groups": groupErr} {
		if err == nil || tableau.RequestID(err) != "short-page" || !strings.Contains(err.Error(), "inconsistent pagination") {
			t.Errorf("%s short page error = %v", kind, err)
		}
	}
}
