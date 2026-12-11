package catalog_test

import (
	"context"
	"errors"
	"sync"
	"testing"

	"github.com/ahillspace/tadx/actions/catalog/read"
	"github.com/ahillspace/tadx/internal/capability"
	"github.com/ahillspace/tadx/internal/cli"
	"github.com/ahillspace/tadx/internal/cli/catalog"
	"github.com/ahillspace/tadx/internal/errs"
)

type listRecorder struct {
	mu    sync.Mutex
	calls []any
}

func (r *listRecorder) record(in any) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.calls = append(r.calls, in)
}
func (*listRecorder) IsRemoteMutation(string) bool { return false }
func (r *listRecorder) Render(any) error           { return nil }
func (r *listRecorder) ListCatalogDatabases(_ context.Context, in read.DatabaseListInput) (read.DatabaseListOutput, error) {
	r.record(in)
	return read.DatabaseListOutput{}, nil
}
func (r *listRecorder) ListCatalogTables(_ context.Context, in read.TableListInput) (read.TableListOutput, error) {
	r.record(in)
	return read.TableListOutput{}, nil
}
func (r *listRecorder) ListCatalogColumns(_ context.Context, in read.ColumnListInput) (read.ColumnListOutput, error) {
	r.record(in)
	return read.ColumnListOutput{}, nil
}

func TestCatalogListExactSelectors(t *testing.T) {
	for _, tc := range []struct {
		args []string
		want any
	}{
		{[]string{"database", "list"}, read.DatabaseListInput{}},
		{[]string{"database", "list", "--name=Order History"}, read.DatabaseListInput{Name: "Order History"}},
		{[]string{"table", "list"}, read.TableListInput{}},
		{[]string{"table", "list", "--database-id=db", "--name=Order History"}, read.TableListInput{DatabaseID: "db", Name: "Order History"}},
		{[]string{"column", "list", "--table-id=t"}, read.ColumnListInput{TableID: "t"}},
		{[]string{"column", "list", "--table-id=t", "--name=Order ID"}, read.ColumnListInput{TableID: "t", Name: "Order ID"}},
		{[]string{"database", "list", "--name="}, nil},
		{[]string{"database", "list", "--name= padded"}, nil},
		{[]string{"table", "list", "--name="}, nil},
		{[]string{"table", "list", "--database-id="}, nil},
		{[]string{"table", "list", "--database-id=a", "--database-id=b", "--name=bad\nname"}, nil},
		{[]string{"column", "list"}, nil},
		{[]string{"column", "list", "--table-id=t", "--name=padded "}, nil},
		{[]string{"column", "list", "--table-id=a", "--table-id=b", "--name="}, nil},
	} {
		r := &listRecorder{}
		cmd := cli.NewRoot(cli.Dependencies{
			Catalog:        &catalog.Dependencies{DatabaseLister: r, TableLister: r, ColumnLister: r},
			Renderer:       r,
			MutationPolicy: r,
			BatchOptions:   capability.BatchOptions(),
		})
		cmd.SetArgs(append([]string{"catalog"}, tc.args...))
		err := cmd.ExecuteContext(t.Context())
		if tc.want == nil {
			if usage, ok := errors.AsType[*errs.Error](err); !ok || usage.Kind != errs.KindUsage || len(r.calls) != 0 {
				t.Errorf("%q: want usage before dispatch, calls=%+v err=%v", tc.args, r.calls, err)
			}
		} else if err != nil || len(r.calls) != 1 || r.calls[0] != tc.want {
			t.Errorf("%q: want %+v, calls=%+v err=%v", tc.args, tc.want, r.calls, err)
		}
	}
}
