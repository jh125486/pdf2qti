// Whitebox tests for VerifyBank, with the browser read replaced by a hook.
package itembank

import (
	"archive/zip"
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/chromedp/chromedp"
)

// verifyPackage writes a one-question QTI package whose stem is stem.
func verifyPackage(t *testing.T, stem string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "bank.zip")
	f, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	zw := zip.NewWriter(f)
	files := map[string]string{
		"imsmanifest.xml": `<manifest><resources><resource type="imsqti_xmlv1p2"><file href="quiz.xml"/></resource></resources></manifest>`,
		"quiz.xml": `<questestinterop><assessment title="Sample"><section><item ident="q1"><presentation>` +
			`<material><mattext><![CDATA[` + stem + `]]></mattext></material>` +
			`<response_lid ident="r" rcardinality="Single"><render_choice>` +
			`<response_label ident="c1"><material><mattext>yes</mattext></material></response_label>` +
			`<response_label ident="c2"><material><mattext>no</mattext></material></response_label>` +
			`</render_choice></response_lid></presentation><resprocessing><respcondition><conditionvar><varequal respident="r">c1</varequal></conditionvar><setvar action="Set">100</setvar></respcondition></resprocessing></item></section></assessment></questestinterop>`,
	}
	for name, body := range files {
		w, err := zw.Create(name)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := w.Write([]byte(body)); err != nil {
			t.Fatal(err)
		}
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestChromedpImporterVerifyBank_Table(t *testing.T) { //nolint:gocyclo // table covers every outcome of the comparison
	t.Parallel()
	same := Question{Kind: KindSingle, Stem: "Include <stdio.h> first", Choices: []string{"yes", "no"}, Correct: []string{"yes"}}
	lost := same
	lost.Stem = "Include first"
	for _, tt := range []struct {
		name      string
		stem      string
		live      []Question
		liveErr   error
		appendIt  bool
		timeout   time.Duration
		expired   bool // the run's limit has passed once the package is read
		req       func(*VerifyRequest)
		wantErr   string
		wantDiffs int
		wantText  string
	}{
		{name: "matching bank", stem: "Include &lt;stdio.h&gt; first", live: []Question{same}},
		{name: "text Canvas dropped on import is reported", stem: "Include &lt;stdio.h&gt; first", live: []Question{lost}, wantDiffs: 1, wantText: `live stem "Include first"`},
		{name: "raw tag-like text is not hidden either", stem: "Include <stdio.h> first", live: []Question{lost}, wantDiffs: 1, wantText: `package stem "Include <stdio.h> first"`},
		{name: "extra live questions differ", stem: "Include &lt;stdio.h&gt; first", live: []Question{same, {Kind: KindSingle, Stem: "stray"}}, wantDiffs: 1, wantText: "live-only"},
		{name: "extra live questions are fine when appending", stem: "Include &lt;stdio.h&gt; first", live: []Question{same, {Kind: KindSingle, Stem: "stray"}}, appendIt: true},
		{name: "browser read fails", stem: "x", liveErr: errors.New("bank not found"), wantErr: "bank not found"},
		{name: "missing request", req: func(r *VerifyRequest) { *r = VerifyRequest{} }, wantErr: "item bank name is required"},
		{name: "blank bank name", req: func(r *VerifyRequest) { r.BankName = "  " }, wantErr: "blank"},
		{name: "bad package path", req: func(r *VerifyRequest) { r.Package = filepath.Join(t.TempDir(), "none.zip") }, wantErr: "open package"},
		{name: "the import counted another number of items", stem: "x", live: []Question{same}, req: func(r *VerifyRequest) { r.ExpectedQuestions = 2 }, wantErr: "import counts 2 question items but 1 were read"},
		{name: "the import counted the same number", stem: "Include &lt;stdio.h&gt; first", live: []Question{same}, req: func(r *VerifyRequest) { r.ExpectedQuestions = 1 }},
		{name: "prose that looks like an unclosed tag is not normalized away", stem: "Include <label> first", live: []Question{{Kind: KindSingle, Stem: "Include first", Choices: []string{"yes", "no"}, Correct: []string{"yes"}}}, wantDiffs: 1, wantText: `package stem "Include <label> first"`},
		{name: "the limit expires while the package is read: the step is the package, not the browser", stem: "x", timeout: time.Minute, expired: true, wantErr: "while reading the package"},
		{name: "negative timeout", stem: "x", timeout: -time.Second, wantErr: "must not be negative"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			req := &VerifyRequest{
				BaseURL: "https://canvas.example.edu", CourseID: "7", BankName: "Sample Bank", BankID: "9",
				Package: verifyPackage(t, tt.stem), Append: tt.appendIt, Timeout: tt.timeout,
			}
			if tt.req != nil {
				tt.req(req)
			}
			c := ChromedpImporter{liveBank: func(ctx context.Context, got *VerifyRequest, expected int) (liveBank, error) {
				if step := stepOf(ctx); step != "starting the browser" {
					t.Errorf("step while the browser starts = %q", step)
				}
				if got.BankID != "9" || got.BankName != "Sample Bank" || expected != 1 {
					t.Errorf("browser read got request %+v, expected %d", got, expected)
				}
				return liveBank{URL: "https://canvas.example.edu/courses/7/banks/9", ID: "9", Questions: tt.live}, tt.liveErr
			}}
			ctx := t.Context()
			if tt.expired {
				var cancel context.CancelFunc
				ctx, cancel = context.WithDeadline(ctx, time.Now().Add(-time.Second))
				defer cancel()
			}
			result, err := c.VerifyBank(ctx, req)
			if tt.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
					t.Fatalf("VerifyBank() error = %v, want %q", err, tt.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatalf("VerifyBank() error = %v", err)
			}
			if len(result.Differences) != tt.wantDiffs {
				t.Fatalf("differences = %v, want %d", result.Differences, tt.wantDiffs)
			}
			if tt.wantDiffs > 0 && !strings.Contains(result.Err().Error(), tt.wantText) {
				t.Fatalf("Err() = %q, want it to contain %q", result.Err(), tt.wantText)
			}
			if result.BankID != "9" || result.PackageQuestions != 1 || result.LiveQuestions != len(tt.live) {
				t.Fatalf("result = %+v", result)
			}
		})
	}
}

