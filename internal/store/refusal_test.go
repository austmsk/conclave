package store_test

import "testing"

// TestRefusalCategoryNeedsRefusedReason: migration 00012's CHECK accepts a
// refusal category only on an attempt whose reason is refused. An attempt
// with no reason is its own case, because a plain comparison with a NULL
// reason would let the category through.
func TestRefusalCategoryNeedsRefusedReason(t *testing.T) {
	ctx, tx := testTx(t)
	c := createChain(t, ctx, tx, "austmsk/refusal", 1)
	set := func(reason, category any) func() error {
		return func() error {
			// Rolled back here, not at cleanup, so that a refused statement
			// does not abort the transaction the next case uses.
			sp, err := tx.Begin(ctx)
			if err != nil {
				t.Fatalf("savepoint: %v", err)
			}
			defer func() { _ = sp.Rollback(ctx) }()
			_, err = sp.Exec(ctx,
				`UPDATE attempts SET reason = $2, refusal_category = $3 WHERE id = $1`, c.attempt.ID, reason, category)
			if got := sqlState(err); err != nil && got != checkViolation {
				t.Errorf("got %v (SQLSTATE %q), want %s", err, got, checkViolation)
			}
			return err
		}
	}
	runSteps(t, []stepCase{
		{"refused with a category", set("refused", "cyber"), nil},
		{"refused without one", set("refused", nil), nil},
		{"another reason with a category", set("gate_failed", "cyber"), errAny},
		{"no reason with a category", set(nil, "cyber"), errAny},
		{"empty category", set("refused", ""), errAny},
	})
}
