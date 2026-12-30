package itembank

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/chromedp/chromedp"
)

// QuizDraw asks a quiz to draw Count random questions from the bank named
// BankName.
type QuizDraw struct {
	BankName string
	Count    int
}

// MultiQuizRequest describes ONE New Quiz whose groups draw random questions from
// several Item Banks, in order, and the Canvas session to drive it with.
type MultiQuizRequest struct {
	BaseURL          string
	BrowserURL       string
	ChromeProfileDir string
	Username         string
	Password         string
	CourseID         string
	Title            string
	Draws            []QuizDraw
	// Timeout bounds the whole run. Zero keeps the automatic budget.
	Timeout time.Duration
}

// MultiQuizCreator creates an unpublished New Quiz from random questions of
// several Item Banks through Canvas's authenticated browser UI.
type MultiQuizCreator interface {
	PreflightQuiz(context.Context, *MultiQuizRequest) error
	CreateQuiz(context.Context, *MultiQuizRequest) (QuizResult, error)
}

// Validate rejects a request that could not produce the quiz it describes: a
// blank title, no draws, an empty or repeated bank name, fewer than one
// question, a negative timeout.
func (r *MultiQuizRequest) Validate() error {
	if r == nil {
		return errors.New("quiz request is required")
	}
	if err := ValidateTimeout(r.Timeout); err != nil {
		return err
	}
	if strings.TrimSpace(r.Title) == "" {
		return errors.New("quiz title is required")
	}
	if len(r.Draws) == 0 {
		return errors.New("at least one Item Bank to draw from is required")
	}
	seen := make(map[string]bool, len(r.Draws))
	for i, d := range r.Draws {
		name, err := NormalizeBankName(d.BankName)
		if err != nil {
			return fmt.Errorf("draw %d: %w", i+1, err)
		}
		if name == "" {
			return fmt.Errorf("draw %d: the Item Bank name is empty", i+1)
		}
		if d.Count < 1 {
			return fmt.Errorf("draw %d (%q): the number of questions must be at least 1: %d", i+1, name, d.Count)
		}
		if seen[name] {
			return fmt.Errorf("draw %d: Item Bank %q is drawn from more than once", i+1, name)
		}
		seen[name] = true
	}
	return nil
}

// ParseQuizDraw parses "Bank name=N". The split is at the LAST "=", so a bank
// name may contain "=".
func ParseQuizDraw(spec string) (QuizDraw, error) {
	cut := strings.LastIndex(spec, "=")
	if cut < 0 {
		return QuizDraw{}, fmt.Errorf(`draw %q must look like "Exact bank name=N"`, spec)
	}
	name, err := NormalizeBankName(spec[:cut])
	if err != nil {
		return QuizDraw{}, fmt.Errorf("draw %q: %w", spec, err)
	}
	if name == "" {
		return QuizDraw{}, fmt.Errorf("draw %q: the Item Bank name is empty", spec)
	}
	count, err := strconv.Atoi(strings.TrimSpace(spec[cut+1:]))
	if err != nil {
		return QuizDraw{}, fmt.Errorf("draw %q: %q is not a whole number of questions", spec, strings.TrimSpace(spec[cut+1:]))
	}
	if count < 1 {
		return QuizDraw{}, fmt.Errorf("draw %q: the number of questions must be at least 1", spec)
	}
	return QuizDraw{BankName: name, Count: count}, nil
}

// QuizBuildError reports a failure from the moment the quiz may exist in
// Canvas. It says which banks were configured and which were added but not
// configured, and where the quiz is (when known); nothing is ever deleted.
type QuizBuildError struct {
	Title string
	// QuizURL is the quiz's address, empty when it could not be read.
	QuizURL string
	// Added lists the banks whose groups were added and configured, in order.
	Added []string
	// NotConfigured lists banks whose group was added but whose random
	// selection was not confirmed.
	NotConfigured []string
	// MayBeAdded lists banks whose "Add this bank to quiz" click may have been
	// sent but whose result could not be read, so the group may or may not exist.
	MayBeAdded []string
	Err        error
}

