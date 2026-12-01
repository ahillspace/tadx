package datasource_test

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"

	"github.com/ahillspace/tadx/internal/tableau"
	ds "github.com/ahillspace/tadx/internal/tableau/datasource"
	"github.com/ahillspace/tadx/internal/value"
)

const sourceID = "aaaaaaaa-aaaa-aaaa-aaaa-aaaaaaaaaaaa"
const copyID = "bbbbbbbb-bbbb-bbbb-bbbb-bbbbbbbbbbbb"
const tdsBase = "/api/3.30/tds/sites/site-1/"

func tdsFixture(t *testing.T, version string, handle http.HandlerFunc) *ds.Client {
	t.Helper()
	server := httptest.NewTLSServer(handle)
	t.Cleanup(server.Close)
	return ds.NewClient(tableau.NewTransport(server.Client(), version, nil), session{}, server.URL)
}

func TestTDSCheckoutAndPublishWire(t *testing.T) {
	calls := 0
	client := tdsFixture(t, "3.30", func(w http.ResponseWriter, r *http.Request) {
		calls++
		if r.Method != "POST" || r.Header.Get("X-Tableau-Auth") == "" || r.URL.RawQuery != "" {
			t.Errorf("unexpected request %s %s", r.Method, r.URL)
		}
		switch r.URL.Path {
		case tdsBase + "datasource/" + sourceID + "/workcopy":
			if r.ContentLength != 0 {
				t.Error("checkout has a body")
			}
			w.WriteHeader(201)
			io.WriteString(w, `{"tdsWorkCopy":{"workCopyLuid":"`+copyID+`"}}`)
		case tdsBase + "workcopy/" + copyID + "/publish":
			body, _ := io.ReadAll(r.Body)
			if !sameJSON(string(body), `{"datasource":{"name":"New sales","description":""}}`) {
				t.Errorf("publish body %s", body)
			}
			w.WriteHeader(201)
			io.WriteString(w, `{"tdsWorkCopy":{"datasourceLuid":"`+sourceID+`"}}`)
		default:
			t.Errorf("path %s", r.URL.Path)
		}
	})
	got, err := client.CreateWorkCopy(t.Context(), sourceID)
	if err != nil || got.Status != "acknowledged" || got.WorkCopyLUID != copyID {
		t.Fatalf("%#v %v", got, err)
	}
	desc := ""
	got, err = client.PublishWorkCopy(t.Context(), copyID, "New sales", &desc)
	if err != nil || got.Status != "acknowledged" || got.DatasourceLUID != sourceID || calls != 2 {
		t.Fatalf("%#v %v", got, err)
	}
}

