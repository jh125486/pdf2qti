// Whitebox tests inject a quiz creator through CreateQuizCmd's unexported test seam.
package commands

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/alecthomas/kong"
	"github.com/jh125486/pdf2qti/internal/itembank"
)

type fakeMultiQuizCreator struct {
	err error
	got *itembank.MultiQuizRequest
}

func (f *fakeMultiQuizCreator) PreflightQuiz(context.Context, *itembank.MultiQuizRequest) error {
	return nil
}

func (f *fakeMultiQuizCreator) CreateQuiz(_ context.Context, req *itembank.MultiQuizRequest) (itembank.QuizResult, error) {
	f.got = req
	total := 0
	for _, d := range req.Draws {
		total += d.Count
	}
	return itembank.QuizResult{QuizURL: "https://canvas/quizzes/2", Title: req.Title, QuestionCount: total, Draws: req.Draws}, f.err
}

func TestCreateQuizCmdRun_Table(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct {
		name       string
		title      string
		draws      []string
		timeout    time.Duration
		dryRun     bool
		createErr  error
		wantErr    string
		wantCalled bool
		wantDraws  []itembank.QuizDraw
	}{
		{name: "two banks", title: "Practice Mix", draws: []string{"Alpha Bank=3", "Beta Bank=5"}, wantCalled: true,
			wantDraws: []itembank.QuizDraw{{BankName: "Alpha Bank", Count: 3}, {BankName: "Beta Bank", Count: 5}}},
		{name: "names with commas and equals signs", title: "T", draws: []string{"Intro, part 1=2", "x=y=4"}, wantCalled: true,
			wantDraws: []itembank.QuizDraw{{BankName: "Intro, part 1", Count: 2}, {BankName: "x=y", Count: 4}}},
		{name: "timeout reaches the creator", title: "T", draws: []string{"A=1"}, timeout: time.Minute, wantCalled: true, wantDraws: []itembank.QuizDraw{{BankName: "A", Count: 1}}},
		{name: "dry run does not touch Canvas", title: "T", draws: []string{"A=1", "B=2"}, dryRun: true},
		{name: "dry run still validates", title: "T", draws: []string{"A=1", "A=2"}, dryRun: true, wantErr: "more than once"},
		{name: "no draw", title: "T", wantErr: "at least one Item Bank"},
		{name: "draw without a count", title: "T", draws: []string{"A"}, wantErr: "--draw"},
		{name: "zero questions", title: "T", draws: []string{"A=0"}, wantErr: "at least 1"},
		{name: "empty bank name", title: "T", draws: []string{"=3"}, wantErr: "name is empty"},
		{name: "duplicate bank", title: "T", draws: []string{"A=1", "B=1", "A=2"}, wantErr: `Item Bank "A" is drawn from more than once`},
		{name: "blank title", title: "  ", draws: []string{"A=1"}, wantErr: "quiz title is required"},
		{name: "negative timeout", title: "T", draws: []string{"A=1"}, timeout: -time.Second, wantErr: "must not be negative"},
		{name: "creator failure names the quiz", title: "Practice Mix", draws: []string{"A=1"}, createErr: errors.New("quiz exists at u"), wantErr: `create quiz "Practice Mix": quiz exists at u`, wantCalled: true,
			wantDraws: []itembank.QuizDraw{{BankName: "A", Count: 1}}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			fake := &fakeMultiQuizCreator{err: tt.createErr}
			cmd := &CreateQuizCmd{
				CourseID: "7", Title: tt.title, Draw: tt.draws, BaseURL: "https://canvas.example.edu",
				BrowserURL: "http://127.0.0.1:9222", Timeout: tt.timeout, DryRun: tt.dryRun, creator: fake,
			}
			err := cmd.Run(t.Context(), &CLI{})
			if tt.wantErr == "" && err != nil {
				t.Fatalf("Run() error = %v", err)
			}
			if tt.wantErr != "" && (err == nil || !strings.Contains(err.Error(), tt.wantErr)) {
				t.Fatalf("Run() error = %v, want %q", err, tt.wantErr)
			}
			if (fake.got != nil) != tt.wantCalled {
				t.Fatalf("CreateQuiz() called = %v, want %v", fake.got != nil, tt.wantCalled)
			}
			if fake.got == nil {
				return
			}
			if fake.got.CourseID != "7" || fake.got.Title != tt.title || fake.got.BaseURL != "https://canvas.example.edu" ||
				fake.got.BrowserURL != "http://127.0.0.1:9222" || fake.got.Timeout != tt.timeout || !slices.Equal(fake.got.Draws, tt.wantDraws) {
				t.Fatalf("CreateQuiz() request = %+v, want draws %+v", fake.got, tt.wantDraws)
			}
		})
	}
}

// TestCreateQuizCmd_ParsesRepeatedDraws proves --draw repeats, keeps commas in a
// bank name and keeps the order.
func TestCreateQuizCmd_ParsesRepeatedDraws(t *testing.T) {
	t.Parallel()
	var cli CLI
	parser, err := kong.New(&cli, kong.Name("pdf2qti"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := parser.Parse([]string{"create-quiz", "--course-id", "7", "--title", "T", "--draw", "Intro, part 1=2", "--draw", "Beta=4", "--dry-run"}); err != nil {
		t.Fatalf("Parse() error = %v", err)
	}
	if want := []string{"Intro, part 1=2", "Beta=4"}; !slices.Equal(cli.CreateQuiz.Draw, want) {
		t.Fatalf("Draw = %q, want %q", cli.CreateQuiz.Draw, want)
	}
	var fresh CLI
	parser, err = kong.New(&fresh, kong.Name("pdf2qti"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := parser.Parse([]string{"create-quiz", "--course-id", "7", "--title", "T"}); err == nil {
		t.Fatal("Parse() without --draw succeeded, want an error (at least one is required)")
	}
}

// TestImportBankCmd_VerifyDefaultsOn proves the flag defaults to on and can be
// negated, through the real parser.
func TestImportBankCmd_VerifyDefaultsOn(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct {
		args []string
		want bool
	}{
		{args: []string{"import-bank", "--course-id", "7", "--bank-name", "B", "--package", "q.zip"}, want: true},
		{args: []string{"import-bank", "--course-id", "7", "--bank-name", "B", "--package", "q.zip", "--no-verify"}, want: false},
		{args: []string{"import-bank", "--course-id", "7", "--bank-name", "B", "--package", "q.zip", "--verify"}, want: true},
	} {
		var cli CLI
		parser, err := kong.New(&cli, kong.Name("pdf2qti"))
		if err != nil {
			t.Fatal(err)
		}
		if _, err := parser.Parse(tt.args); err != nil {
			t.Fatalf("Parse(%v) error = %v", tt.args, err)
		}
		if cli.ImportBank.Verify != tt.want {
			t.Errorf("Parse(%v): Verify = %v, want %v", tt.args, cli.ImportBank.Verify, tt.want)
		}
	}
}