// Error implements error.
func (e *QuizBuildError) Error() string {
	list := func(names []string) string {
		if len(names) == 0 {
			return "none"
		}
		return strings.Join(names, ", ")
	}
	where := "URL unknown"
	if e.QuizURL != "" {
		where = e.QuizURL
	}
	maybe := ""
	if len(e.MayBeAdded) > 0 {
		maybe = "; banks that may have been added (the click may have been sent, its result could not be read): " + list(e.MayBeAdded)
	}
	return fmt.Sprintf("%v (the unpublished quiz %q may exist (%s); banks added and configured: %s; banks added, not configured: %s%s; nothing was deleted)", e.Err, e.Title, where, list(e.Added), list(e.NotConfigured), maybe)
}

// Unwrap returns the failure.
func (e *QuizBuildError) Unwrap() error { return e.Err }

// Selectors of the observed quiz-builder markup (live).
const (
	// itemBanksButtonSelector opens the "Add from item bank" picker.
	itemBanksButtonSelector = `[data-automation="sdk-item-banks-button"]`
	// addBankButtonSelector adds the chosen bank, inside the picker dialog.
	addBankButtonSelector = `[role="dialog"] [data-automation="sdk-add-bank-to-quiz-button"]`
	// groupEditSelector is the edit control of one group; its text says
	// "questions A through B" (B-A+1 is the bank's question count, which two
	// banks can share, so it does not identify a group).
	groupEditSelector = `[data-automation="sdk-edit-question-button"]`
	// returnToQuizText is the picker's button that closes it.
	returnToQuizText = "Return to quiz"
	// addBankStep is the label of the step that adds a bank to the quiz; once it
	// is done the bank may be in the quiz, not configured yet.
	addBankStep = "add Item Bank to quiz"
)

// groupCountIsJS is true when the quiz has exactly n groups.
func groupCountIsJS(n int) string {
	return `document.querySelectorAll('` + groupEditSelector + `').length === ` + strconv.Itoa(n)
}

// groupCountAtLeastJS is true when the quiz has at least n groups.
func groupCountAtLeastJS(n int) string {
	return `document.querySelectorAll('` + groupEditSelector + `').length >= ` + strconv.Itoa(n)
}

// clickGroupEditJS opens the editor of the nth (0-based) group, returning
// whether there was one.
func clickGroupEditJS(n int) string {
	return clickJS(`document.querySelectorAll('` + groupEditSelector + `')[` + strconv.Itoa(n) + `]`)
}

// sourceBankIsJS is true when the editor's "Source bank" input holds name
// (whitespace folded).
func sourceBankIsJS(name string) string {
	return `(() => {` + editorHelpersJS + `
		const input = findSource();
		return Boolean(input) && fold(input.value) === fold(` + jsString(name) + `);
	})()`
}

// cancelEditorJS clicks the group editor's "Cancel" button.
const cancelEditorJS = `(() => {
	const b = Array.from(document.querySelectorAll('button')).find(e => e.innerText.trim().toLowerCase() === 'cancel');
	if (b) { b.click(); return true; }
	return false;
})()`

// radioLabelAbsentJS is true once no <label> contains text (the editor closed).
func radioLabelAbsentJS(text string) string { return `!(` + radioLabelPresentJS(text) + `)` }

// multiQuizBudget is the automatic budget of a quiz with n banks. One-off
// part: login ~23s, quiz setup 10s, the Item Bank action 30s, the title check
// (up to 30s for the list to settle) and the first persistence attempts'
// navigation and settles ~100s: 420s together with the final check's fixed
// part. Each bank adds the picker (at most ~83s: 10s search box, 3 typing
// attempts of 5s+6s, 10s for the typed value, 30s for the filter; typically
// 2-3s), the group wait (30s), the editor (10s + up to 3s to fill), the count
// field (10s), Done and the wait for the editor to close (15s), the per-bank
// check (one editor, up to 10s of retries, ~25s) = ~210s, and one editor read
// in each of up to 3 final persistence attempts (~25s each) = 75s: 285s a bank.
func multiQuizBudget(n int) time.Duration {
	return 420*time.Second + time.Duration(max(n, 1))*285*time.Second
}

