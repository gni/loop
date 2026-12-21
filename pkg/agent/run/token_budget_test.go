package run

import "testing"

func TestTokenBudgetReservationAndPartialUsageRefund(t *testing.T) {
	t.Run("zero_estimate_reserves_and_refunds_exact_one", func(t *testing.T) {
		ctx := WithTotalTokenBudget(t.Context(), 100)
		ctx = WithRequestBudget(ctx, 100)
		if err := RecordRequestAttempt(ctx); err != nil {
			t.Fatalf("RecordRequestAttempt: %v", err)
		}
		used, limit := TotalTokenBudgetUsage(ctx)
		if used != 1 || limit != 100 {
			t.Fatalf("after attempt: used=%d limit=%d, want 1/100", used, limit)
		}
		RecordRequestUsage(ctx, 10, 0)
		used, _ = TotalTokenBudgetUsage(ctx)
		if used != 10 {
			t.Fatalf("after partial usage (10,0): used=%d, want 10", used)
		}
	})

	t.Run("retry_retains_failed_attempt_and_refunds_only_last", func(t *testing.T) {
		ctx := WithTotalTokenBudget(t.Context(), 200)
		ctx = WithRequestBudget(ctx, 200)
		RecordRequestBudget(ctx, 30, 20)
		if err := RecordRequestAttempt(ctx); err != nil {
			t.Fatalf("attempt 1: %v", err)
		}
		if err := RecordRequestAttempt(ctx); err != nil {
			t.Fatalf("attempt 2: %v", err)
		}
		used, _ := TotalTokenBudgetUsage(ctx)
		if used != 100 {
			t.Fatalf("after 2 attempts: used=%d, want 100", used)
		}
		// Change recorded budget estimate before usage arrives; refund must use lastReserved (50).
		RecordRequestBudget(ctx, 1, 1)
		RecordRequestUsage(ctx, 15, 5)
		used, _ = TotalTokenBudgetUsage(ctx)
		if used != 70 {
			t.Fatalf("after retry usage (15,5): used=%d, want 70 (50 failed + 20 final)", used)
		}
	})

	t.Run("zero_usage_keeps_reservation", func(t *testing.T) {
		ctx := WithTotalTokenBudget(t.Context(), 50)
		ctx = WithRequestBudget(ctx, 50)
		RecordRequestBudget(ctx, 20, 10)
		if err := RecordRequestAttempt(ctx); err != nil {
			t.Fatalf("attempt: %v", err)
		}
		RecordRequestUsage(ctx, 0, 0)
		used, _ := TotalTokenBudgetUsage(ctx)
		if used != 30 {
			t.Fatalf("zero unknown usage should keep reservation 30, got %d", used)
		}
	})
}
