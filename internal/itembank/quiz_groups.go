package itembank

import (
	"context"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/chromedp/chromedp"
)

// groupState is what one quiz group's editor shows.
type groupState struct {
	// Source is the editor's "Source bank" input (whitespace folded).
	Source string `json:"source"`
	// Random is whether "Randomly select questions" is the chosen option.
	Random bool `json:"random"`
	// Count is the "Number of questions" input, empty when there is none.
	Count string `json:"count"`
}

// editorHelpersJS defines, for a snippet running in the page, how the open group
// editor's fields are found: by the labels Canvas attaches to its inputs
// ("Select the source bank", "Number of questions") and the random radio
// (input[type=radio][value=rand]), falling back to the label and span texts.
const editorHelpersJS = `
	const fold = ` + foldSpaceJS + `;
	const inputs = Array.from(document.querySelectorAll('input'));
	const labelOf = i => fold((i.labels && i.labels[0] ? i.labels[0].innerText : '') || i.getAttribute('aria-label') || '').toLowerCase();
	const byTextNear = text => {
		const el = Array.from(document.querySelectorAll('span, label, div')).find(e => e.children.length === 0 && fold(e.textContent).toLowerCase() === text);
		for (let cur = el && el.parentElement, i = 0; cur && i < 5; cur = cur.parentElement, i++) {
			const found = cur.querySelectorAll('input');
			if (found.length === 1) { return found[0]; }
		}
		return null;
	};
	const findSource = () => inputs.find(i => labelOf(i).includes('source bank')) || byTextNear('source bank');
	const findCount = () => inputs.find(i => labelOf(i).includes('number of questions')) || byTextNear('number of questions');
	const randomRadio = () => document.querySelector('input[type=radio][value=rand]');
`

// groupStateJS reads the open group editor as a JSON groupState.
const groupStateJS = `(() => {` + editorHelpersJS + `
	const source = findSource();
	let random = false;
	const radio = randomRadio();
	if (radio) {
		random = radio.checked === true;
	} else {
		const label = Array.from(document.querySelectorAll('label')).find(l => l.textContent.trim().toLowerCase().includes('randomly select questions'));
		const control = label && (label.control || label.querySelector('input'));
		random = Boolean(control) && (control.checked === true || control.getAttribute('aria-checked') === 'true');
	}
	const count = findCount();
	return JSON.stringify({source: source ? fold(source.value) : '', random: random, count: count ? fold(count.value) : ''});
})()`

// editorOpenJS is true while a group editor is on the page.
const editorOpenJS = `(Boolean(document.querySelector('input[type=radio][value=rand]')) || ` + `Array.from(document.querySelectorAll('label')).some(l => l.textContent.trim().toLowerCase().includes('randomly select questions')))`

// editorClosedJS is true once no group editor is on the page.
const editorClosedJS = `!` + editorOpenJS

// clickRandomOptionJS chooses "Randomly select questions".
const clickRandomOptionJS = `(() => {
	const radio = document.querySelector('input[type=radio][value=rand]');
	if (radio) { radio.click(); return true; }
	const target = Array.from(document.querySelectorAll('label')).find(l => l.textContent.trim().toLowerCase().includes('randomly select questions'));
	if (target) { target.click(); return true; }
	return false;
})()`

// clickDoneJS clicks the editor's Done button.
const clickDoneJS = `(() => {
	const done = document.querySelector('[data-automation="sdk-done-button"]') ||
		Array.from(document.querySelectorAll('button,a,[role="button"]')).find(el => el.innerText.trim().toLowerCase().includes('done'));
	if (done) { done.click(); return true; }
	return false;
})()`

// foldName folds whitespace the way foldSpaceJS does, for comparing names.
func foldName(s string) string { return strings.Join(strings.Fields(s), " ") }

// matches reports whether the state is a group that draws n random questions
// from bank.
func (s groupState) matches(bank string, n int) bool {
	return foldName(s.Source) == foldName(bank) && s.Random && strings.TrimSpace(s.Count) == strconv.Itoa(n)
}

// describe says what the group draws, for an error.
func (s groupState) describe() string {
	mode := "all questions"
	if s.Random {
		mode = "random questions"
	}
	return fmt.Sprintf("source bank %q, %s, count %q", s.Source, mode, s.Count)
}

