// Whitebox tests for the whole-run time limit of the browser workflows.
package itembank

import (
	"context"
	"errors"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/chromedp/chromedp"
)

// blockingRun answers the session-setup call and then blocks every other call
// until its context ends, like a Canvas page that never finishes loading.
func blockingRun(ctx context.Context, actions ...chromedp.Action[chromedp.Void]) error {
	if isFocusCall(actions) {
		return nil
	}
	<-ctx.Done()
	return ctx.Err()
}

func TestWorkflows_TimeoutNamesTheStep(t *testing.T) {
	t.Parallel()
	const base = "https://canvas.example.edu"
	for _, tt := range []struct {
		name       string
		do         func(context.Context, ChromedpImporter, time.Duration) error
		wantStep   string
		wantAdvice string
	}{
		{name: "import", do: func(ctx context.Context, c ChromedpImporter, d time.Duration) error {
			_, err := c.Import(ctx, &Request{BaseURL: base, BrowserURL: "http://127.0.0.1:1", CourseID: "7", BankName: "Bank", Package: "q.zip", OnExisting: ExistingAppend, Timeout: d})
			return err
		}, wantStep: "opening the Banks list and searching for the bank", wantAdvice: "verify-bank"},
		{name: "preflight random quiz", do: func(ctx context.Context, c ChromedpImporter, d time.Duration) error {
			return c.PreflightRandomQuiz(ctx, &QuizRequest{BaseURL: base, BrowserURL: "http://127.0.0.1:1", CourseID: "7", BankName: "Bank", QuestionCount: 1, Timeout: d})
		}, wantStep: "opening the Quizzes page", wantAdvice: "nothing was changed"},
		{name: "create random quiz", do: func(ctx context.Context, c ChromedpImporter, d time.Duration) error {
			_, err := c.CreateRandomQuiz(ctx, &QuizRequest{BaseURL: base, BrowserURL: "http://127.0.0.1:1", CourseID: "7", BankID: "9", BankName: "Bank", QuestionCount: 1, Timeout: d})
			return err
		}, wantStep: "opening the Quizzes page", wantAdvice: "nothing was deleted"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				err := tt.do(t.Context(), ChromedpImporter{run: blockingRun}, 30*time.Second)
				var timeout *TimeoutError
				if !errors.As(err, &timeout) {
					t.Fatalf("error = %v, want a *TimeoutError", err)
				}
				if timeout.Timeout != 30*time.Second || !strings.Contains(timeout.Error(), tt.wantAdvice) {
					t.Fatalf("TimeoutError = %v, want a 30s limit and advice %q", timeout, tt.wantAdvice)
				}
				if timeout.Step != tt.wantStep {
					t.Fatalf("TimeoutError step = %q, want %q", timeout.Step, tt.wantStep)
				}
				if !errors.Is(err, context.DeadlineExceeded) {
					t.Fatalf("error = %v, want it to wrap context.DeadlineExceeded", err)
				}
			})
		})
	}
}

func TestWorkflows_NoTimeoutKeepsPlainErrors(t *testing.T) {
	t.Parallel()
	failing := func(_ context.Context, actions ...chromedp.Action[chromedp.Void]) error {
		if isFocusCall(actions) {
			return nil
		}
		return errors.New("browser failed")
	}
	c := ChromedpImporter{run: failing, bankNameCount: oneBankNamed}
	for name, do := range map[string]func(time.Duration) error{
		"import": func(d time.Duration) error {
			_, err := c.Import(t.Context(), &Request{BaseURL: "https://canvas.example.edu", BrowserURL: "http://127.0.0.1:1", CourseID: "7", BankName: "Bank", Package: "q.zip", Timeout: d})
			return err
		},
	} {
		for _, d := range []time.Duration{0, time.Hour} {
			err := do(d)
			var timeout *TimeoutError
			if err == nil || errors.As(err, &timeout) {
				t.Fatalf("%s with timeout %v: error = %v, want the plain browser error", name, d, err)
			}
		}
	}
}

func TestWorkflows_RejectNegativeTimeout(t *testing.T) {
	t.Parallel()
	c := ChromedpImporter{run: func(context.Context, ...chromedp.Action[chromedp.Void]) error {
		t.Error("a browser call ran despite an invalid timeout")
		return nil
	}}
	base := "https://canvas.example.edu"
	if _, err := c.Import(t.Context(), &Request{BaseURL: base, CourseID: "7", BankName: "B", Package: "q.zip", Timeout: -time.Second}); err == nil || !strings.Contains(err.Error(), "must not be negative") {
		t.Errorf("Import() error = %v", err)
	}
	if err := c.PreflightRandomQuiz(t.Context(), &QuizRequest{BaseURL: base, CourseID: "7", BankName: "B", QuestionCount: 1, Timeout: -time.Second}); err == nil || !strings.Contains(err.Error(), "must not be negative") {
		t.Errorf("PreflightRandomQuiz() error = %v", err)
	}
	if _, err := c.CreateRandomQuiz(t.Context(), &QuizRequest{BaseURL: base, CourseID: "7", BankID: "1", BankName: "B", QuestionCount: 1, Timeout: -time.Second}); err == nil || !strings.Contains(err.Error(), "must not be negative") {
		t.Errorf("CreateRandomQuiz() error = %v", err)
	}
}

// TestGrowingBudget: raising the budget moves its expiry, counted from the start;
// lowering it does nothing; an expiry reads as a deadline.
func TestGrowingBudget(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct {
		name  string
		raise time.Duration
		want  time.Duration
	}{
		{name: "not raised", want: time.Minute},
		{name: "raised", raise: 5 * time.Minute, want: 5 * time.Minute},
		{name: "never lowered", raise: time.Second, want: time.Minute},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				start := time.Now()
				ctx, cancel := withGrowingBudget(t.Context(), time.Minute)
				defer cancel()
				time.Sleep(30 * time.Second)
				raiseBudget(ctx, tt.raise)
				<-ctx.Done()
				if got := time.Since(start); got != tt.want {
					t.Fatalf("expired after %v, want %v", got, tt.want)
				}
				if err := budgetError(ctx, ctx.Err()); !errors.Is(err, context.DeadlineExceeded) {
					t.Fatalf("budgetError() = %v, want a deadline error", err)
				}
			})
		})
	}
	t.Run("cancelled by the caller is not an expiry", func(t *testing.T) {
		t.Parallel()
		ctx, cancel := withGrowingBudget(t.Context(), time.Minute)
		cancel()
		if err := budgetError(ctx, ctx.Err()); errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("budgetError() = %v, want plain cancellation", err)
		}
	})
}
