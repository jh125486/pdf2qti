// Whitebox tests inject a verifier through the commands' unexported test seam.
package commands

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/jh125486/pdf2qti/internal/itembank"
)

type fakeVerifier struct {
	result itembank.VerifyResult
	err    error
	got    *itembank.VerifyRequest
}

func (f *fakeVerifier) VerifyBank(_ context.Context, req *itembank.VerifyRequest) (itembank.VerifyResult, error) {
	clone := *req
	f.got = &clone
	if f.result.BankURL == "" {
		f.result.BankURL = "https://canvas/courses/7/banks/1"
	}
	return f.result, f.err
}

func TestVerifyBankCmdRun_Table(t *testing.T) { //nolint:gocyclo // table covers every outcome of the comparison
	t.Parallel()
	differing := itembank.VerifyResult{PackageQuestions: 3, LiveQuestions: 2, Differences: []itembank.Difference{
		{Number: 2, Kind: itembank.DiffKey, Detail: "wrong key"},
		{Number: 3, Kind: itembank.DiffMissing, Detail: "gone"},
	}}
	for _, tt := range []struct {
		name       string
		bankName   string
		onExisting string
		timeout    time.Duration
		result     itembank.VerifyResult
		verifyErr  error
		wantErr    string
		wantCalled bool
	}{
		{name: "matching bank", result: itembank.VerifyResult{PackageQuestions: 3, LiveQuestions: 3}, wantCalled: true},
		{name: "append passes through", onExisting: "append", result: itembank.VerifyResult{PackageQuestions: 3, LiveQuestions: 5}, wantCalled: true},
		{name: "every difference is listed", result: differing, wantErr: "package question 3: missing from Canvas", wantCalled: true},
		{name: "first difference too", result: differing, wantErr: "package question 2: answer key differs", wantCalled: true},
		{name: "browser failure", verifyErr: errors.New("canvas unreachable"), wantErr: "canvas unreachable", wantCalled: true},
		{name: "negative timeout", timeout: -time.Second, wantErr: "--timeout: timeout must not be negative"},
		{name: "blank bank name", bankName: "  ", wantErr: "--bank-name"},
		{name: "timeout reaches the verifier", timeout: time.Minute, result: itembank.VerifyResult{PackageQuestions: 3, LiveQuestions: 3}, wantCalled: true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			path := filepath.Join(t.TempDir(), "quiz.zip")
			writeQTIPackage(t, path, "Bank", 3, "imsmanifest.xml")
			bankName := "Bank"
			if tt.bankName != "" {
				bankName = tt.bankName
			}
			fake := &fakeVerifier{result: tt.result, err: tt.verifyErr}
			cmd := &VerifyBankCmd{
				CourseID: "7", BankName: bankName, Package: path, BaseURL: "https://canvas.example.edu",
				BrowserURL: "http://127.0.0.1:9222", OnExisting: tt.onExisting, Timeout: tt.timeout, verifier: fake,
			}
			err := cmd.Run(t.Context(), &CLI{})
			if tt.wantErr == "" && err != nil {
				t.Fatalf("Run() error = %v", err)
			}
			if tt.wantErr != "" && (err == nil || !strings.Contains(err.Error(), tt.wantErr)) {
				t.Fatalf("Run() error = %v, want %q", err, tt.wantErr)
			}
			if (fake.got != nil) != tt.wantCalled {
				t.Fatalf("VerifyBank() called = %v, want %v", fake.got != nil, tt.wantCalled)
			}
			if fake.got == nil {
				return
			}
			if fake.got.CourseID != "7" || fake.got.BankName != bankName || fake.got.Package != path || fake.got.BankID != "" ||
				fake.got.BrowserURL != "http://127.0.0.1:9222" || fake.got.Append != (tt.onExisting == "append") {
				t.Fatalf("VerifyBank() request = %+v", fake.got)
			}
			// Reading the package uses up a little of the limit.
			if used := tt.timeout - fake.got.Timeout; used < 0 || used > 10*time.Second || (tt.timeout == 0) != (fake.got.Timeout == 0) {
				t.Fatalf("VerifyBank() timeout = %v, want just under %v", fake.got.Timeout, tt.timeout)
			}
		})
	}
}

func TestVerifyBankCmdRun_PackageErrors(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	for name, tt := range map[string]struct {
		path    string
		wantErr string
	}{
		"missing":     {path: filepath.Join(dir, "none.zip"), wantErr: "read package"},
		"not a ZIP":   {path: filepath.Join(dir, "quiz.txt"), wantErr: ".zip file"},
		"no manifest": {path: filepath.Join(dir, "nomanifest.zip"), wantErr: "lacks root imsmanifest.xml"},
	} {
		if name == "no manifest" {
			writeZIP(t, tt.path, "assessment.xml")
		}
		fake := &fakeVerifier{}
		cmd := &VerifyBankCmd{CourseID: "7", BankName: "Bank", Package: tt.path, BrowserURL: "http://127.0.0.1:9222", verifier: fake}
		if err := cmd.Run(t.Context(), &CLI{}); err == nil || !strings.Contains(err.Error(), tt.wantErr) {
			t.Errorf("%s: Run() error = %v, want %q", name, err, tt.wantErr)
		}
		if fake.got != nil {
			t.Errorf("%s: VerifyBank() was called", name)
		}
	}
}