type quizStep struct {
	label string
	do    func(context.Context) error
}

// PreflightRandomQuiz checks that the derived quiz title is available before
// Item Bank import mutates Canvas.
func (c ChromedpImporter) PreflightRandomQuiz(ctx context.Context, req *QuizRequest) error { //nolint:gocritic // ChromedpImporter is passed by value throughout this file
	if err := validateQuizRequest(req, false); err != nil {
		return err
	}
	return c.PreflightQuiz(ctx, singleBankQuiz(req))
}

// CreateRandomQuiz creates a New Quiz with random questions from one bank: the
// one-bank case of CreateQuiz, titled after the bank.
func (c ChromedpImporter) CreateRandomQuiz(ctx context.Context, req *QuizRequest) (QuizResult, error) { //nolint:gocritic // ChromedpImporter is passed by value throughout this file
	if err := validateQuizRequest(req, true); err != nil {
		return QuizResult{}, err
	}
	return c.CreateQuiz(ctx, singleBankQuiz(req))
}

func singleBankQuiz(req *QuizRequest) *MultiQuizRequest {
	name := strings.TrimSpace(req.BankName)
	return &MultiQuizRequest{
		BaseURL: req.BaseURL, BrowserURL: req.BrowserURL, ChromeProfileDir: req.ChromeProfileDir,
		Username: req.Username, Password: req.Password, CourseID: req.CourseID,
		Title: QuizTitle(name), Draws: []QuizDraw{{BankName: name, Count: req.QuestionCount}},
		Timeout: req.Timeout,
	}
}

// PreflightQuiz checks that no quiz with the requested title exists yet.
func (c ChromedpImporter) PreflightQuiz(ctx context.Context, req *MultiQuizRequest) (err error) { //nolint:gocritic // ChromedpImporter is passed by value throughout this file
	if err := req.Validate(); err != nil {
		return err
	}
	base, err := canvasURL(req.BaseURL, req.CourseID, "/quizzes")
	if err != nil {
		return err
	}
	ctx, tracker := withStepTracker(ctx)
	ctx, cancel := withRunTimeout(ctx, req.Timeout)
	defer cancel()
	defer func() { err = finishRun(ctx, tracker, req.Timeout, readOnlyTimeoutAdvice, err) }()
	setStep(ctx, "starting the browser")
	browser, cancelBrowser, err := newBrowserContext(ctx, req.BrowserURL, req.ChromeProfileDir)
	if err != nil {
		return err
	}
	defer cancelBrowser()
	browser, workCancel := context.WithTimeout(browser, quizBudget(req.Timeout, 120*time.Second))
	defer workCancel()
	run := c.run
	if run == nil {
		run = chromedp.Do
	}
	if err := startSession(browser, run); err != nil {
		return err
	}
	if req.BrowserURL == "" {
		if err := c.ensureSession(browser, run, req.BaseURL, req.Username, req.Password); err != nil {
			return err
		}
	}
	setStep(browser, "opening the Quizzes page")
	if err := run(browser, chromedp.Navigate(base), chromedp.WaitReady(chromedp.CSS("body")), chromedp.Sleep(time.Second)); err != nil {
		return fmt.Errorf("open Quizzes: %w", err)
	}
	setStep(browser, "checking that the quiz title is free")
	return c.checkQuizCollision(browser, run, strings.TrimSpace(req.Title))
}

// quizBuild is the state of one CreateQuiz run that a failure report needs.
type quizBuild struct {
	title string
	url   string
	// mayExist is set when the Build button is about to be clicked.
	mayExist bool
	// built is set once the Build click has succeeded, when the page is the
	// quiz's own.
	built         bool
	added         []string
	notConfigured []string
	// pending is the bank whose add step is running.
	pending string
}

// beforeClick marks the failure of a step that never sent its click to Canvas
// (the button was not enabled or not found), so nothing was changed by it.
type beforeClick struct{ err error }

func (e beforeClick) Error() string { return e.err.Error() }
func (e beforeClick) Unwrap() error { return e.err }

