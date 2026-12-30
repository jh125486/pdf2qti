// Whitebox tests inject an importer through ImportBankCmd's unexported test seam.
package commands

import (
	"archive/zip"
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/jh125486/pdf2qti/internal/itembank"
)

func writeZIP(t *testing.T, path, entry string) {
	writeQTIPackage(t, path, "Bank", 3, entry)
}

func writeQTIPackage(t *testing.T, path, title string, itemCount int, entry string) {
	t.Helper()
	entries := map[string]string{entry: "<manifest/>"}
	if entry == "imsmanifest.xml" {
		entries[entry] = `<manifest><resources><resource type="imsqti_xmlv1p2"><file href="quiz.xml"/></resource></resources></manifest>`
		entries["quiz.xml"] = `<questestinterop xmlns="http://www.imsglobal.org/xsd/ims_qtiasiv1p2p1"><assessment title="` + title + `"><section>` + strings.Repeat("<item/>", itemCount) + `</section></assessment></questestinterop>`
	}
	writeCustomZIP(t, path, entries)
}

func writeCustomZIP(t *testing.T, path string, entries map[string]string) {
	t.Helper()
	var data bytes.Buffer
	zw := zip.NewWriter(&data)
	for name, content := range entries {
		entry, err := zw.Create(name)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := entry.Write([]byte(content)); err != nil {
			t.Fatal(err)
		}
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, data.Bytes(), 0o600); err != nil {
		t.Fatal(err)
	}
}

type fakeItemBankImporter struct {
	// delay is how long Import takes (fake time, inside a synctest bubble).
	delay  time.Duration
	err    error
	got    *itembank.Request
	result itembank.Result
}

func (f *fakeItemBankImporter) Import(_ context.Context, req *itembank.Request) (itembank.Result, error) {
	f.got = req
	time.Sleep(f.delay)
	if f.result.BankURL == "" {
		f.result.BankURL = "https://canvas/banks/1"
	}
	return f.result, f.err
}

type fakeRandomQuizCreator struct {
	err            error
	preflightErr   error
	got            *itembank.QuizRequest
	preflightGot   *itembank.QuizRequest
	preflightTitle string
	createTitle    string
}

func (f *fakeRandomQuizCreator) PreflightRandomQuiz(_ context.Context, req *itembank.QuizRequest) error {
	clone := *req
	f.preflightGot = &clone
	f.preflightTitle = itembank.QuizTitle(req.BankName)
	return f.preflightErr
}

func (f *fakeRandomQuizCreator) CreateRandomQuiz(_ context.Context, req *itembank.QuizRequest) (itembank.QuizResult, error) {
	f.got = req
	f.createTitle = itembank.QuizTitle(req.BankName)
	return itembank.QuizResult{QuizURL: "https://canvas/quizzes/2", Title: "Bank Quiz", QuestionCount: req.QuestionCount}, f.err
}

