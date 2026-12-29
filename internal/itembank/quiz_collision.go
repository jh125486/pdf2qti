package itembank

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"time"
)

// quizListSnapshot is what the Quizzes page shows at one moment.
type quizListSnapshot struct {
	// Titles are the (whitespace-folded) titles of the quiz rows (li.quiz
	// a.ig-title), not page text.
	Titles []string `json:"titles"`
	// Container is true once the quiz list itself (ul#assignment-quizzes inside
	// .item-group-container) is on the page; before that the page is an empty
	// shell.
	Container bool `json:"container"`
	// Loading is true while "Loading" text is visible.
	Loading bool `json:"loading"`
}

// quizListJS reads the Quizzes page as a JSON quizListSnapshot.
const quizListJS = `(() => {
	const fold = ` + foldSpaceJS + `;
	const titles = Array.from(document.querySelectorAll('li.quiz a.ig-title')).map(a => fold(a.innerText));
	const container = Boolean(document.querySelector('.item-group-container ul#assignment-quizzes'));
	const loading = Array.from(document.querySelectorAll('body *')).some(e => e.children.length === 0 && e.offsetParent !== null && !e.closest('li.quiz') && /^loading\b/i.test(fold(e.textContent)));
	return JSON.stringify({titles: titles, container: container, loading: loading});
})()`

const (
	// quizListInterval is the time between samples.
	quizListInterval = 500 * time.Millisecond
	// quizListStableRows is how many times in a row the list is unchanged (1s) make a
	// list with quizzes in it settled.
	quizListStableRows = 2
	// quizListStableEmpty is how many times in a row it is unchanged (5s) make a
	// rendered list container without rows settled: a course with no quizzes.
	quizListStableEmpty = 10
	// quizListSettleTimeout is how long the list may take to settle.
	quizListSettleTimeout = 30 * time.Second
)

func (c ChromedpImporter) readQuizList(ctx context.Context, run chromedpRun) (quizListSnapshot, error) { //nolint:gocritic // ChromedpImporter is passed by value throughout this file
	if c.quizList != nil {
		return c.quizList(ctx)
	}
	var raw string
	if err := runResilient(ctx, run, evaluateInto(quizListJS, &raw)); err != nil {
		return quizListSnapshot{}, err
	}
	var snap quizListSnapshot
	if err := json.Unmarshal([]byte(raw), &snap); err != nil {
		return quizListSnapshot{}, fmt.Errorf("read the Quizzes page: %w", err)
	}
	return snap, nil
}

// quizTitleTaken reports whether a quiz called title is on the Quizzes page. A
// page that renders its list late must not be read too early, so a list counts
// as settled only on positive evidence and while no "Loading" text is visible: at
// least one quiz row whose titles stay the same for 1s, or, for a course without
// quizzes, the list container rendered with no rows for 5s. It fails if
// neither happens in 30s. A match is definitive at once. Titles are compared
// with whitespace folded on both sides.
func (c ChromedpImporter) quizTitleTaken(ctx context.Context, run chromedpRun, title string) (bool, error) { //nolint:gocyclo,gocritic // a polling state machine; ChromedpImporter is passed by value throughout this file
	want := foldName(title)
	timeout := time.NewTimer(quizListSettleTimeout)
	defer timeout.Stop()
	var last []string
	have := false
	same := 0
	for {
		snap, err := c.readQuizList(ctx, run)
		if err != nil {
			return false, err
		}
		for _, t := range snap.Titles {
			if foldName(t) == want {
				return true, nil
			}
		}
		if have && slices.Equal(snap.Titles, last) && !snap.Loading && (len(snap.Titles) > 0 || snap.Container) {
			same++
		} else {
			same = 0
		}
		last, have = snap.Titles, true
		if (len(snap.Titles) > 0 && same >= quizListStableRows) || (len(snap.Titles) == 0 && same >= quizListStableEmpty) {
			return false, nil
		}
		select {
		case <-ctx.Done():
			return false, ctx.Err()
		case <-timeout.C:
			return false, fmt.Errorf("the Quizzes list did not finish loading, so it cannot be checked for a quiz titled %q", title)
		case <-time.After(quizListInterval):
		}
	}
}