// report wraps a failure with where the quiz is and which banks it has, from
// the moment the quiz may exist.
func (b *quizBuild) report(err error) error {
	if err == nil || !b.mayExist {
		return err
	}
	var mayBeAdded []string
	if b.pending != "" && !errors.As(err, new(beforeClick)) {
		mayBeAdded = []string{b.pending}
	}
	return &QuizBuildError{Title: b.title, QuizURL: b.url, Added: b.added, NotConfigured: b.notConfigured, MayBeAdded: mayBeAdded, Err: err}
}

// onStep tracks what a step has done to the quiz. It runs before and after
// every step.
func (b *quizBuild) onStep(label string, done bool) {
	switch {
	case !done && label == buildQuizStep:
		b.mayExist = true
	case done && label == buildQuizStep:
		b.built = true
	case strings.HasPrefix(label, addBankStep):
		name, err := strconv.Unquote(strings.TrimSpace(strings.TrimPrefix(label, addBankStep)))
		if err != nil {
			name = label
		}
		if !done {
			// A failure in this step is reported as "may have been added" (see
			// report) unless the click was never sent.
			b.pending = name
			return
		}
		// Recorded at once: from here on the bank may be in the quiz, even when
		// a later step (closing the picker, its group appearing) fails.
		b.pending = ""
		b.notConfigured = append(b.notConfigured, name)
	}
}

// groupConfigured moves a bank from not-configured to configured.
func (b *quizBuild) groupConfigured(bank string) {
	b.notConfigured = slices.DeleteFunc(b.notConfigured, func(n string) bool { return n == bank })
	b.added = append(b.added, bank)
}

// CreateQuiz drives Canvas's New Quizzes builder to make ONE unpublished quiz
// whose groups draw N random questions from each requested bank, in order.
// Canvas does not expose creation of Item Bank-backed quiz groups through its
// public API, so this intentionally uses only visible UI controls in an
// authenticated browser. A failure after the quiz exists is a *QuizBuildError;
// nothing is ever deleted.
func (c ChromedpImporter) CreateQuiz(ctx context.Context, req *MultiQuizRequest) (result QuizResult, err error) { //nolint:gocyclo,gocritic // browser UI state machine; ChromedpImporter passed by value throughout this file
	if err := req.Validate(); err != nil {
		return QuizResult{}, err
	}
	base, err := canvasURL(req.BaseURL, req.CourseID, "/quizzes")
	if err != nil {
		return QuizResult{}, err
	}
	title := strings.TrimSpace(req.Title)
	build := &quizBuild{title: title}
	ctx, tracker := withStepTracker(ctx)
	ctx, cancel := withRunTimeout(ctx, req.Timeout)
	defer cancel()
	defer func() {
		err = finishRun(ctx, tracker, req.Timeout, quizTimeoutAdvice, build.report(err))
	}()
	browser, cancelBrowser, err := newBrowserContext(ctx, req.BrowserURL, req.ChromeProfileDir)
	if err != nil {
		return QuizResult{}, err
	}
	defer cancelBrowser()
	// The automatic budget (see multiQuizBudget) is 420s plus 285s per bank,
	// which covers the longer checks: the wait for each group's editor to close
	// after Done, the editor reads, the settled-list title check and the
	// persistence confirmation that opens every group's editor. An explicit
	// --timeout replaces it.
	tab := browser
	browser, workCancel := context.WithTimeout(browser, quizBudget(req.Timeout, multiQuizBudget(len(req.Draws))))
	defer workCancel()
	run := c.run
	if run == nil {
		run = chromedp.Do
	}
	if err := startSession(browser, run); err != nil {
		return QuizResult{}, err
	}
	if req.BrowserURL == "" {
		if err := c.ensureSession(browser, run, req.BaseURL, req.Username, req.Password); err != nil {
			return QuizResult{}, err
		}
	}
	setStep(browser, "opening the Quizzes page")
	if err := run(browser, chromedp.Navigate(base), chromedp.WaitReady(chromedp.CSS("body")), chromedp.Sleep(time.Second)); err != nil {
		return QuizResult{}, fmt.Errorf("open Quizzes: %w", err)
	}
	setStep(browser, "checking that the quiz title is free")
	if err := c.checkQuizCollision(browser, run, title); err != nil {
		return QuizResult{}, err
	}
	if err := runQuizSteps(browser, c.quizSetupSteps(run, title), build.onStep); err != nil {
		if build.built {
			// The quiz exists and the page is its own: say where it is.
			build.url = c.bestEffortLocation(tab, run)
		}
		return QuizResult{}, err
	}
	var quizURL string
	var locationErr error
	if c.quizLocation != nil {
		quizURL, locationErr = c.quizLocation(browser)
	} else {
		locationErr = run(browser, capture(chromedp.Location(), &quizURL))
	}
	if locationErr != nil {
		return QuizResult{}, fmt.Errorf("read quiz URL: %w", locationErr)
	}
	if strings.TrimSpace(quizURL) == "" {
		return QuizResult{}, fmt.Errorf("quiz URL is empty after creation; cannot confirm it was persisted")
	}
	build.url = quizURL
	total := 0
	for i, draw := range req.Draws {
		if err := runQuizSteps(browser, c.bankGroupSteps(run, i, draw), build.onStep); err != nil {
			return QuizResult{}, err
		}
		build.groupConfigured(draw.BankName)
		total += draw.Count
	}
	// The in-page "verify random group" polls can be satisfied by Canvas's
	// optimistic UI before its backend autosave has actually persisted the
	// groups - this is exactly what produced a quiz that reported success, had a
	// valid URL, and contained zero questions. Re-navigate fresh (not Reload)
	// and re-check every group from scratch before reporting success.
	setStep(browser, "re-opening the quiz to confirm its groups were saved")
	if err := c.confirmQuizPersisted(browser, run, quizURL, req.Draws); err != nil {
		return QuizResult{}, err
	}
	return QuizResult{QuizURL: quizURL, Title: title, QuestionCount: total, Draws: req.Draws}, nil
}

