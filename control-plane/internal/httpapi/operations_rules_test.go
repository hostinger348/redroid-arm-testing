package httpapi

import (
	"testing"
	"time"
)

func TestRollbackDecisionWindows(t *testing.T) {
	now := time.Now()
	for _, item := range []struct {
		minutes int
		want    string
	}{{0, "rollback"}, {60, "rollback"}, {61, "compare_pending"}, {180, "compare_pending"}, {181, "investigate"}} {
		deployed := now.Add(-time.Duration(item.minutes) * time.Minute)
		got, _ := rollbackDecision(now, &deployed)
		if got != item.want {
			t.Fatalf("%d minutes: %s != %s", item.minutes, got, item.want)
		}
	}
	if got, _ := rollbackDecision(now, nil); got != "investigate" {
		t.Fatal(got)
	}
}

func TestSLOErrorBudgetAndEmptyWindow(t *testing.T) {
	if result := percentageSLO("session", 0, 0, 99, .01); result.Status != "unknown" || result.Value != nil {
		t.Fatalf("empty window: %+v", result)
	}
	if result := percentageSLO("session", 100, 100, 99, .01); result.Status != "healthy" || *result.BudgetRemaining != 1 {
		t.Fatalf("healthy budget: %+v", result)
	}
	if result := percentageSLO("session", 99, 100, 99, .01); result.Status != "breached" || *result.BudgetRemaining != 0 {
		t.Fatalf("exhausted budget: %+v", result)
	}
}