func TestImportBankCmdRun_Table(t *testing.T) { //nolint:gocyclo // table covers validation and importer outcomes
	t.Parallel()
	tests := []struct {
		name          string
		packageKind   string
		dryRun        bool
		importErr     error
		quizCount     int
		quizErr       error
		preflightErr  error
		importedTitle string
		importedCount int
		bankName      string
		packageTitle  string
		wantErr       string
		wantPreflight bool
		wantImport    bool
		wantQuiz      bool
	}{
		{name: "dry run", packageKind: "valid", dryRun: true},
		{name: "dry run random quiz", packageKind: "valid", dryRun: true, quizCount: 2},
		{name: "non ZIP extension", packageKind: "non-zip", dryRun: true, wantErr: ".zip file"},
		{name: "missing ZIP", packageKind: "missing", dryRun: true, wantErr: "read package"},
		{name: "invalid ZIP", packageKind: "invalid", dryRun: true, wantErr: "open package"},
		{name: "missing root manifest", packageKind: "no-manifest", dryRun: true, wantErr: "lacks root imsmanifest.xml"},
		{name: "nested manifest", packageKind: "nested-manifest", dryRun: true, wantErr: "lacks root imsmanifest.xml"},
		{name: "import success", packageKind: "valid", wantImport: true},
		{name: "import error", packageKind: "valid", importErr: errors.New("browser failed"), wantErr: "browser failed", wantImport: true},
		{name: "negative random count", packageKind: "valid", quizCount: -1, wantErr: "must be non-negative"},
		{name: "importer does not honor requested bank name", packageKind: "valid", bankName: "throwaway", packageTitle: "Final Bank", importedTitle: "Final Bank", importedCount: 3, quizCount: 3, wantErr: "Item Bank title", wantPreflight: true, wantImport: true},
		{name: "random quiz success", packageKind: "valid", quizCount: 3, wantPreflight: true, wantImport: true, wantQuiz: true},
		{name: "random quiz error", packageKind: "valid", quizCount: 3, quizErr: errors.New("quiz failed"), wantErr: "quiz failed", wantPreflight: true, wantImport: true, wantQuiz: true},
		{name: "random count exceeds package", packageKind: "valid", quizCount: 4, wantErr: "exceeds package question count"},
		{name: "random quiz preflight error", packageKind: "valid", quizCount: 3, preflightErr: errors.New("quiz exists"), wantErr: "preflight random quiz", wantPreflight: true},
		{name: "random quiz import error", packageKind: "valid", quizCount: 3, importErr: errors.New("browser failed"), wantErr: "browser failed", wantPreflight: true, wantImport: true},
		{name: "imported title mismatch", packageKind: "valid", quizCount: 3, importedTitle: "Wrong", importedCount: 3, wantErr: "Item Bank title", wantPreflight: true, wantImport: true},
		{name: "imported count mismatch", packageKind: "valid", quizCount: 3, importedTitle: "Bank", importedCount: 2, wantErr: "question count", wantPreflight: true, wantImport: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			dir := t.TempDir()
			ext := ".zip"
			if tt.packageKind == "non-zip" {
				ext = ".txt"
			}
			path := filepath.Join(dir, "quiz"+ext)
			switch tt.packageKind {
			case "valid":
				title := tt.packageTitle
				if title == "" {
					title = "Bank"
				}
				writeQTIPackage(t, path, title, 3, "imsmanifest.xml")
			case "invalid":
				if err := os.WriteFile(path, []byte("not a ZIP"), 0o600); err != nil {
					t.Fatal(err)
				}
			case "no-manifest":
				writeZIP(t, path, "assessment.xml")
			case "nested-manifest":
				writeZIP(t, path, "nested/imsmanifest.xml")
			}

			fake := &fakeItemBankImporter{err: tt.importErr, result: itembank.Result{
				BankURL: "https://canvas/banks/1", BankID: "1", BankName: "Bank", QuestionCount: 3,
			}}
			if tt.importedTitle != "" {
				fake.result.BankName = tt.importedTitle
			}
			if tt.importedCount != 0 {
				fake.result.QuestionCount = tt.importedCount
			}
			quiz := &fakeRandomQuizCreator{err: tt.quizErr, preflightErr: tt.preflightErr}
			bankName := tt.bankName
			if bankName == "" {
				bankName = "Bank"
			}
			cmd := &ImportBankCmd{
				CourseID: "7", BankName: bankName, Package: path,
				BaseURL: "https://canvas.example.edu", BrowserURL: "http://127.0.0.1:9222",
				OnExisting: "append", DryRun: tt.dryRun, CreateRandomQuiz: tt.quizCount,
				importer: fake, quizCreator: quiz,
			}
			err := cmd.Run(t.Context(), &CLI{})
			if tt.wantErr == "" && err != nil {
				t.Fatalf("Run() error = %v", err)
			}
			if tt.wantErr != "" && (err == nil || !strings.Contains(err.Error(), tt.wantErr)) {
				t.Fatalf("Run() error = %v, want %q", err, tt.wantErr)
			}
			if !tt.wantImport {
				if fake.got != nil {
					t.Fatalf("Import() request = %+v, want no call", fake.got)
				}
				if quiz.got != nil {
					t.Fatalf("CreateRandomQuiz() request = %+v, want no call", quiz.got)
				}
				if (quiz.preflightGot != nil) != tt.wantPreflight {
					t.Fatalf("PreflightRandomQuiz() request = %+v, want call %v", quiz.preflightGot, tt.wantPreflight)
				}
				return
			}
			if fake.got == nil {
				t.Fatal("Import() request = nil")
			}
			if fake.got.CourseID != "7" || fake.got.BankName != bankName ||
				fake.got.Package != path || fake.got.BaseURL != "https://canvas.example.edu" ||
				fake.got.BrowserURL != "http://127.0.0.1:9222" || fake.got.OnExisting != itembank.ExistingAppend {
				t.Fatalf("Import() request = %+v", fake.got)
			}
			packageTitle := tt.packageTitle
			if packageTitle == "" {
				packageTitle = "Bank"
			}
			if tt.quizCount > 0 && (fake.got.ExpectedBankName != packageTitle || fake.got.ExpectedItemCount != 3) {
				t.Fatalf("Import() expected package metadata = %+v", fake.got)
			}
			if !tt.wantQuiz {
				if quiz.got != nil {
					t.Fatalf("CreateRandomQuiz() request = %+v, want no call", quiz.got)
				}
				if (quiz.preflightGot != nil) != tt.wantPreflight {
					t.Fatalf("PreflightRandomQuiz() request = %+v, want call %v", quiz.preflightGot, tt.wantPreflight)
				}
				return
			}
			if quiz.preflightGot == nil {
				t.Fatal("PreflightRandomQuiz() request = nil")
			}
			if quiz.got == nil {
				t.Fatal("CreateRandomQuiz() request = nil")
			}
			if quiz.got.BankName != packageTitle || quiz.got.BankURL != "https://canvas/banks/1" || quiz.got.QuestionCount != tt.quizCount {
				t.Fatalf("CreateRandomQuiz() request = %+v", quiz.got)
			}
			wantQuizTitle := itembank.QuizTitle(packageTitle)
			if quiz.preflightTitle != wantQuizTitle || quiz.createTitle != wantQuizTitle {
				t.Fatalf("quiz titles = preflight %q/create %q, want %q", quiz.preflightTitle, quiz.createTitle, wantQuizTitle)
			}
		})
	}
}

