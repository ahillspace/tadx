package contentbatch

import (
	"context"
	"testing"
)

type pendingPublication struct{ State string }

func (p pendingPublication) OperationStatus() string { return p.State }

func TestAcceptedBatchIsNotReportedAsSucceeded(t *testing.T) {
	got, err := Run(t.Context(), "workbook.publish", []string{"one", "two"}, func(context.Context, string) (pendingPublication, error) {
		return pendingPublication{State: "pending"}, nil
	})
	if err != nil || got.Status != "running" || got.Succeeded != 0 {
		t.Fatalf("batch=%+v err=%v", got, err)
	}
	for _, item := range got.Items {
		if item.Status != "pending" {
			t.Errorf("item=%+v", item)
		}
	}
}

func TestInitialBatchObserverReportsAllStartedItemsAsPending(t *testing.T) {
	var snapshots []Output
	ctx := WithObserver(t.Context(), func(out Output) {
		out.Items = append([]Item(nil), out.Items...)
		snapshots = append(snapshots, out)
	})

	got, err := Run(ctx, "workbook.publish", []string{"one", "two", "three"}, func(context.Context, string) (pendingPublication, error) {
		return pendingPublication{State: "pending"}, nil
	})
	if err != nil {
		t.Fatalf("Run() error = %v", err)
	}
	if len(snapshots) == 0 {
		t.Fatal("Run() did not notify the observer")
	}
	initial := snapshots[0]
	if initial.Status != "running" || initial.Total != 3 || initial.Pending != 3 || initial.Succeeded != 0 || initial.Failed != 0 || initial.Skipped != 0 {
		t.Fatalf("initial observer snapshot = %+v, want three pending items", initial)
	}
	for _, item := range initial.Items {
		if item.Status != "running" {
			t.Errorf("initial started item = %+v", item)
		}
	}
	if got.Pending != 3 || got.Status != "running" {
		t.Fatalf("final batch = %+v, want three pending items", got)
	}
}

func TestNestedPublicationsKeepBatchRowPending(t *testing.T) {
	var observed Output
	ctx := WithObserver(t.Context(), func(out Output) {
		out.Items = append([]Item(nil), out.Items...)
		observed = out
	})

	got, err := Run(ctx, "workbook.publish", []string{"row"}, func(ctx context.Context, _ string) (any, error) {
		return Run(ctx, "workbook.publish", []string{"one", "two"}, func(context.Context, string) (pendingPublication, error) {
			return pendingPublication{State: "pending"}, nil
		})
	})
	if err != nil {
		t.Fatal(err)
	}
	for name, out := range map[string]Output{"result": got, "observer": observed} {
		if out.Status != "running" || out.Pending != 1 || out.Succeeded != 0 || len(out.Items) != 1 || out.Items[0].Status != "running" {
			t.Errorf("%s should report one pending row, got %+v", name, out)
		}
	}
}