func TestTDSCheckoutEmptyPostFraming(t *testing.T) {
	for _, major := range []int{1, 2} {
		t.Run(fmt.Sprintf("http%d", major), func(t *testing.T) {
			server := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				body, err := io.ReadAll(r.Body)
				if r.ProtoMajor != major || r.Method != http.MethodPost || !reflect.DeepEqual(r.Header.Values("Content-Length"), []string{"0"}) || len(r.TransferEncoding) != 0 || len(body) != 0 || err != nil {
					t.Errorf("received %s %s, headers %v, transfer encoding %v, body bytes %d, read error %v", r.Method, r.Proto, r.Header.Values("Content-Length"), r.TransferEncoding, len(body), err)
				}
				w.WriteHeader(http.StatusCreated)
				fmt.Fprint(w, `{"tdsWorkCopy":{"workCopyLuid":"`+copyID+`"}}`)
			}))
			server.EnableHTTP2 = major == 2
			server.StartTLS()
			t.Cleanup(server.Close)
			client := ds.NewClient(tableau.NewTransport(server.Client(), "3.30", nil), session{}, server.URL)
			if _, err := client.CreateWorkCopy(t.Context(), sourceID); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func sameJSON(left, right string) bool {
	var l, r any
	return json.Unmarshal([]byte(left), &l) == nil && json.Unmarshal([]byte(right), &r) == nil && reflect.DeepEqual(l, r)
}

func TestTDSExactBulkReadsAndAbsence(t *testing.T) {
	for _, tc := range []struct {
		kind, id, name, body string
		status               int
		absent, wantErr      bool
		rows                 int
	}{
		{"workcopy", copyID, "A /?#", `{"tdsElementList":[{"name":"A /?#","description":""}]}`, 200, false, false, 1},
		{"datasource", sourceID, "", `{"tdsElementList":[{"name":"B","error":{"code":5,"message":"NOT_FOUND"}},{"name":"A","description":"known"}]}`, 200, false, true, 2},
		{"workcopy", copyID, "missing", `{"error":{"code":"404065","summary":"missing"}}`, 404, true, false, 0},
		{"workcopy", copyID, "missing", `{"error":{"code":"404004","summary":"missing datasource"}}`, 404, false, true, 0},
		{"workcopy", copyID, "missing", `{"tdsElementList":[]}`, 200, false, true, 0},
		{"workcopy", copyID, "A", `{"tdsElementList":[{"name":"a","description":"wrong"}]}`, 200, false, true, 0},
		{"workcopy", copyID, "", `{}`, 200, false, true, 0},
	} {
		client := tdsFixture(t, "3.30", func(w http.ResponseWriter, r *http.Request) {
			if r.Method != "GET" || r.URL.Path != tdsBase+tc.kind+"/"+tc.id || r.URL.Query().Get("elementType") != "FieldDescription" || r.URL.Query().Get("name") != tc.name || r.URL.Query().Has("name") != (tc.name != "") {
				t.Errorf("unexpected %s %s", r.Method, r.URL)
			}
			w.Header().Set("X-Request-Id", "read-1")
			w.WriteHeader(tc.status)
			io.WriteString(w, tc.body)
		})
		read, err := client.ReadTDSElements(t.Context(), tc.kind, tc.id, "FieldDescription", tc.name)
		if (err != nil) != tc.wantErr || read.Absent != tc.absent || len(read.Elements) != tc.rows || read.TableauRequestID != "read-1" {
			t.Errorf("body %s = %#v %v", tc.body, read, err)
		}
		if tc.rows == 2 && (read.Elements[0].Description == nil || *read.Elements[0].Description != "known" || read.Elements[1].Error.Code != 5) {
			t.Errorf("lost partial rows: %#v", read)
		}
	}
}

func TestTDSEditElementWire(t *testing.T) {
	desc := "new"
	caption := "Display"
	for _, tc := range []struct {
		verb, method string
		status       int
		element      value.TDSElement
		body         string
	}{
		{"add", "POST", 201, value.TDSElement{ElementType: "TableDescription", Name: "Orders", Description: &desc}, `{"elementType":"TableDescription","name":"Orders","description":"new"}`},
		{"update", "PUT", 200, value.TDSElement{ElementType: "Column", Name: "Sales", Column: &value.TDSColumn{Caption: &caption}}, `{"elementType":"Column","name":"Sales","column":{"caption":"Display"}}`},
		{"update", "PUT", 200, value.TDSElement{ElementType: "Column", Name: "Sales", Column: &value.TDSColumn{Type: new("ORDINAL")}}, `{"elementType":"Column","name":"Sales","column":{"type":"ORDINAL"}}`},
		{"update", "PUT", 200, value.TDSElement{ElementType: "Column", Name: "Sales", Column: &value.TDSColumn{Role: new("DIMENSION")}}, `{"elementType":"Column","name":"Sales","column":{"role":"DIMENSION"}}`},
		{"delete", "DELETE", 200, value.TDSElement{ElementType: "FieldDescription", Name: "Sales"}, `{"elementType":"FieldDescription","name":"Sales"}`},
	} {
		client := tdsFixture(t, "3.30", func(w http.ResponseWriter, r *http.Request) {
			body, _ := io.ReadAll(r.Body)
			if r.Method != tc.method || r.URL.Path != tdsBase+"workcopy/"+copyID || r.Header.Get("Content-Type") != "application/json" || !sameJSON(string(body), `{"tdsElementList":[`+tc.body+`]}`) {
				t.Errorf("unexpected %s %s %s", r.Method, r.URL, body)
			}
			w.WriteHeader(tc.status)
			io.WriteString(w, "{}")
		})
		receipt, _, err := client.EditTDSElements(t.Context(), copyID, tc.verb, []value.TDSElement{tc.element})
		if err != nil || receipt.Status != "acknowledged" {
			t.Errorf("%#v %v", receipt, err)
		}
	}
}

func TestTDSEditFailureIsNotSessionRejection(t *testing.T) {
	client := tdsFixture(t, "3.30", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Request-Id", "denial")
		w.WriteHeader(401)
		io.WriteString(w, `{"tdsElementResult":[{"elementType":"FieldDescription","name":"Sales","status":{"code":401,"message":"denied token"}}]}`)
	})
	got, _, err := client.EditTDSElements(t.Context(), copyID, "delete", []value.TDSElement{{ElementType: "FieldDescription", Name: "Sales"}})
	if err == nil || errors.Is(err, errTestSessionRenewal) || got.Status != "rejected" || got.Failure == nil || got.Failure.Code != 401 || strings.Contains(got.Failure.Message, "token") || got.TableauRequestID != "denial" {
		t.Errorf("%#v %v", got, err)
	}
}

