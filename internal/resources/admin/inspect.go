package admin

import (
	"context"
	"sync"

	tableau "github.com/ahillspace/tadx/internal/tableau/admin"
)

// Inspector belongs to one command and authenticated target. Mutation
// preflight and verification always use Adapter directly.
type Inspector struct {
	adapter     *Adapter
	groups      *inspectionRead[groupIndex]
	permissions sync.Map // tableau.PermissionRequest -> *inspectionRead[tableau.PermissionSet]
}

func NewInspector(adapter *Adapter) *Inspector {
	return &Inspector{adapter: adapter, groups: newInspectionRead[groupIndex]()}
}

func (i *Inspector) ResolveGroup(ctx context.Context, selector GroupSelector, members bool) (GroupDetail, error) {
	return i.adapter.resolveGroup(ctx, selector, members, i.groups)
}

func (i *Inspector) GetPermissions(ctx context.Context, input tableau.PermissionRequest) (tableau.PermissionSet, error) {
	if err := i.adapter.authorize("admin.permission.inspect"); err != nil {
		return tableau.PermissionSet{}, err
	}
	read, _ := i.permissions.LoadOrStore(input, newInspectionRead[tableau.PermissionSet]())
	return read.(*inspectionRead[tableau.PermissionSet]).get(ctx, func() (tableau.PermissionSet, error) {
		return i.adapter.client.GetPermissions(ctx, input)
	})
}

// Only successful reads are shared. A failed or canceled item leaves the
// next caller free to try its own read.
type inspectionRead[T any] struct {
	gate  chan struct{}
	value *T
}

func newInspectionRead[T any]() *inspectionRead[T] {
	return &inspectionRead[T]{gate: make(chan struct{}, 1)}
}

func (r *inspectionRead[T]) get(ctx context.Context, load func() (T, error)) (T, error) {
	var zero T
	select {
	case <-ctx.Done():
		return zero, ctx.Err()
	case r.gate <- struct{}{}:
		defer func() { <-r.gate }()
	}
	if err := ctx.Err(); err != nil {
		return zero, err
	}
	if r.value == nil {
		value, err := load()
		if err != nil {
			return zero, err
		}
		r.value = &value
	}
	return *r.value, nil
}