// readGroupState opens the editor of the kth (0-based) group, reads it and
// closes it again with Cancel, so nothing is changed.
func (c ChromedpImporter) readGroupState(ctx context.Context, run chromedpRun, k int) (groupState, error) { //nolint:gocritic // ChromedpImporter is passed by value throughout this file
	if c.groupState != nil {
		return c.groupState(ctx, k)
	}
	ok, err := c.evaluateBool(ctx, run, clickGroupEditJS(k))
	if err != nil {
		return groupState{}, err
	}
	if !ok {
		return groupState{}, fmt.Errorf("the edit control of group %d was not found", k+1)
	}
	if err := runResilient(ctx, run, chromedp.Poll[chromedp.Void](editorOpenJS, chromedp.WithPollingTimeout(10*time.Second))); err != nil {
		return groupState{}, fmt.Errorf("wait for the editor of group %d: %w", k+1, err)
	}
	st, err := c.readEditorFields(ctx, run, k)
	if err != nil {
		return groupState{}, err
	}
	cancelled, err := c.evaluateBool(ctx, run, cancelEditorJS)
	if err != nil {
		return groupState{}, err
	}
	if !cancelled {
		return groupState{}, fmt.Errorf("the editor of group %d has no Cancel button to close it", k+1)
	}
	if err := runResilient(ctx, run, chromedp.Poll[chromedp.Void](editorClosedJS, chromedp.WithPollingTimeout(10*time.Second))); err != nil {
		return groupState{}, fmt.Errorf("close the editor of group %d: %w", k+1, err)
	}
	return st, nil
}

const (
	// editorFillTimeout is how long a freshly opened editor may take to fill
	// its inputs.
	editorFillTimeout  = 3 * time.Second
	editorFillInterval = 100 * time.Millisecond
)

// readEditorFields reads the open editor once its inputs are filled: the
// Source bank is not empty and, when random questions are chosen, neither is
// the count. A value that never fills is returned as it is.
func (c ChromedpImporter) readEditorFields(ctx context.Context, run chromedpRun, k int) (groupState, error) { //nolint:gocritic // ChromedpImporter is passed by value throughout this file
	deadline := time.Now().Add(editorFillTimeout)
	for {
		var raw string
		if err := runResilient(ctx, run, evaluateInto(groupStateJS, &raw)); err != nil {
			return groupState{}, err
		}
		var st groupState
		if err := json.Unmarshal([]byte(raw), &st); err != nil {
			return groupState{}, fmt.Errorf("read the editor of group %d: %w", k+1, err)
		}
		if (st.Source != "" && (!st.Random || st.Count != "")) || !time.Now().Before(deadline) {
			return st, nil
		}
		select {
		case <-ctx.Done():
			return groupState{}, ctx.Err()
		case <-time.After(editorFillInterval):
		}
	}
}

// readGroupStates reads the first n groups.
func (c ChromedpImporter) readGroupStates(ctx context.Context, run chromedpRun, n int) ([]groupState, error) { //nolint:gocritic // ChromedpImporter is passed by value throughout this file
	states := make([]groupState, 0, n)
	for k := range n {
		st, err := c.readGroupState(ctx, run, k)
		if err != nil {
			return nil, err
		}
		states = append(states, st)
	}
	return states, nil
}

// checkDraws compares the states of ALL the quiz's groups with the draws: as
// many groups as draws, and every draw has exactly one group whose editor
// shows that source bank, random questions and that count.
func checkDraws(states []groupState, draws []QuizDraw) error {
	if len(states) != len(draws) {
		return fmt.Errorf("the quiz has %d group(s), want %d", len(states), len(draws))
	}
	for _, d := range draws {
		var found []groupState
		for _, st := range states {
			if foldName(st.Source) == foldName(d.BankName) {
				found = append(found, st)
			}
		}
		switch {
		case len(found) == 0:
			return fmt.Errorf("no group draws from %q", d.BankName)
		case len(found) > 1:
			return fmt.Errorf("%d groups draw from %q", len(found), d.BankName)
		case !found[0].matches(d.BankName, d.Count):
			return fmt.Errorf("the group for %q has %s, want %d random questions", d.BankName, found[0].describe(), d.Count)
		}
	}
	return nil
}

// verifyGroup checks, by opening editors, that the group just configured (the
// idx-th, 0-based) draws draw.Count random questions from draw.BankName. Only
// when that group's source is not the wanted bank are the earlier groups read
// too (an edit that landed on another group). Canvas's optimistic UI can show
// the change before it applies, so it retries for a while.
func (c ChromedpImporter) verifyGroup(ctx context.Context, run chromedpRun, idx int, draw QuizDraw) error { //nolint:gocritic // ChromedpImporter is passed by value throughout this file
	deadline := time.Now().Add(10 * time.Second)
	var last error
	for {
		st, err := c.readGroupState(ctx, run, idx)
		if err != nil {
			return err
		}
		switch {
		case st.matches(draw.BankName, draw.Count):
			return nil
		case foldName(st.Source) == foldName(draw.BankName):
			last = fmt.Errorf("the group for %q has %s, want %d random questions", draw.BankName, st.describe(), draw.Count)
		default:
			last = fmt.Errorf("the newest group draws from %q, not %q", st.Source, draw.BankName)
			for k := range idx {
				other, err := c.readGroupState(ctx, run, k)
				if err != nil {
					return err
				}
				if other.matches(draw.BankName, draw.Count) {
					return nil
				}
				if foldName(other.Source) == foldName(draw.BankName) {
					last = fmt.Errorf("the group for %q has %s, want %d random questions", draw.BankName, other.describe(), draw.Count)
				}
			}
		}
		if time.Now().After(deadline) {
			return last
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(500 * time.Millisecond):
		}
	}
}