func TestImportBankCmdRun_HeadlessProfileAndCredentials(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	path := filepath.Join(dir, "quiz.zip")
	writeQTIPackage(t, path, "Bank", 3, "imsmanifest.xml")
	profileDir := filepath.Join(dir, "chrome-profile")

	fake := &fakeItemBankImporter{result: itembank.Result{
		BankURL: "https://canvas/banks/1", BankID: "1", BankName: "Bank", QuestionCount: 3,
	}}
	cmd := &ImportBankCmd{
		CourseID: "7", BankName: "Bank", Package: path,
		BaseURL: "https://canvas.example.edu", ChromeProfileDir: profileDir,
		Username: "eagle", Password: "hunter2", OnExisting: "append",
		importer: fake,
	}
	if err := cmd.Run(t.Context(), &CLI{}); err != nil {
		t.Fatalf("Run() error = %v", err)
	}
	if fake.got == nil {
		t.Fatal("Import() request = nil")
	}
	if fake.got.BrowserURL != "" || fake.got.ChromeProfileDir != profileDir ||
		fake.got.Username != "eagle" || fake.got.Password != "hunter2" {
		t.Fatalf("Import() request = %+v", fake.got)
	}
	if info, err := os.Stat(profileDir); err != nil || !info.IsDir() {
		t.Fatalf("Chrome profile directory not created: stat err = %v", err)
	}
}

func TestDefaultChromeProfileDir(t *testing.T) {
	t.Parallel()
	dir, err := defaultChromeProfileDir()
	if err != nil {
		t.Fatalf("defaultChromeProfileDir() error = %v", err)
	}
	if !strings.HasSuffix(dir, filepath.Join("pdf2qti", "chrome-profile")) {
		t.Fatalf("defaultChromeProfileDir() = %q, want suffix %q", dir, filepath.Join("pdf2qti", "chrome-profile"))
	}
}

func TestDefaultChromeProfileDir_ResolveError(t *testing.T) {
	// Not t.Parallel(): mutates the process-wide HOME env var.
	t.Setenv("HOME", "")
	t.Setenv("XDG_CONFIG_HOME", "")
	if _, err := defaultChromeProfileDir(); err == nil {
		t.Fatal("defaultChromeProfileDir() error = nil, want resolve error with no HOME set")
	}
}

