package itembank

import (
	"testing"

	"github.com/chromedp/chromedp"
)

// TestFocusSession_Chrome runs the real focus commands in headless Chrome: the
// document must report focus and visibility afterwards.
func TestFocusSession_Chrome(t *testing.T) {
	t.Parallel()
	ctx := startBankChrome(t)
	if err := chromedp.Do(ctx, chromedp.Navigate("data:text/html,<body>tab</body>"), focusSession); err != nil {
		t.Fatalf("focusSession() error = %v", err)
	}
	var state string
	if err := chromedp.Do(ctx, evaluateInto(`document.visibilityState + ':' + document.hasFocus()`, &state)); err != nil {
		t.Fatal(err)
	}
	if state != "visible:true" {
		t.Fatalf("document state after focusSession = %q, want visible:true", state)
	}
}
