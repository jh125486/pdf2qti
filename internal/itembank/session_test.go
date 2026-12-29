// Whitebox tests for the session setup every browser workflow starts with.
package itembank

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/chromedp/chromedp"
)

func TestStartSession_Table(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct {
		name    string
		runErr  error
		wantErr string
	}{
		{name: "focus succeeds"},
		{name: "focus fails", runErr: errors.New("target gone"), wantErr: "prepare the Canvas tab: target gone"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			var got [][]chromedp.Action[chromedp.Void]
			err := startSession(t.Context(), func(_ context.Context, actions ...chromedp.Action[chromedp.Void]) error {
				got = append(got, actions)
				return tt.runErr
			})
			if tt.wantErr == "" && err != nil {
				t.Fatalf("startSession() error = %v", err)
			}
			if tt.wantErr != "" && (err == nil || err.Error() != tt.wantErr) {
				t.Fatalf("startSession() error = %v, want %q", err, tt.wantErr)
			}
			if len(got) != 1 || !isFocusCall(got[0]) {
				t.Fatalf("startSession() ran %d batches, want exactly the focus action", len(got))
			}
		})
	}
}

// TestWorkflows_StartWithFocus proves every browser workflow prepares its tab
// first and exactly once, before any other browser action.
func TestWorkflows_StartWithFocus(t *testing.T) {
	t.Parallel()
	const base = "https://canvas.example.edu"
	for _, tt := range []struct {
		name string
		do   func(context.Context, ChromedpImporter) error
	}{
		{name: "import", do: func(ctx context.Context, c ChromedpImporter) error {
			_, err := c.Import(ctx, &Request{BaseURL: base, BrowserURL: "http://127.0.0.1:1", CourseID: "7", BankName: "Bank", Package: "q.zip", OnExisting: ExistingFail})
			return err
		}},
		{name: "preflight random quiz", do: func(ctx context.Context, c ChromedpImporter) error {
			return c.PreflightRandomQuiz(ctx, &QuizRequest{BaseURL: base, BrowserURL: "http://127.0.0.1:1", CourseID: "7", BankName: "Bank", QuestionCount: 1})
		}},
		{name: "create random quiz", do: func(ctx context.Context, c ChromedpImporter) error {
			_, err := c.CreateRandomQuiz(ctx, &QuizRequest{BaseURL: base, BrowserURL: "http://127.0.0.1:1", CourseID: "7", BankID: "9", BankName: "Bank", QuestionCount: 1})
			return err
		}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			calls, focusCalls, firstIsFocus := 0, 0, false
			c := ChromedpImporter{
				bankNameCount: oneBankNamed,
				run: func(_ context.Context, actions ...chromedp.Action[chromedp.Void]) error {
					calls++
					if calls == 1 {
						firstIsFocus = isFocusCall(actions)
					}
					if isFocusCall(actions) {
						focusCalls++
					}
					return errors.New("stop here")
				},
			}
			err := tt.do(t.Context(), c)
			if err == nil || !strings.Contains(err.Error(), "stop here") && !strings.Contains(err.Error(), "prepare the Canvas tab") {
				t.Fatalf("workflow error = %v, want the injected run failure", err)
			}
			if !firstIsFocus || focusCalls != 1 {
				t.Fatalf("first call is focus = %v, focus calls = %d; want focus first and once", firstIsFocus, focusCalls)
			}
			if calls != 1 {
				t.Fatalf("run calls after a failed focus = %d, want 1 (nothing runs on a tab that could not be prepared)", calls)
			}
		})
	}
}