func TestImportBankCmdRun_DefaultProfileDirResolveError(t *testing.T) {
	// Not t.Parallel(): mutates the process-wide HOME env var.
	t.Setenv("HOME", "")
	t.Setenv("XDG_CONFIG_HOME", "")
	dir := t.TempDir()
	path := filepath.Join(dir, "quiz.zip")
	writeQTIPackage(t, path, "Bank", 3, "imsmanifest.xml")

	cmd := &ImportBankCmd{
		CourseID: "7", BankName: "Bank", Package: path,
		BaseURL: "https://canvas.example.edu", OnExisting: "append",
		importer: &fakeItemBankImporter{},
	}
	err := cmd.Run(t.Context(), &CLI{})
	if err == nil || !strings.Contains(err.Error(), "resolve default Chrome profile directory") {
		t.Fatalf("Run() error = %v, want default-profile-dir resolution failure", err)
	}
}

func TestImportBankCmdRun_ChromeProfileDirErrors(t *testing.T) {
	// Not t.Parallel(): TestDefaultChromeProfileDir_ResolveError-style env
	// mutation isn't needed here, but MkdirAll failure needs an isolated dir.
	dir := t.TempDir()
	path := filepath.Join(dir, "quiz.zip")
	writeQTIPackage(t, path, "Bank", 5, "imsmanifest.xml")

	// A file where the profile directory should be makes MkdirAll fail.
	blockedProfileDir := filepath.Join(dir, "not-a-directory")
	if err := os.WriteFile(blockedProfileDir, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	fake := &fakeItemBankImporter{result: itembank.Result{
		BankURL: "https://canvas/banks/1", BankID: "1", BankName: "Bank", QuestionCount: 3,
	}}
	cmd := &ImportBankCmd{
		CourseID: "7", BankName: "Bank", Package: path,
		BaseURL: "https://canvas.example.edu", ChromeProfileDir: blockedProfileDir,
		OnExisting: "append", importer: fake,
	}
	err := cmd.Run(t.Context(), &CLI{})
	if err == nil || !strings.Contains(err.Error(), "create Chrome profile directory") {
		t.Fatalf("Run() error = %v, want Chrome profile directory creation failure", err)
	}
}

func TestInspectQTIPackage_Table(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name    string
		entries map[string]string
		want    qtiPackageInfo
		wantErr string
	}{
		{name: "valid", entries: map[string]string{
			"imsmanifest.xml": `<manifest><resources><resource type="imsqti_xmlv1p2"><file href="quiz.xml"/></resource></resources></manifest>`,
			"quiz.xml":        `<questestinterop xmlns="http://www.imsglobal.org/xsd/ims_qtiasiv1p2p1"><assessment title=" Bank "><section><item/><item/></section></assessment></questestinterop>`,
		}, want: qtiPackageInfo{Title: "Bank", ItemCount: 2}},
		{name: "malformed manifest", entries: map[string]string{"imsmanifest.xml": `<manifest>`}, wantErr: "parse package manifest"},
		{name: "no QTI resource", entries: map[string]string{"imsmanifest.xml": `<manifest><resources/></manifest>`}, wantErr: "no QTI 1.2 resource"},
		{name: "multiple QTI resources", entries: map[string]string{"imsmanifest.xml": `<manifest><resources><resource type="imsqti_xmlv1p2"><file href="a.xml"/></resource><resource type="imsqti_xmlv1p2"><file href="b.xml"/></resource></resources></manifest>`}, wantErr: "multiple QTI 1.2 resources"},
		{name: "nested assessment", entries: map[string]string{"imsmanifest.xml": `<manifest><resources><resource type="imsqti_xmlv1p2"><file href="nested/quiz.xml"/></resource></resources></manifest>`}, wantErr: "root-level .xml"},
		{name: "non XML assessment", entries: map[string]string{"imsmanifest.xml": `<manifest><resources><resource type="imsqti_xmlv1p2"><file href="quiz.qti"/></resource></resources></manifest>`}, wantErr: "root-level .xml"},
		{name: "missing assessment", entries: map[string]string{"imsmanifest.xml": `<manifest><resources><resource type="imsqti_xmlv1p2"><file href="quiz.xml"/></resource></resources></manifest>`}, wantErr: "lacks referenced assessment"},
		{name: "malformed assessment", entries: map[string]string{
			"imsmanifest.xml": `<manifest><resources><resource type="imsqti_xmlv1p2"><file href="quiz.xml"/></resource></resources></manifest>`,
			"quiz.xml":        `<questestinterop><assessment title="Bank">`,
		}, wantErr: "parse package entry"},
		{name: "empty title", entries: map[string]string{
			"imsmanifest.xml": `<manifest><resources><resource type="imsqti_xmlv1p2"><file href="quiz.xml"/></resource></resources></manifest>`,
			"quiz.xml":        `<questestinterop><assessment title=" "><item/></assessment></questestinterop>`,
		}, wantErr: "assessment title is empty"},
		{name: "no items", entries: map[string]string{
			"imsmanifest.xml": `<manifest><resources><resource type="imsqti_xmlv1p2"><file href="quiz.xml"/></resource></resources></manifest>`,
			"quiz.xml":        `<questestinterop><assessment title="Bank"/></questestinterop>`,
		}, wantErr: "contains no QTI question items"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			path := filepath.Join(t.TempDir(), "quiz.zip")
			writeCustomZIP(t, path, tt.entries)
			got, err := inspectQTIPackage(path)
			if tt.wantErr == "" && err != nil {
				t.Fatalf("inspectQTIPackage() error = %v", err)
			}
			if tt.wantErr != "" && (err == nil || !strings.Contains(err.Error(), tt.wantErr)) {
				t.Fatalf("inspectQTIPackage() error = %v, want %q", err, tt.wantErr)
			}
			if tt.wantErr == "" && got != tt.want {
				t.Fatalf("inspectQTIPackage() = %+v, want %+v", got, tt.want)
			}
		})
	}
}