func TestTDSPreventsInvalidRequestsAndRetainsUnknownReceipts(t *testing.T) {
	for _, version := range []string{"3.6", "3.29"} {
		client := tdsFixture(t, version, func(http.ResponseWriter, *http.Request) { t.Error("unsupported request sent") })
		if got, err := client.CreateWorkCopy(t.Context(), sourceID); err == nil || got.Status != "not_attempted" {
			t.Fatal(got, err)
		}
	}
	client := tdsFixture(t, "3.30", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(201)
		io.WriteString(w, `{"tdsWorkCopy":{"workCopyLuid":"`+copyID+`","datasourceLuid":"`+sourceID+`"}}`)
	})
	if got, err := client.CreateWorkCopy(t.Context(), "bad"); err == nil || got.Status != "not_attempted" {
		t.Fatal(got, err)
	}
	got, err := client.CreateWorkCopy(t.Context(), sourceID)
	if err == nil || got.Status != "unknown" || got.WorkCopyLUID != copyID || got.DatasourceLUID != sourceID {
		t.Fatal(got, err)
	}
}

func TestTDSRedirectAndLostResponseDoNotRepeatCheckout(t *testing.T) {
	for _, mode := range []string{"redirect", "disconnect"} {
		t.Run(mode, func(t *testing.T) {
			calls := 0
			c := tdsFixture(t, "3.30", func(w http.ResponseWriter, r *http.Request) {
				calls++
				if calls != 1 {
					w.WriteHeader(500)
					return
				}
				if mode == "redirect" {
					http.Redirect(w, r, "/redirected", http.StatusTemporaryRedirect)
					return
				}
				conn, _, err := w.(http.Hijacker).Hijack()
				if err != nil {
					t.Error(err)
					return
				}
				conn.Close()
			})
			got, err := c.CreateWorkCopy(t.Context(), sourceID)
			if err == nil || got.Status != "unknown" || calls != 1 {
				t.Errorf("calls %d, receipt %+v, err %v", calls, got, err)
			}
		})
	}
}

func TestTDSEditPreservesUncertainServerFailure(t *testing.T) {
	client := tdsFixture(t, "3.30", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(503)
		io.WriteString(w, `{"tdsElementResult":[{"elementType":"FieldDescription","name":"Sales","status":{"code":503,"message":"unavailable"}}]}`)
	})
	got, _, err := client.EditTDSElements(t.Context(), copyID, "delete", []value.TDSElement{{ElementType: "FieldDescription", Name: "Sales"}})
	if err == nil || got.Status != "unknown" || got.Failure == nil || got.Failure.Code != 503 {
		t.Fatal(got, err)
	}
}