func TestChromedpImporterVerifyBank_NilRequest(t *testing.T) {
	t.Parallel()
	if _, err := (ChromedpImporter{}).VerifyBank(t.Context(), nil); err == nil {
		t.Fatal("VerifyBank(nil) error = nil")
	}
}

func TestChromedpImporterVerifyBank_TimeoutNamesTheStep(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		req := &VerifyRequest{BaseURL: "https://canvas.example.edu", BrowserURL: "http://127.0.0.1:1", CourseID: "7", BankName: "Sample Bank", Package: verifyPackage(t, "x"), Timeout: time.Minute}
		err := func() error { _, err := (ChromedpImporter{run: blockingRun}).VerifyBank(t.Context(), req); return err }()
		var timeout *TimeoutError
		if !errors.As(err, &timeout) {
			t.Fatalf("VerifyBank() error = %v, want a *TimeoutError", err)
		}
		if timeout.Step != "searching the Banks list for Sample Bank" || !strings.Contains(timeout.Error(), "nothing was changed") {
			t.Fatalf("TimeoutError = %v", timeout)
		}
	})
}

func TestChromedpImporterReadLiveBank_StartsWithFocus(t *testing.T) {
	t.Parallel()
	var first []chromedp.Action[chromedp.Void]
	calls := 0
	c := ChromedpImporter{run: func(_ context.Context, actions ...chromedp.Action[chromedp.Void]) error {
		calls++
		if calls == 1 {
			first = actions
		}
		return errors.New("stop")
	}}
	_, err := c.readLiveBank(t.Context(), &VerifyRequest{BaseURL: "https://canvas.example.edu", BrowserURL: "http://127.0.0.1:1", CourseID: "7", BankName: "B"}, 1)
	if err == nil || calls != 1 || !isFocusCall(first) {
		t.Fatalf("readLiveBank() error = %v after %d calls, first is focus = %v; want focus first and a stop there", err, calls, isFocusCall(first))
	}
}