// bestEffortLocation reads the browser's current URL for an error report, or
// returns "" when it cannot be read in a few seconds.
func (c ChromedpImporter) bestEffortLocation(ctx context.Context, run chromedpRun) string { //nolint:gocritic // ChromedpImporter is passed by value throughout this file
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	var location string
	var err error
	if c.quizLocation != nil {
		location, err = c.quizLocation(ctx)
	} else {
		err = run(ctx, capture(chromedp.Location(), &location))
	}
	if err != nil {
		return ""
	}
	return strings.TrimSpace(location)
}

// runQuizSteps runs the steps in order. onStep, when set, is told before and
// after each step.
func runQuizSteps(ctx context.Context, steps []quizStep, onStep func(label string, done bool)) error {
	if onStep == nil {
		onStep = func(string, bool) {}
	}
	for _, step := range steps {
		setStep(ctx, step.label)
		onStep(step.label, false)
		if err := step.do(ctx); err != nil {
			return fmt.Errorf("%s: %w", step.label, err)
		}
		onStep(step.label, true)
	}
	return nil
}

// clickStep is a step that clicks a control that opens another page, found by
// js, failing with notFound when there is none. It clicks only once: when the
// navigation tears down the page before the click's result is read, the click
// has worked, and a retry would look for the control on the new page and report
// it missing. The step after it waits for the new page, so a page torn down for
// any other reason still fails there.
func (c ChromedpImporter) clickStep(run chromedpRun, label, js, notFound string) quizStep { //nolint:gocritic // ChromedpImporter is passed by value throughout this file
	return quizStep{label, func(ctx context.Context) error {
		var ok bool
		var err error
		if c.evalBool != nil {
			ok, err = c.evalBool(ctx, js)
		} else {
			err = run(ctx, evaluateInto(js, &ok))
		}
		if isNavigationTeardown(err) {
			return nil
		}
		if err != nil {
			return err
		}
		if !ok {
			return errors.New(notFound)
		}
		return nil
	}}
}

