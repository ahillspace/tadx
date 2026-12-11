package last

import (
	"context"
	"errors"

	"github.com/ahillspace/tadx/internal/errs"
	"github.com/ahillspace/tadx/internal/value"
)

type Reader interface {
	Read(context.Context) (value.SavedExecution, error)
}

type Output = value.SavedExecution
type Action struct{ reader Reader }

func New(reader Reader) *Action { return &Action{reader} }
func (a *Action) Execute(ctx context.Context) (value.SavedExecution, error) {
	out, err := a.reader.Read(ctx)
	if err != nil {
		if _, ok := errors.AsType[*errs.Error](err); ok {
			return value.SavedExecution{}, err
		}
		return value.SavedExecution{}, &errs.Error{ID: "last.unavailable", Kind: errs.KindOperation, Operation: "last", Summary: "No readable previous result is available.", Cause: err, Retryable: errs.Bool(false)}
	}
	return out, nil
}