func TestTDSCredentialBearingMetadataCannotBecomeAnEditInput(t *testing.T) {
	for _, row := range []string{
		`{"name":"token","description":"other"}`, `{"name":"Sales","description":"the token"}`,
	} {
		client := tdsFixture(t, "3.30", func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("X-Request-Id", "id-token")
			io.WriteString(w, `{"tdsElementList":[`+row+`]}`)
		})
		got, err := client.ReadTDSElements(t.Context(), "workcopy", copyID, "FieldDescription", "")
		if err == nil || len(got.Elements) != 0 || strings.Contains(got.TableauRequestID, "token") || strings.Contains(err.Error(), "token") {
			t.Fatalf("sensitive TDS read was accepted or exposed")
		}
	}
}

func TestTDSInvalidColumnAuthoringTokenStopsBeforeDispatch(t *testing.T) {
	client := tdsFixture(t, "3.30", func(http.ResponseWriter, *http.Request) { t.Error("invalid authoring token submitted") })
	for _, col := range []value.TDSColumn{{Type: new("INTEGER")}, {Role: new("FIELD_ROLE_DIMENSION")}} {
		_, _, err := client.EditTDSElements(t.Context(), copyID, "update", []value.TDSElement{{ElementType: "Column", Name: "Sales", Column: &col}})
		if err == nil {
			t.Fatal("accepted", col)
		}
	}
}

func TestTDSEditBatchTracksOnlyExactOffenders(t *testing.T) {
	elements := []value.TDSElement{
		{ElementType: "Column", Name: "Sales", Column: &value.TDSColumn{Role: new("MEASURE")}},
		{ElementType: "FieldDescription", Name: "Sales", Description: new("Closed sales")},
		{ElementType: "FieldDescription", Name: "sales", Description: new("Other")},
	}
	first := `{"elementType":"FieldDescription","name":"sales","status":{"code":403,"message":"Denied token"}}`
	second := `{"elementType":"Column","name":"Sales","status":{"code":400,"message":"Text columns cannot be measures"}}`
	envelope := func(failures ...string) string {
		return `{"tdsElementResult":[` + strings.Join(failures, ",") + `]}`
	}
	for _, tc := range []struct {
		name         string
		http         int
		body, status string
		offenders    int
	}{
		{"accepted", 200, "{}", "acknowledged", 0},
		{"two offenders", 403, envelope(first, second), "rejected", 2},
		{"entire request refused", 403, `{"error":{"code":"403004","summary":"Forbidden"}}`, "rejected", 0},
		{"uncoded refusal", 403, "Forbidden", "unknown", 0},
		{"corrupt receipt", 403, `{"tdsElementResult":[`, "unknown", 0},
		{"absent failures", 403, envelope(), "unknown", 0},
		{"null code", 403, envelope(first, `{"elementType":"Column","name":"Sales","status":null}`), "unknown", 0},
		{"success code on offender", 403, envelope(first, strings.Replace(second, "400", "200", 1)), "unknown", 0},
		{"invalid HTTP code", 403, envelope(first, strings.Replace(second, "400", "601", 1)), "unknown", 0},
		{"wrong first status", 400, envelope(first, second), "unknown", 0},
		{"duplicate offender", 403, envelope(first, first), "unknown", 0},
		{"unsubmitted case", 403, envelope(first, strings.Replace(second, "Sales", "sales", 1)), "unknown", 0},
		{"server error", 503, envelope(strings.Replace(first, "403", "503", 1), second), "unknown", 2},
		{"wrong success status", 201, "{}", "unknown", 0},
		{"failure on success", 200, envelope(first), "unknown", 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			writes := 0
			client := tdsFixture(t, "3.30", func(w http.ResponseWriter, r *http.Request) {
				writes++
				var request struct {
					Elements []value.TDSElement `json:"tdsElementList"`
				}
				if err := json.NewDecoder(r.Body).Decode(&request); err != nil || r.Method != http.MethodPut || r.URL.Path != tdsBase+"workcopy/"+copyID || !reflect.DeepEqual(request.Elements, elements) {
					t.Errorf("unexpected request %s %s, elements %+v, error %v", r.Method, r.URL, request.Elements, err)
				}
				w.Header().Set("X-Request-Id", "request-token")
				w.WriteHeader(tc.http)
				io.WriteString(w, tc.body)
			})
			receipt, failures, err := client.EditTDSElements(t.Context(), copyID, "update", elements)
			if (err == nil) != (tc.status == "acknowledged") || writes != 1 || receipt.Status != tc.status || len(failures) != tc.offenders || receipt.Failure != nil || receipt.TableauRequestID != "request-*****" {
				t.Fatalf("writes %d receipt %+v failures %+v err %v", writes, receipt, failures, err)
			}
			if tc.offenders > 0 && (failures[0] != (value.TDSElementFailure{ElementType: "FieldDescription", Name: "sales", Status: value.TDSStatus{Code: tc.http, Message: "Denied *****"}}) || failures[1] != (value.TDSElementFailure{ElementType: "Column", Name: "Sales", Status: value.TDSStatus{Code: 400, Message: "Text columns cannot be measures"}})) {
				t.Fatalf("lost or misattributed failures %+v", failures)
			}
		})
	}
}