// quizSetupSteps creates the quiz, names it and opens its builder.
func (c ChromedpImporter) quizSetupSteps(run chromedpRun, title string) []quizStep { //nolint:gocritic // ChromedpImporter is passed by value throughout this file
	return []quizStep{
		// The visible "+" is a separate icon, not part of the button's
		// textContent (recorded live: the actual text is "Quiz/Survey"). The
		// click's result is read (rather than a bare chromedp.Evaluate(..., nil))
		// so a click that silently misses errors out here instead of running
		// on into steps that assume the quiz builder actually opened.
		c.clickStep(run, "open quiz creator", clickTextInsensitiveJS("Quiz/Survey"), `"Quiz/Survey" control not found`),
		// Clicking navigates to the quiz builder; evaluating JS in the same
		// instant the execution context is torn down for that navigation
		// intermittently fails with a CDP "context not found" error.
		// runResilient retries exactly that error and the poll below only
		// succeeds on the new document (same race as the Canvas login submit
		// in ensureSession), so no fixed settle delay is needed.
		{"wait for quiz setup", func(ctx context.Context) error {
			return runResilient(ctx, run, chromedp.Poll[chromedp.Void](quizSetupReadyJS, chromedp.WithPollingTimeout(10*time.Second)))
		}},
		// selectNewQuizEngineJS reports one of three outcomes rather than a
		// plain boolean: Canvas doesn't always prompt for an engine choice
		// (only some courses/quizzes hit this dialog), so "no_dialog" is
		// expected and not an error - but "radio clicked, no submit button
		// found" (clicked_no_submit) must be a clear error here (see
		// interpretEngineChoiceResult).
		{"select New Quizzes if prompted", func(ctx context.Context) error {
			var outcome string
			if err := runResilient(ctx, run, evaluateInto(selectNewQuizEngineJS, &outcome)); err != nil {
				return err
			}
			return interpretEngineChoiceResult(outcome)
		}},
		{"wait for quiz title", func(ctx context.Context) error {
			return runResilient(ctx, run, chromedp.WaitVisible(chromedp.CSS(quizTitleSelector)))
		}},
		{"set quiz title", func(ctx context.Context) error {
			return runResilient(ctx, run, chromedp.SetValue(chromedp.CSS(quizTitleSelector), title))
		}},
		c.clickStep(run, buildQuizStep, clickTextInsensitiveJS("Build"), `"Build" control not found`),
		// Same navigation race as above: "Build" navigates to the quiz's
		// build page (/assignments/<id>?display=full_width), and the poll is
		// the settle condition.
		{"wait for Item Bank action", func(ctx context.Context) error {
			return runResilient(ctx, run, chromedp.Poll[chromedp.Void](addFromBankReadyJS, chromedp.WithPollingTimeout(30*time.Second)))
		}},
	}
}