// timeoutCase is one case of TestImportBankCmdRun_Timeout.
type timeoutCase struct {
	name        string
	timeout     time.Duration
	quizCount   int
	dryRun      bool
	wantErr     string
	wantLimited bool
	// importDelay makes the import use this much of the limit; the case
	// then runs in fake time.
	importDelay time.Duration
	// wantAll lists texts the error must all contain.
	wantAll []string
}

func TestImportBankCmdRun_Timeout(t *testing.T) {
	t.Parallel()
	for _, tt := range []timeoutCase{
		{name: "the limit is used up by the import: the quiz was not created, the bank is there", timeout: time.Minute, quizCount: 2, importDelay: time.Hour,
			wantErr: "waiting to start the random quiz creation", wantAll: []string{"imported at https://canvas/banks/1", "random quiz was NOT created", "do not run import-bank again", "create-quiz"}},
		{name: "no limit keeps the automatic budget"},
		{name: "limit reaches the importer", timeout: time.Hour, wantLimited: true},
		{name: "limit reaches the quiz phases too", timeout: time.Hour, quizCount: 2, wantLimited: true},
		{name: "negative limit is rejected", timeout: -time.Second, wantErr: "--timeout: timeout must not be negative"},
		{name: "limit used up by reading the package", timeout: time.Nanosecond, wantErr: "waiting to start the import"},
		{name: "limit used up by reading the package in a dry run", timeout: time.Nanosecond, dryRun: true, wantErr: "waiting to start the import"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			if tt.importDelay > 0 {
				synctest.Test(t, func(t *testing.T) { runTimeoutCase(t, &tt) })
				return
			}
			runTimeoutCase(t, &tt)
		})
	}
}

