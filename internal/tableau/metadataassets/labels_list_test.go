package metadataassets

import (
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/ahillspace/tadx/internal/tableau"
)

func TestLabelRowsRejectInvalidAttachments(t *testing.T) {
	const row = `<label id="label-1" contentId="table-1" contentType="table" value="warning" category="warning" active="true" elevated="false"/>`
	target := LabelTarget{Type: "table", LUID: "table-1"}
	for name, rows := range map[string]string{
		"identical duplicate":   row + row,
		"conflicting duplicate": row + strings.Replace(row, "true", "false", 1),
		"wrong target":          strings.Replace(row, "table-1", "table-2", 1),
		"missing identity":      strings.Replace(row, `id="label-1"`, "", 1),
	} {
		t.Run(name, func(t *testing.T) {
			c := fixtureClient(t, func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("X-Tableau-Request-Id", "label-request")
				io.WriteString(w, "<tsResponse><labelList>"+rows+"</labelList></tsResponse>")
			})
			items, err := c.GetLabels(t.Context(), target, nil)
			var protocolErr *tableau.ProtocolError
			if len(items) != 0 || !errors.As(err, &protocolErr) || protocolErr.RequestID() != "label-request" {
				t.Fatalf("invalid read: %+v %v", items, err)
			}
			got, err := c.SetLabel(t.Context(), target, LabelUpdate{Value: "warning", Active: true})
			var ack interface{ WriteAcknowledged() bool }
			if !errors.As(err, &ack) || !ack.WriteAcknowledged() || !errors.As(err, &protocolErr) || protocolErr.RequestID() != "label-request" || got.LUID != "" || got.TargetLUID != target.LUID {
				t.Fatalf("invalid acknowledgement: %+v %v", got, err)
			}
		})
	}
}
