// Whitebox tests: the import's recovery and count polls run on the browser tab's
// context, which carries the run's --timeout; they must stop when it expires
// instead of spending their own, longer budgets.
package itembank

import (
	"context"
	"testing"
	"testing/synctest"
	"time"

	"github.com/chromedp/chromedp"
)

// stuckRun blocks every browser call until its context ends.
func stuckRun(ctx context.Context, _ ...chromedp.Action[chromedp.Void]) error {
	<-ctx.Done()
	return ctx.Err()
}

func TestChromedpImporterRecoverStuckImport_RespectsTheRunDeadline(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		const limit = 5 * time.Second
		if recoverStuckImportTimeout <= limit {
			t.Fatalf("recoverStuckImportTimeout = %v, the test needs it to exceed %v", recoverStuckImportTimeout, limit)
		}
		sessionCtx, cancel := context.WithTimeout(t.Context(), limit)
		defer cancel()
		start := time.Now()
		c := ChromedpImporter{}
		if c.recoverStuckImport(sessionCtx, stuckRun, "https://canvas.example.edu/banks", "Bank", "", 0, "") {
			t.Fatal("recoverStuckImport() = true on a browser that never answers")
		}
		if elapsed := time.Since(start); elapsed > limit {
			t.Fatalf("recoverStuckImport() ran %v, past the run's %v limit", elapsed, limit)
		}
	})
}

func TestChromedpImporterPollBankItemCount_RespectsTheRunDeadline(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		const limit = 5 * time.Second
		if pollBankItemCountAttemptTimeout <= limit {
			t.Fatalf("pollBankItemCountAttemptTimeout = %v, the test needs it to exceed %v", pollBankItemCountAttemptTimeout, limit)
		}
		sessionCtx, cancel := context.WithTimeout(t.Context(), limit)
		defer cancel()
		start := time.Now()
		c := ChromedpImporter{}
		if _, err := c.pollBankItemCount(sessionCtx, stuckRun, "https://canvas.example.edu/banks", "Bank", 3); err == nil {
			t.Fatal("pollBankItemCount() error = nil on a browser that never answers")
		}
		if elapsed := time.Since(start); elapsed > limit {
			t.Fatalf("pollBankItemCount() ran %v, past the run's %v limit", elapsed, limit)
		}
	})
}