func runTimeoutCase(t *testing.T, tt *timeoutCase) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "quiz.zip")
	writeQTIPackage(t, path, "Bank", 3, "imsmanifest.xml")
	fake := &fakeItemBankImporter{delay: tt.importDelay, result: itembank.Result{BankURL: "https://canvas/banks/1", BankID: "1", BankName: "Bank", QuestionCount: 3}}
	quiz := &fakeRandomQuizCreator{}
	cmd := &ImportBankCmd{
		CourseID: "7", BankName: "Bank", Package: path, BaseURL: "https://canvas.example.edu",
		BrowserURL: "http://127.0.0.1:9222", OnExisting: "append", CreateRandomQuiz: tt.quizCount,
		Timeout: tt.timeout, DryRun: tt.dryRun, importer: fake, quizCreator: quiz,
	}
	err := cmd.Run(t.Context(), &CLI{})
	if tt.wantErr != "" {
		if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
			t.Fatalf("Run() error = %v, want %q", err, tt.wantErr)
		}
		for _, want := range tt.wantAll {
			if !strings.Contains(err.Error(), want) {
				t.Errorf("Run() error = %v, missing %q", err, want)
			}
		}
		if fake.got != nil && tt.importDelay == 0 {
			t.Fatal("Import() ran despite an invalid or expired --timeout")
		}
		return
	}
	if err != nil {
		t.Fatalf("Run() error = %v", err)
	}
	requests := []time.Duration{fake.got.Timeout}
	if tt.quizCount > 0 {
		requests = append(requests, quiz.preflightGot.Timeout, quiz.got.Timeout)
	}
	checkRequestLimits(t, requests, tt.timeout, tt.wantLimited)
}

// checkRequestLimits checks the Timeout each browser phase was given.
func checkRequestLimits(t *testing.T, requests []time.Duration, timeout time.Duration, wantLimited bool) {
	t.Helper()
	for i, got := range requests {
		if wantLimited && (got <= 0 || got > timeout) {
			t.Errorf("request %d Timeout = %v, want within (0, %v]", i, got, timeout)
		}
		if !wantLimited && got != 0 {
			t.Errorf("request %d Timeout = %v, want 0", i, got)
		}
	}
}

func TestRunBudget_Remaining(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct {
		name     string
		budget   runBudget
		wantZero bool
		wantErr  bool
	}{
		{name: "no limit", budget: newRunBudget(0), wantZero: true},
		{name: "time left", budget: newRunBudget(time.Hour)},
		{name: "used up", budget: runBudget{total: time.Minute, deadline: time.Now().Add(-time.Second)}, wantErr: true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			got, err := tt.budget.remaining("the import", noChangeAdvice)
			if tt.wantErr {
				var timeout *itembank.TimeoutError
				if !errors.As(err, &timeout) || !strings.Contains(timeout.Step, "the import") || timeout.Timeout != time.Minute {
					t.Fatalf("remaining() error = %v, want a TimeoutError naming the phase", err)
				}
				return
			}
			if err != nil || (got == 0) != tt.wantZero {
				t.Fatalf("remaining() = %v, %v; want zero=%v", got, err, tt.wantZero)
			}
		})
	}
}

func TestRunBudget_Report(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct {
		name   string
		budget runBudget
		err    error
		want   time.Duration
	}{
		{name: "the phase's remaining time becomes the limit the user typed", budget: newRunBudget(10 * time.Minute), err: &itembank.TimeoutError{Timeout: 3 * time.Second, Step: "x", Err: context.DeadlineExceeded}, want: 10 * time.Minute},
		{name: "wrapped", budget: newRunBudget(10 * time.Minute), err: fmt.Errorf("outer: %w", &itembank.TimeoutError{Timeout: time.Second, Err: context.DeadlineExceeded}), want: 10 * time.Minute},
		{name: "no limit leaves it alone", budget: newRunBudget(0), err: &itembank.TimeoutError{Timeout: time.Second, Err: context.DeadlineExceeded}, want: time.Second},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			var te *itembank.TimeoutError
			if err := tt.budget.report(tt.err); !errors.As(err, &te) || te.Timeout != tt.want {
				t.Fatalf("report() = %v, want a TimeoutError with limit %v", err, tt.want)
			}
		})
	}
	if err := newRunBudget(time.Hour).report(nil); err != nil {
		t.Fatalf("report(nil) = %v", err)
	}
	plain := errors.New("plain")
	if err := newRunBudget(time.Hour).report(plain); !errors.Is(err, plain) {
		t.Fatalf("report(plain) = %v", err)
	}
}