// bankGroupSteps adds the idx-th draw's bank to the quiz as a group and makes
// the group draw draw.Count random questions. Each step names its bank.
func (c ChromedpImporter) bankGroupSteps(run chromedpRun, idx int, draw QuizDraw) []quizStep { //nolint:gocyclo,gocritic // ChromedpImporter is passed by value throughout this file
	bank := " " + strconv.Quote(draw.BankName)
	return []quizStep{
		{"open Item Bank picker" + bank, func(ctx context.Context) error {
			// Polled: after the previous bank's "Return to quiz" the builder can
			// still be re-rendering. The button is found by its stable
			// data-automation attribute, with the old text match as fallback.
			js := `(` + clickSelectorJS(itemBanksButtonSelector) + `) || (` + clickTextInsensitiveJS("Add from item bank") + `)`
			ok, err := c.evaluatePollBool(ctx, run, js, 15*time.Second)
			if err != nil {
				return err
			}
			if !ok {
				return errors.New(`"Add from item bank" control not found`)
			}
			return nil
		}},
		{"select Item Bank" + bank, func(ctx context.Context) error {
			// Wait for the picker dialog itself to render before searching it
			// for the bank entry.
			if err := runResilient(ctx, run, chromedp.WaitVisible(chromedp.CSS(pickerDialogSelector))); err != nil {
				return err
			}
			// The picker lists banks 50 per page, so the bank is found by
			// searching, never by reading only what rendered first; see
			// selectPickerBank.
			return c.selectPickerBank(ctx, run, draw.BankName)
		}},
		// A CDP click on a disabled button reports success but adds nothing -
		// one of the root causes of quizzes created with zero content - so wait
		// for the button to be enabled, then click the same element.
		{addBankStep + bank, func(ctx context.Context) error {
			if err := runResilient(ctx, run, chromedp.WaitEnabled(chromedp.CSS(addBankButtonSelector))); err != nil {
				return beforeClick{err}
			}
			if err := ctx.Err(); err != nil {
				return beforeClick{err}
			}
			// The click is evaluated exactly once, with no retry after a
			// navigation teardown (unlike evaluateBool): a first click that was
			// sent must not be repeated, or its result misread as "not found". The
			// page should not navigate here, so any error, a teardown included,
			// leaves the outcome unknown (see quizBuild.report). Only a button
			// that is not there proves nothing was clicked.
			var ok bool
			var err error
			if c.evalBool != nil {
				ok, err = c.evalBool(ctx, clickSelectorJS(addBankButtonSelector))
			} else {
				err = run(ctx, evaluateInto(clickSelectorJS(addBankButtonSelector), &ok))
			}
			if err != nil {
				return err
			}
			if !ok {
				return beforeClick{errors.New(`"Add this bank to quiz" button not found`)}
			}
			return nil
		}},
		{"return to quiz" + bank, func(ctx context.Context) error {
			ok, err := c.evaluatePollBool(ctx, run, clickTextJS([]string{`[role="dialog"] button`}, returnToQuizText, false), 15*time.Second)
			if err != nil {
				return err
			}
			if !ok {
				return fmt.Errorf("%q button not found", returnToQuizText)
			}
			return runResilient(ctx, run, chromedp.Poll[chromedp.Void](dialogClosedJS, chromedp.WithPollingTimeout(15*time.Second)))
		}},
		// The group's edit control doesn't render until the panel finishes
		// settling after the bank is added.
		{"wait for bank group to appear" + bank, func(ctx context.Context) error {
			return runResilient(ctx, run, chromedp.Poll[chromedp.Void](groupCountAtLeastJS(idx+1), chromedp.WithPollingTimeout(30*time.Second)))
		}},
		{"edit Item Bank group" + bank, func(ctx context.Context) error { return c.editBankGroup(ctx, run, idx, draw.BankName) }},
		{"enable random questions" + bank, func(ctx context.Context) error {
			ok, err := c.evaluateBool(ctx, run, clickRandomOptionJS)
			if err != nil {
				return err
			}
			if !ok {
				return errors.New(`the "Randomly select questions" option was not found`)
			}
			return nil
		}},
		// The "Number of questions" field only exists after the radio above
		// switches the panel into random-selection mode, so poll for it.
		{"locate question count field" + bank, func(ctx context.Context) error {
			ok, err := c.evaluatePollBool(ctx, run, markQuestionCountInputJS(), 10*time.Second)
			if err != nil {
				return err
			}
			if !ok {
				return errors.New(`the "Number of questions" field was not found`)
			}
			return nil
		}},
		{"set question count" + bank, func(ctx context.Context) error {
			return runResilient(ctx, run, chromedp.Steps(
				// Deliberately left as chromedp.Click, not JS dispatch: the
				// following SendKeys needs real keyboard focus on this InstUI
				// NumberInput, which a JS .click() doesn't reliably give it.
				chromedp.Click(chromedp.CSS(questionCountSelector)),
				chromedp.SendKeys(chromedp.CSS(questionCountSelector), strconv.Itoa(draw.Count)),
			))
		}},
		{"save Item Bank group" + bank, func(ctx context.Context) error {
			ok, err := c.evaluateBool(ctx, run, clickDoneJS)
			if err != nil {
				return err
			}
			if !ok {
				return errors.New(`"Done" control not found`)
			}
			// Canvas saves in the background (up to about 4s). The editor must be
			// gone before anything else opens or cancels an editor: a Cancel
			// while the save is pending drops it.
			if err := runResilient(ctx, run, chromedp.Poll[chromedp.Void](editorClosedJS, chromedp.WithPollingTimeout(15*time.Second))); err != nil {
				return fmt.Errorf("Canvas did not accept the group settings (the editor stayed open): %w", err) //nolint:staticcheck // quotes the product name and the required message
			}
			return nil
		}},
		{"verify random group" + bank, func(ctx context.Context) error {
			return c.verifyGroup(ctx, run, idx, draw)
		}},
	}
}