func TestTDSEditBatchWithLaterServerErrorIsUncertain(t *testing.T) {
	client := tdsFixture(t, "3.30", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(400)
		io.WriteString(w, `{"tdsElementResult":[{"elementType":"FieldDescription","name":"A","status":{"code":400}},{"elementType":"FieldDescription","name":"B","status":{"code":500}}]}`)
	})
	elements := []value.TDSElement{
		{ElementType: "FieldDescription", Name: "A", Description: new("a")},
		{ElementType: "FieldDescription", Name: "B", Description: new("b")},
	}
	receipt, failures, err := client.EditTDSElements(t.Context(), copyID, "update", elements)
	if err == nil || receipt.Status != "unknown" || len(failures) != 2 || failures[1].Status.Code != 500 {
		t.Fatal(receipt, failures, err)
	}
}

func TestTDSEditBatchAdmission(t *testing.T) {
	elements := make([]value.TDSElement, 51)
	for i := range elements {
		elements[i] = value.TDSElement{ElementType: "Column", Name: fmt.Sprintf("Field %d", i), Column: &value.TDSColumn{Caption: new("New")}}
	}
	writes := 0
	client := tdsFixture(t, "3.30", func(w http.ResponseWriter, r *http.Request) {
		writes++
		io.WriteString(w, "{}")
	})
	for _, batch := range [][]value.TDSElement{
		nil, elements,
		{elements[0], {ElementType: "Column", Name: string([]byte{0xff}), Column: &value.TDSColumn{Caption: new("New")}}},
		{elements[0], {ElementType: "Column", Name: elements[0].Name, Column: &value.TDSColumn{Role: new("MEASURE")}}},
		{elements[0], {ElementType: "Column", Name: "Other", Column: &value.TDSColumn{Caption: new("New"), Role: new("MEASURE")}}},
		{elements[0], {ElementType: "Column", Name: "Other", Column: &value.TDSColumn{Type: new("TYPE_ORDINAL")}}},
	} {
		receipt, failures, err := client.EditTDSElements(t.Context(), copyID, "update", batch)
		if err == nil || receipt.Status != "not_attempted" || len(failures) != 0 || writes != 0 {
			t.Fatalf("invalid batch reached provider, writes %d receipt %+v failures %+v err %v", writes, receipt, failures, err)
		}
	}
	receipt, _, err := client.EditTDSElements(t.Context(), copyID, "delete", []value.TDSElement{{ElementType: "Column", Name: "Sales"}})
	if err == nil || receipt.Status != "not_attempted" || writes != 0 {
		t.Fatal(receipt, err, writes)
	}
	receipt, _, err = client.EditTDSElements(t.Context(), copyID, "update", elements[:50])
	if err != nil || receipt.Status != "acknowledged" || writes != 1 {
		t.Fatalf("50 entries yielded writes %d receipt %+v err %v", writes, receipt, err)
	}
}