func TestImportBankCmdRun_Verify(t *testing.T) { //nolint:gocyclo // table covers every outcome of the comparison
	t.Parallel()
	for _, tt := range []struct {
		name       string
		verify     bool
		onExisting string
		quizCount  int
		result     itembank.VerifyResult
		verifyErr  error
		wantErr    string
		wantQuiz   bool
		wantVerify bool
	}{
		{name: "verification off", verify: false},
		{name: "verified", verify: true, wantVerify: true, result: itembank.VerifyResult{PackageQuestions: 3, LiveQuestions: 3}},
		{name: "verified in append mode", verify: true, onExisting: "append", wantVerify: true, result: itembank.VerifyResult{PackageQuestions: 3, LiveQuestions: 6}},
		{name: "differences fail the command", verify: true, wantVerify: true, wantErr: "verification failed", result: itembank.VerifyResult{Differences: []itembank.Difference{{Number: 1, Kind: itembank.DiffStem, Detail: "lost"}}}},
		{name: "differences name the bank and list them", verify: true, wantVerify: true, wantErr: "package question 1: stem differs", result: itembank.VerifyResult{Differences: []itembank.Difference{{Number: 1, Kind: itembank.DiffStem, Detail: "lost"}}}},
		{name: "warnings (unverifiable key and choices) do not fail and still allow the quiz", verify: true, quizCount: 2, wantVerify: true, wantQuiz: true, result: itembank.VerifyResult{PackageQuestions: 3, LiveQuestions: 3, Warnings: []string{"question 2 (matching): key/choices not verified"}}},
		{name: "verifier error", verify: true, wantVerify: true, verifyErr: errors.New("canvas unreachable"), wantErr: "canvas unreachable"},
		{name: "a bad bank gets no quiz", verify: true, quizCount: 2, wantVerify: true, wantErr: "verification failed", result: itembank.VerifyResult{Differences: []itembank.Difference{{Number: 2, Kind: itembank.DiffMissing, Detail: "gone"}}}},
		{name: "a good bank gets its quiz", verify: true, quizCount: 2, wantVerify: true, wantQuiz: true, result: itembank.VerifyResult{PackageQuestions: 3, LiveQuestions: 3}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			path := filepath.Join(t.TempDir(), "quiz.zip")
			writeQTIPackage(t, path, "Bank", 3, "imsmanifest.xml")
			importer := &fakeItemBankImporter{result: itembank.Result{BankURL: "https://canvas/banks/1", BankID: "1", BankName: "Bank", QuestionCount: 3}}
			verifier := &fakeVerifier{result: tt.result, err: tt.verifyErr}
			quiz := &fakeRandomQuizCreator{}
			cmd := &ImportBankCmd{
				CourseID: "7", BankName: "Bank", Package: path, BaseURL: "https://canvas.example.edu",
				BrowserURL: "http://127.0.0.1:9222", OnExisting: tt.onExisting, CreateRandomQuiz: tt.quizCount,
				Verify: tt.verify, Timeout: time.Hour, importer: importer, quizCreator: quiz, verifier: verifier,
			}
			err := cmd.Run(t.Context(), &CLI{})
			if tt.wantErr == "" && err != nil {
				t.Fatalf("Run() error = %v", err)
			}
			if tt.wantErr != "" && (err == nil || !strings.Contains(err.Error(), tt.wantErr)) {
				t.Fatalf("Run() error = %v, want %q", err, tt.wantErr)
			}
			if (verifier.got != nil) != tt.wantVerify {
				t.Fatalf("VerifyBank() called = %v, want %v", verifier.got != nil, tt.wantVerify)
			}
			if (quiz.got != nil) != tt.wantQuiz {
				t.Fatalf("CreateRandomQuiz() called = %v, want %v", quiz.got != nil, tt.wantQuiz)
			}
			if verifier.got == nil {
				return
			}
			if verifier.got.BankID != "1" || verifier.got.BankName != "Bank" || verifier.got.Package != path ||
				verifier.got.Append != (tt.onExisting == "append") || verifier.got.Timeout <= 0 || verifier.got.Timeout > time.Hour {
				t.Fatalf("VerifyBank() request = %+v", verifier.got)
			}
			if tt.wantErr != "" && tt.verifyErr == nil && !strings.Contains(err.Error(), "https://canvas/banks/1") {
				t.Fatalf("Run() error = %v, want it to say where the bank is", err)
			}
		})
	}
}
