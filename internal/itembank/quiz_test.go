package itembank_test

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/jh125486/pdf2qti/internal/itembank"
)

func TestMultiQuizRequest_Validate(t *testing.T) {
	t.Parallel()
	ok := []itembank.QuizDraw{{BankName: "Alpha Bank", Count: 3}, {BankName: "Beta Bank", Count: 1}}
	for _, tt := range []struct {
		name    string
		req     *itembank.MultiQuizRequest
		wantErr string
	}{
		{name: "valid", req: &itembank.MultiQuizRequest{Title: "Midterm Practice", Draws: ok}},
		{name: "one bank", req: &itembank.MultiQuizRequest{Title: "T", Draws: ok[:1]}},
		{name: "nil", wantErr: "quiz request is required"},
		{name: "blank title", req: &itembank.MultiQuizRequest{Title: "   ", Draws: ok}, wantErr: "quiz title is required"},
		{name: "no draws", req: &itembank.MultiQuizRequest{Title: "T"}, wantErr: "at least one Item Bank"},
		{name: "empty bank name", req: &itembank.MultiQuizRequest{Title: "T", Draws: []itembank.QuizDraw{{BankName: "", Count: 1}}}, wantErr: "draw 1: the Item Bank name is empty"},
		{name: "blank bank name", req: &itembank.MultiQuizRequest{Title: "T", Draws: []itembank.QuizDraw{{BankName: "  ", Count: 1}}}, wantErr: "blank"},
		{name: "zero questions", req: &itembank.MultiQuizRequest{Title: "T", Draws: []itembank.QuizDraw{{BankName: "A", Count: 0}}}, wantErr: "at least 1"},
		{name: "negative questions", req: &itembank.MultiQuizRequest{Title: "T", Draws: []itembank.QuizDraw{{BankName: "A", Count: -2}}}, wantErr: "at least 1"},
		{name: "duplicate bank", req: &itembank.MultiQuizRequest{Title: "T", Draws: []itembank.QuizDraw{{BankName: "A", Count: 1}, {BankName: "B", Count: 1}, {BankName: " A ", Count: 2}}}, wantErr: `draw 3: Item Bank "A" is drawn from more than once`},
		{name: "name with a double space", req: &itembank.MultiQuizRequest{Title: "T", Draws: []itembank.QuizDraw{{BankName: "A  B", Count: 1}}}, wantErr: "whitespace"},
		{name: "negative timeout", req: &itembank.MultiQuizRequest{Title: "T", Draws: ok, Timeout: -time.Second}, wantErr: "must not be negative"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			err := tt.req.Validate()
			if tt.wantErr == "" && err != nil {
				t.Fatalf("Validate() error = %v", err)
			}
			if tt.wantErr != "" && (err == nil || !strings.Contains(err.Error(), tt.wantErr)) {
				t.Fatalf("Validate() error = %v, want %q", err, tt.wantErr)
			}
		})
	}
}

func TestParseQuizDraw_Table(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct {
		name    string
		spec    string
		want    itembank.QuizDraw
		wantErr string
	}{
		{name: "plain", spec: "Alpha Bank=5", want: itembank.QuizDraw{BankName: "Alpha Bank", Count: 5}},
		{name: "spaces around", spec: " Alpha Bank = 12 ", want: itembank.QuizDraw{BankName: "Alpha Bank", Count: 12}},
		{name: "split at the last equals sign", spec: "A=B Bank=7", want: itembank.QuizDraw{BankName: "A=B Bank", Count: 7}},
		{name: "name ending in an equals sign", spec: "x==3", want: itembank.QuizDraw{BankName: "x=", Count: 3}},
		{name: "no equals sign", spec: "Alpha Bank", wantErr: `must look like "Exact bank name=N"`},
		{name: "no count", spec: "Alpha Bank=", wantErr: "not a whole number"},
		{name: "count not a number", spec: "Alpha Bank=many", wantErr: "not a whole number"},
		{name: "fractional count", spec: "Alpha Bank=2.5", wantErr: "not a whole number"},
		{name: "zero", spec: "Alpha Bank=0", wantErr: "at least 1"},
		{name: "negative", spec: "Alpha Bank=-1", wantErr: "at least 1"},
		{name: "empty name", spec: "=3", wantErr: "name is empty"},
		{name: "blank name", spec: "  =3", wantErr: "blank"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			got, err := itembank.ParseQuizDraw(tt.spec)
			if tt.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
					t.Fatalf("ParseQuizDraw(%q) error = %v, want %q", tt.spec, err, tt.wantErr)
				}
				return
			}
			if err != nil || got != tt.want {
				t.Fatalf("ParseQuizDraw(%q) = %+v, %v; want %+v", tt.spec, got, err, tt.want)
			}
		})
	}
}

func TestQuizBuildError_Error(t *testing.T) {
	t.Parallel()
	cause := errors.New("select Item Bank \"Beta\": not found in picker")
	for _, tt := range []struct {
		name string
		err  *itembank.QuizBuildError
		want []string
	}{
		{name: "known URL, one configured, one not", err: &itembank.QuizBuildError{Title: "Practice", QuizURL: "https://canvas.example.edu/courses/7/assignments/3?display=full_width", Added: []string{"Alpha"}, NotConfigured: []string{"Beta"}, Err: cause},
			want: []string{"not found in picker", `"Practice" may exist`, "assignments/3", "added and configured: Alpha", "added, not configured: Beta", "nothing was deleted"}},
		{name: "URL unknown, nothing added", err: &itembank.QuizBuildError{Title: "T", Err: cause},
			want: []string{"URL unknown", "added and configured: none", "added, not configured: none"}},
		{name: "a bank that may have been added is listed apart", err: &itembank.QuizBuildError{Title: "T", Added: []string{"Alpha"}, MayBeAdded: []string{"Beta"}, Err: cause},
			want: []string{"added and configured: Alpha", "added, not configured: none", "may have been added (the click may have been sent, its result could not be read): Beta"}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			got := tt.err.Error()
			for _, want := range tt.want {
				if !strings.Contains(got, want) {
					t.Errorf("Error() = %q, missing %q", got, want)
				}
			}
			if !errors.Is(tt.err, cause) {
				t.Error("QuizBuildError does not unwrap to its cause")
			}
		})
	}
}
