package registry

import (
	"context"
	"testing"
)

func TestWaitlistDedupAndLatency(t *testing.T) {
	r, ctx := testRegistry(t), context.Background()
	for _, e := range []string{"a@x.io", "A@X.io", "b@x.io"} {
		if err := r.AddWaitlist(ctx, e, "landing"); err != nil {
			t.Fatal(err)
		}
	}
	list, err := r.ListWaitlist(ctx)
	if err != nil || len(list) != 2 || list[0].Email != "b@x.io" {
		t.Fatalf("ListWaitlist = %+v, %v", list, err)
	}

	for _, d := range []int64{90, 10, 50} {
		_ = r.RecordUsageEvent(ctx, UsageEvent{TenantID: "t", Action: UsageFork, Status: 201, DurationMS: d})
	}
	_ = r.RecordUsageEvent(ctx, UsageEvent{TenantID: "t", Action: UsageFork, Status: 500, DurationMS: 1})
	l, err := r.RecentActionLatency(ctx, UsageFork, 100)
	if err != nil || l.Samples != 3 || l.P50MS != 50 || l.MinMS != 10 {
		t.Fatalf("RecentActionLatency = %+v, %v", l, err)
	}
	if l, _ := r.RecentActionLatency(ctx, UsageCreate, 100); l.Samples != 0 {
		t.Fatalf("empty action = %+v", l)
	}
}
