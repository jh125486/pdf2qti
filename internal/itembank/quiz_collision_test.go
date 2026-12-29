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

// TestChromedpImporterQuizTitleTaken_Table covers the wait for a settled
// Quizzes list. It runs in a synctest bubble: the fake page renders in virtual
// time.
func TestChromedpImporterQuizTitleTaken_Table(t *testing.T) {
	t.Parallel()
	type page struct {
		shellUntil     time.Duration // before this the page is an empty shell: no list container
		loadingUntil   time.Duration // "Loading" text is visible until then
		rowsAt         time.Duration // the rows appear at this time
		titles         []string
		neverContainer bool
		neverEnds      bool     // "Loading" never goes
		firstRows      []string // rows shown until rowsAt
	}
	for _, tt := range []struct {
		name      string
		title     string
		page      page
		readErr   error
		wantTaken bool
		wantErr   string
		wantAfter time.Duration // the check may not finish before this
	}{
		{name: "present at once", title: "Practice Mix", page: page{titles: []string{"Practice Mix"}}, wantTaken: true},
		{name: "other quizzes only, settled after 1s", title: "Practice Mix", page: page{titles: []string{"Chapter 1 Quiz"}}, wantAfter: time.Second},
		{name: "list at 4.5s behind Loading", title: "Practice Mix", page: page{shellUntil: 4500 * time.Millisecond, loadingUntil: 4500 * time.Millisecond, rowsAt: 4500 * time.Millisecond, titles: []string{"Chapter 1 Quiz", "Practice Mix"}}, wantTaken: true},
		{name: "empty shell then a late list without the title", title: "Practice Mix", page: page{shellUntil: 4500 * time.Millisecond, loadingUntil: 4500 * time.Millisecond, rowsAt: 4500 * time.Millisecond, titles: []string{"Chapter 1 Quiz"}}, wantAfter: 5500 * time.Millisecond},
		{name: "first rows, the title arrives while Loading is still shown", title: "Practice Mix", page: page{firstRows: []string{"Chapter 1 Quiz"}, loadingUntil: 4 * time.Second, rowsAt: 4 * time.Second, titles: []string{"Chapter 1 Quiz", "Practice Mix"}}, wantTaken: true},
		{name: "rows behind a Loading that never goes", title: "Practice Mix", page: page{neverEnds: true, titles: []string{"Chapter 1 Quiz"}}, wantErr: "did not finish loading"},
		{name: "a course without quizzes needs 5s of an empty list", title: "Practice Mix", page: page{}, wantAfter: 5 * time.Second},
		{name: "an empty shell is not an empty course", title: "Practice Mix", page: page{shellUntil: 3 * time.Second, rowsAt: 3 * time.Second, titles: []string{"Practice Mix"}}, wantTaken: true},
		{name: "never renders", title: "Practice Mix", page: page{neverContainer: true}, wantErr: "did not finish loading"},
		{name: "Loading never goes", title: "Practice Mix", page: page{neverEnds: true}, wantErr: "did not finish loading"},
		{name: "whitespace on the page differs", title: "Practice Mix", page: page{titles: []string{"Practice   Mix "}}, wantTaken: true},
		{name: "whitespace in the wanted title differs", title: " Practice  Mix", page: page{titles: []string{"Practice Mix"}}, wantTaken: true},
		{name: "prefix is not a match", title: "Practice", page: page{titles: []string{"Practice Mix"}}, wantAfter: time.Second},
		{name: "read error", title: "Practice Mix", readErr: errors.New("page gone"), wantErr: "page gone"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				start := time.Now()
				c := ChromedpImporter{quizList: func(context.Context) (quizListSnapshot, error) {
					if tt.readErr != nil {
						return quizListSnapshot{}, tt.readErr
					}
					since := time.Since(start)
					snap := quizListSnapshot{
						Container: !tt.page.neverContainer && since >= tt.page.shellUntil,
						Loading:   tt.page.neverEnds || since < tt.page.loadingUntil,
					}
					snap.Titles = tt.page.firstRows
					if since >= tt.page.rowsAt {
						snap.Titles = tt.page.titles
					}
					return snap, nil
				}}
				taken, err := c.quizTitleTaken(t.Context(), nil, tt.title)
				elapsed := time.Since(start)
				if tt.wantErr != "" {
					if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
						t.Fatalf("quizTitleTaken() error = %v, want %q", err, tt.wantErr)
					}
					return
				}
				if err != nil || taken != tt.wantTaken {
					t.Fatalf("quizTitleTaken() = %v, %v; want %v", taken, err, tt.wantTaken)
				}
				if elapsed < tt.wantAfter {
					t.Fatalf("quizTitleTaken() answered after %v, before the list could be known to be settled (%v)", elapsed, tt.wantAfter)
				}
			})
		})
	}
}

// TestQuizListJS_Chrome reads markup shaped like Canvas's Quizzes page: rows are
// li.quiz with a.ig-title, inside ul#assignment-quizzes; only visible "Loading"
// text counts as loading, and the loading class on a row does not.
func TestQuizListJS_Chrome(t *testing.T) {
	t.Parallel()
	browserCtx := startBankChrome(t)
	const list = `<div class="item-group-container"><ul id="assignment-quizzes">%s</ul></div>`
	row := func(title string) string {
		return `<li class="quiz quiz-loading-overrides"><a class="ig-title" href="#">` + title + `</a></li>`
	}
	for _, tt := range []struct {
		name          string
		html          string
		wantTitles    []string
		wantContainer bool
		wantLoading   bool
	}{
		{name: "rows with odd whitespace", html: strings.Replace(list, "%s", row("  Practice\n   Mix ")+row("Chapter 1 Quiz"), 1), wantTitles: []string{"Practice Mix", "Chapter 1 Quiz"}, wantContainer: true},
		{name: "empty list container", html: strings.Replace(list, "%s", "", 1), wantContainer: true},
		{name: "empty shell", html: `<div id="content"></div>`},
		{name: "page text is not a row", html: `<h3>Practice Mix</h3><a href="#">Chapter 1 Quiz</a><button>Practice Mix</button>`},
		{name: "visible Loading text", html: `<div class="item-group-container"><span>Loading...</span></div>`, wantLoading: true},
		{name: "hidden Loading text", html: `<span style="display:none">Loading...</span>`},
		{name: "a title that merely mentions loading", html: strings.Replace(list, "%s", row("Loading dock safety"), 1), wantTitles: []string{"Loading dock safety"}, wantContainer: true, wantLoading: false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			ctx := newTab(t, browserCtx)
			if err := chromedp.Do(ctx, chromedp.Navigate("data:text/html,"+urlEscapeHTML("<body>"+tt.html+"</body>"))); err != nil {
				t.Fatal(err)
			}
			snap, err := ChromedpImporter{}.readQuizList(ctx, chromedp.Do)
			if err != nil {
				t.Fatalf("readQuizList() error = %v", err)
			}
			if strings.Join(snap.Titles, "|") != strings.Join(tt.wantTitles, "|") || snap.Container != tt.wantContainer || snap.Loading != tt.wantLoading {
				t.Fatalf("readQuizList() = %+v, want titles %q, container %v, loading %v", snap, tt.wantTitles, tt.wantContainer, tt.wantLoading)
			}
		})
	}
}
