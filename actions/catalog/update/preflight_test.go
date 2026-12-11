package update

import (
	"context"
	"errors"
	"testing"

	"github.com/ahillspace/tadx/internal/errs"
	"github.com/ahillspace/tadx/internal/value"
)

func TestContactValidationBeforeRead(t *testing.T) {
	for _, preview := range []bool{true, false} {
		for _, contact := range []string{"", " user ", "us\ner", "us\rer", "us\x00er"} {
			db, table := &databaseFixture{}, &tableFixture{}
			d, s := databaseValid(), tableValid()
			d.ContactLUID, s.ContactLUID = &contact, &contact
			_, dbErr := NewDatabase(db, db).Execute(t.Context(), d, preview)
			_, tableErr := NewTable(table, table).Execute(t.Context(), s, preview)
			for resource, err := range map[string]error{"database": dbErr, "table": tableErr} {
				if e, ok := errors.AsType[*errs.Error](err); !ok || e.Kind != errs.KindUsage {
					t.Errorf("%s preview=%v contact=%q: %v", resource, preview, contact, err)
				}
			}
			if db.reads+db.writes+table.reads+table.writes != 0 {
				t.Errorf("preview=%v contact=%q reached remote services", preview, contact)
			}
		}
	}
	for _, contact := range []*string{nil, new("user")} {
		d, s := databaseValid(), tableValid()
		d.ContactLUID, s.ContactLUID = contact, contact
		if err := ValidateDatabaseInput(d); err != nil {
			t.Fatal(err)
		}
		if err := ValidateTableInput(s); err != nil {
			t.Fatal(err)
		}
	}
}

type revalidationReader struct {
	reads int
	err   error
}

func (r *revalidationReader) next() (value.MetadataIdentity, error) {
	r.reads++
	if r.reads == 1 {
		return value.MetadataIdentity{LUID: "item", Name: "First"}, nil
	}
	return value.MetadataIdentity{LUID: "other"}, r.err
}

func (r *revalidationReader) GetDatabase(context.Context, string) (value.MetadataDatabase, error) {
	id, err := r.next()
	return value.MetadataDatabase{MetadataIdentity: id}, err
}
func (r *revalidationReader) GetTable(context.Context, string) (value.MetadataTable, error) {
	id, err := r.next()
	return value.MetadataTable{MetadataIdentity: id}, err
}
func (r *revalidationReader) GetColumn(context.Context, string, string) (value.MetadataColumn, error) {
	id, err := r.next()
	return value.MetadataColumn{MetadataIdentity: id, Table: value.MetadataIdentity{LUID: "table"}}, err
}

func TestPlanModeDuringRevalidation(t *testing.T) {
	for _, tc := range []struct {
		mode string
		step string
		err  error
	}{
		{"preview", "", nil},
		{"execute", "revalidate", errors.New("read failed")},
		{"execute", "identity", nil},
	} {
		preview := tc.mode == "preview"
		check := func(resource string, r *revalidationReader, writes int, mode string, target value.MetadataIdentity, noResult bool, err error) {
			t.Helper()
			if mode != tc.mode || target.Name != "First" || !noResult || writes != 0 {
				t.Errorf("%s %s: mode=%q target=%+v noResult=%v writes=%d", resource, tc.step, mode, target, noResult, writes)
			}
			if preview {
				if err != nil || r.reads != 1 {
					t.Errorf("%s preview reads=%d err=%v", resource, r.reads, err)
				}
				return
			}
			e, ok := errors.AsType[*errs.Error](err)
			if r.reads != 2 || !ok || e.Failed != tc.step || e.Phase != errs.PhaseValidation || e.Outcome != errs.OutcomeNotAttempted {
				t.Errorf("%s %s reads=%d err=%+v", resource, tc.step, r.reads, e)
			}
		}
		dr, dw := &revalidationReader{err: tc.err}, &databaseFixture{}
		db, err := NewDatabase(dr, dw).Execute(t.Context(), databaseValid(), preview)
		check("database", dr, dw.writes, db.Plan.Mode, db.Plan.Target, db.Result == nil, err)
		tr, tw := &revalidationReader{err: tc.err}, &tableFixture{}
		table, err := NewTable(tr, tw).Execute(t.Context(), tableValid(), preview)
		check("table", tr, tw.writes, table.Plan.Mode, table.Plan.Target, table.Result == nil, err)
		cr, cw := &revalidationReader{err: tc.err}, &columnFixture{}
		column, err := NewColumn(cr, cw).Execute(t.Context(), columnValid(), preview)
		check("column", cr, cw.writes, column.Plan.Mode, column.Plan.Target, column.Result == nil, err)
	}
}