func TestTDSCollectionReadNormalizesEveryExactName(t *testing.T) {
	var elements []value.TDSElement
	for i := 100; i > 0; i-- {
		elements = append(elements, value.TDSElement{Name: fmt.Sprintf("Field %03d", i), Column: &value.TDSColumn{Type: new("NOMINAL")}})
	}
	client := tdsFixture(t, "3.30", func(w http.ResponseWriter, r *http.Request) {
		json.NewEncoder(w).Encode(map[string]any{"tdsElementList": elements})
	})
	read, err := client.ReadTDSElements(t.Context(), "workcopy", copyID, "Column", "")
	if err != nil || len(read.Elements) != len(elements) {
		t.Fatal(len(read.Elements), err)
	}
	for i, el := range read.Elements {
		if el.Name != fmt.Sprintf("Field %03d", i+1) || el.ElementType != "Column" || el.Column == nil || el.Column.Type == nil || *el.Column.Type != "NOMINAL" {
			t.Fatalf("unexpected element %d: %+v", i, el)
		}
	}
	elements[0].ElementType = "FieldDescription"
	if read, err := client.ReadTDSElements(t.Context(), "workcopy", copyID, "Column", ""); err == nil || len(read.Elements) > 0 {
		t.Fatal("accepted conflicting elementType from provider")
	}
}

func TestTDSLocalAndProviderUUIDErrors(t *testing.T) {
	calls := 0
	client := tdsFixture(t, "3.30", func(w http.ResponseWriter, r *http.Request) {
		calls++
		w.Header().Set("X-Request-Id", "invalid-id")
		w.WriteHeader(http.StatusBadRequest)
		io.WriteString(w, `{"error":{"code":"409004","summary":"Invalid ID"}}`)
	})
	if receipt, err := client.CreateWorkCopy(t.Context(), "not-a-uuid"); err == nil || receipt.Status != "not_attempted" || !strings.Contains(err.Error(), "UUID") || calls != 0 {
		t.Fatal(calls, receipt, err)
	}
	receipt, err := client.CreateWorkCopy(t.Context(), sourceID)
	up, ok := errors.AsType[*tableau.UpstreamError](err)
	advice, advised := errors.AsType[interface {
		error
		TDSRefusalAdvice() string
	}](err)
	if calls != 1 || !ok || !advised || receipt.Status != "rejected" || receipt.TableauRequestID != "invalid-id" || up.Code != "409004" || up.StatusCode != 400 || !strings.Contains(advice.TDSRefusalAdvice(), "UUID") {
		t.Fatal(calls, receipt, err)
	}
}

func TestTDSEditBatchLostResponsePreservesUncertainty(t *testing.T) {
	writes := 0
	client := tdsFixture(t, "3.30", func(w http.ResponseWriter, r *http.Request) {
		writes++
		if _, err := io.Copy(io.Discard, r.Body); err != nil {
			t.Error(err)
		}
		conn, _, err := w.(http.Hijacker).Hijack()
		if err != nil {
			t.Error(err)
			return
		}
		conn.Close()
	})
	receipt, failures, err := client.EditTDSElements(t.Context(), copyID, "update", []value.TDSElement{
		{ElementType: "Column", Name: "Sales", Column: &value.TDSColumn{Role: new("MEASURE")}},
		{ElementType: "TableDescription", Name: "Orders", Description: new("Complete orders")},
	})
	if err == nil || writes != 1 || receipt.Status != "unknown" || receipt.TableauRequestID != "" || len(failures) != 0 {
		t.Fatal(writes, receipt, failures, err)
	}
}