// editBankGroup opens the editor of the group that draws from bankName. Groups
// are listed in the order they were added, so the group just added (position
// idx) is tried first; whichever group opens, the editor's "Source bank" input
// must hold the wanted name, otherwise the editor is cancelled without a change
// and the next group is tried, so no other bank's group is ever configured. (A group's "questions A through B"
// text cannot identify it: two banks can have the same question count.)
func (c ChromedpImporter) editBankGroup(ctx context.Context, run chromedpRun, idx int, bankName string) error { //nolint:gocritic // ChromedpImporter is passed by value throughout this file
	candidates := append([]int{idx}, rangeExcluding(idx+1, idx)...)
	for _, k := range candidates {
		ok, err := c.evaluateBool(ctx, run, clickGroupEditJS(k))
		if err != nil {
			return err
		}
		if !ok {
			return fmt.Errorf("the edit control of group %d was not found", k+1)
		}
		if err := runResilient(ctx, run, chromedp.Poll[chromedp.Void](editorOpenJS, chromedp.WithPollingTimeout(10*time.Second))); err != nil {
			return fmt.Errorf("wait for edit panel: %w", err)
		}
		matches, err := c.evaluatePollBool(ctx, run, sourceBankIsJS(bankName), 3*time.Second)
		if err != nil {
			return err
		}
		if matches {
			return nil
		}
		cancelled, err := c.evaluateBool(ctx, run, cancelEditorJS)
		if err != nil {
			return err
		}
		if !cancelled {
			return fmt.Errorf("group %d draws from another bank than %q and its editor has no Cancel button to close it", k+1, bankName)
		}
		if err := runResilient(ctx, run, chromedp.Poll[chromedp.Void](editorClosedJS, chromedp.WithPollingTimeout(10*time.Second))); err != nil {
			return fmt.Errorf("close the editor of another bank's group: %w", err)
		}
	}
	return fmt.Errorf("none of the %d group(s) in the quiz has %q as its Source bank", len(candidates), bankName)
}

// rangeExcluding returns 0..n-1 without skip.
func rangeExcluding(n, skip int) []int {
	var out []int
	for i := range n {
		if i != skip {
			out = append(out, i)
		}
	}
	return out
}

// confirmQuizPersisted re-navigates to the just-created quiz (a real
// Navigate, not Reload - a reload can be served from bfcache/client-side
// router state and so wouldn't disprove the optimistic-UI theory) and
// re-checks, from that fresh document, that the quiz has exactly the requested
// groups (their count, then each bank's name and number of random questions).
// It retries a few times since Canvas's autosave can lag slightly behind the UI
// action that triggered it.
func (c ChromedpImporter) confirmQuizPersisted(ctx context.Context, run chromedpRun, quizURL string, draws []QuizDraw) error { //nolint:gocritic // ChromedpImporter is passed by value throughout this file
	var lastErr error
	for range 3 {
		if err := runResilient(ctx, run, chromedp.Steps(
			chromedp.Sleep(preNavigateDelay),
			chromedp.Navigate(quizURL),
			chromedp.WaitReady(chromedp.CSS("body")),
		)); err != nil {
			lastErr = err
			continue
		}
		if err := runResilient(ctx, run, chromedp.Poll[chromedp.Void](groupCountIsJS(len(draws)), chromedp.WithPollingTimeout(20*time.Second))); err != nil {
			lastErr = fmt.Errorf("the quiz does not show exactly %d group(s): %w", len(draws), err)
			continue
		}
		states, err := c.readGroupStates(ctx, run, len(draws))
		if err != nil {
			lastErr = err
			continue
		}
		if lastErr = checkDraws(states, draws); lastErr == nil {
			return nil
		}
	}
	return fmt.Errorf("quiz was created but Canvas did not persist its Item Bank groups (re-navigated to %s): %w", quizURL, lastErr)
}
