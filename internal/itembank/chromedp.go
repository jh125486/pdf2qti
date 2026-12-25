package itembank

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/chromedp/chromedp"
	"github.com/chromedp/chromedp/kb"
	"github.com/chromedp/chromedp/remote"
)

// ChromedpImporter drives only documented Canvas UI actions. When BrowserURL
// is set on a request it attaches to an existing, already-authenticated
// Chrome debugging session (manual escape hatch); otherwise it launches
// headless Chrome against a persisted profile directory and logs in itself
// (see ensureSession) if that profile's session is stale or nonexistent.
type ChromedpImporter struct {
	run           chromedpRun
	findBank      func(context.Context, string) (bool, error)
	location      func(context.Context) (string, error)
	bankTitle     func(context.Context) (string, error)
	bankItemCount func(context.Context) (int, error)
	bankNameCount func(context.Context, string) (int, error)
	// countPollTimeout overrides how long pollBankItemCount waits for the
	// list count to match on each attempt (default 30s); tests shorten it so
	// a never-matching count does not take 3 x 30s.
	countPollTimeout time.Duration
	// pickerBoxWait and pickerFilterWait override how long selectPickerBank
	// waits for the picker's search box (default pickerBoxTimeout) and for the
	// filter to complete (default pickerFilterTimeout); tests shorten them for
	// cases that are expected to fail.
	pickerBoxWait     time.Duration
	pickerFilterWait  time.Duration
	renameBank        func(context.Context, string, string) error
	quizLocation      func(context.Context) (string, error)
	quizExists        func(context.Context, string) (bool, error)
	loginPageDetected func(context.Context) (bool, error)
	submitLogin       func(context.Context, string, string) error
	// evalBool overrides evaluateBool's default evaluateInto(js, &ok)
	// path. Production leaves this nil; tests set it because the mocked
	// `run` field never populates out-parameters passed to chromedp actions,
	// so any check that reads a boolean result must go through this hook to
	// be observable under test (same reasoning as quizExists/quizLocation).
	evalBool func(context.Context, string) (bool, error)
}

type chromedpRun func(context.Context, ...chromedp.Action[chromedp.Void]) error

const (
	buildQuizStep          = "build quiz"
	attachPackageStep      = "attach package"
	submitImportStep       = "submit import"
	waitImportCompleteStep = "wait for import completion"
)

// importButtonXPath matches the import dialog's "Import" submit button. It is
// shared between the WaitEnabled check and the click that follows it (via
// clickXPathJS) so both resolve to the exact same element — see the doc
// comment at its use site in Import().
// preNavigateDelay is the one remaining fixed settle delay before a fresh
// navigation away from a page that was just edited (confirmQuizPersisted and
// navigateBanksListTasks): Canvas exposes no saved/idle signal to poll for
// there, so the wait before leaving the page can't yet be condition-based.
const preNavigateDelay = 2 * time.Second

const importButtonXPath = `//*[@role='dialog']//button[contains(normalize-space(), 'Import')]`

// buttonOrLinkTags is the shared button/link tag set clickTextJS matches
// against at every plain "click the element with this text" site in this
// file (the top-level "Create Bank" button, a bank row in the Banks list,
// and the rename dialog's "Edit bank .../Save Changes" controls) — pulled
// out as a shared var instead of repeating the "button" string literal at
// each call site (goconst).
var buttonOrLinkTags = []string{"button", "a"}

// runResilient retries action a few times if it fails with a CDP error
// indicating the execution context was torn down mid-evaluate by a
// navigation the previous action triggered — a timing race, not a selector
// or logic bug, and a fixed pre-emptive sleep before the next action isn't
// reliably long enough. Any other error (including everything unit tests
// inject) returns immediately on the first attempt, so this is a no-op
// outside that one specific race.
func runResilient(ctx context.Context, run chromedpRun, action chromedp.Action[chromedp.Void]) error {
	var lastErr error
	for range 4 {
		lastErr = run(ctx, action)
		if lastErr == nil {
			return nil
		}
		if !isNavigationTeardown(lastErr) {
			return lastErr
		}
		time.Sleep(500 * time.Millisecond)
	}
	return lastErr
}

// isNavigationTeardown reports whether err is the CDP "the execution context
// this action was running in got torn down by a navigation mid-flight" error
// — runResilient's one specific retry target. Factored out so a call site
// that itself CAUSES a navigation (see its use in the "open quiz creator"
// step) can recognize this same error shape after runResilient's retries are
// exhausted and treat it as likely evidence the triggering action already
// succeeded, rather than a genuine failure.
func isNavigationTeardown(err error) bool {
	if err == nil {
		return false
	}
	msg := err.Error()
	return strings.Contains(msg, "context with specified id") || strings.Contains(msg, "navigated or closed")
}

// isTimeoutLike reports whether err is a plain timeout — chromedp's "context
// deadline exceeded" (an action outliving Import()'s outer workCancel
// budget) or "waiting for function failed: timeout" (a chromedp.Poll
// outliving its own WithPollingTimeout) — as opposed to a selector miss or
// other logic error. Both are symptoms of Canvas's UI/autosave lagging
// behind a backend action that actually already succeeded, the same race
// confirmQuizPersisted already guards against for the random-quiz-group
// path; unlike runResilient's CDP-execution-context-torn-down check, these
// never indicate the action should simply be retried unchanged; they mean
// Canvas should be re-checked from a fresh document instead.
func isTimeoutLike(err error) bool {
	if err == nil {
		return false
	}
	msg := err.Error()
	// "waiting for function failed" alone also prefixes chromedp.Poll errors
	// from a JavaScript exception or other evaluation failure inside the
	// predicate, not just a timeout — match the concrete timeout suffix so
	// those aren't mistaken for the same recoverable race.
	return strings.Contains(msg, "deadline exceeded") || strings.Contains(msg, "waiting for function failed: timeout")
}

// importTimeout scales Import()'s outer browser-context budget with the
// package's expected item count. Packages beyond 20 questions get extra
// headroom proportional to size so a large import doesn't hit the outer
// deadline before Canvas's own UI/autosave catches up.
//
// The 420s base accounts for the worst-case sum of every poll this file runs
// against the workCancel-bound browser context (not sessionCtx-bound retries
// like pollBankItemCount, which have their own independent budget — see its
// doc comment): the "Create Bank" button poll (up to 15s) + the post-create
// bank-visibility confirm poll (up to 60s — live-confirmed repeatedly
// insufficient at both 15s and 30s, see that poll's own doc comment) + the
// always-present import-success poll (60s) + the ExpectedBankName
// title-match poll (up to 30s) + renameBankUI's own edit-dialog-open poll
// (up to 15s) and post-rename reopen poll (up to 30s), which also run
// against this same budget when Canvas renamed the bank after its own
// package title and a rename-back is needed. That worst case (a brand-new
// bank, with ExpectedBankName set, that also needs renaming) sums to
// roughly 210s of pure poll time, plus ensureSession's own up-to-~23s
// cold-login cost (2 settle Sleeps + a 20s loginSucceededJS poll, all
// against this same budget) and ~3s of the file's various other settle
// Sleep()s between steps — call it ~235-255s. The id-based rename adds more
// non-search polls: the detail-route poll after the open-bank click (15s), the
// bank-row-listed poll in selectRenameTarget (15s), a row click (15s) and
// detail-route poll (15s) per tied row (two tied rows: 60s), and the id check
// on reopen (15s) - about 105s more, so ~340-360s in all. 420s leaves real
// headroom (~60-80s) above that worst case. The Banks-list searches add
// importSearchVisits more worst-case runs of bankSearchWorstCase each (the
// normal create-and-rename path: initial check, post-create check, rename old
// title, the return visit after the id check, and the post-rename reopen, plus
// one extra visit per tied row), so the budget is
// base + importSearchVisits*bankSearchWorstCase.
// importSearchVisits is how many searched Banks-list visits Import() budgets
// for: initial check, post-create check, the rename's old-title visit, one tied
// row opened by id (bankIndexByID visits one more list per extra tied row) and
// its return visit, and the post-rename reopen.
const importSearchVisits = 6

func importTimeout(expectedItemCount int) time.Duration {
	const base = 420*time.Second + importSearchVisits*bankSearchWorstCase
	if expectedItemCount <= 20 {
		return base
	}
	return base + time.Duration(expectedItemCount-20)*time.Second
}

// newBrowserContext creates a chromedp browser context. When browserURL is
// set it attaches to that existing debugging session (manual escape hatch,
// assumed already authenticated). Otherwise it launches headless Chrome
// against profileDir, a persisted profile directory: Canvas session cookies
// saved there by a prior successful login carry over, so most runs need no
// login at all.
func newBrowserContext(ctx context.Context, browserURL, profileDir string) (context.Context, context.CancelFunc, error) {
	var allocCtx context.Context
	var allocCancel context.CancelFunc
	if browserURL != "" {
		allocCtx, allocCancel = remote.NewAllocator(ctx, browserURL)
	} else {
		if strings.TrimSpace(profileDir) == "" {
			return nil, nil, fmt.Errorf("chrome profile directory is required for headless Canvas automation")
		}
		opts := append(append([]chromedp.ExecAllocatorOption{}, chromedp.DefaultExecAllocatorOptions[:]...),
			chromedp.UserDataDir(profileDir),
			chromedp.Flag("headless", "new"),
			// Headless Chrome's default viewport is small enough to trip
			// Canvas's responsive/mobile layout, which hides desktop
			// controls (e.g. "Create Bank") behind a collapsed menu the
			// desktop-oriented selectors in this file don't look for.
			chromedp.WindowSize(1440, 1024),
		)
		allocCtx, allocCancel = chromedp.NewExecAllocator(ctx, opts...)
	}
	browserCtx, browserCancel := chromedp.NewContext(allocCtx)
	return browserCtx, func() {
		browserCancel()
		allocCancel()
	}, nil
}

// ensureSession makes sure the browser is authenticated with Canvas before
// any UI automation runs. It navigates to base and, only if Canvas presents
// its login form (a stale or nonexistent headless-profile session), fills it
// from username/password and waits for the redirect back into the app. It is
// a no-op once the profile's session is valid, so most invocations pay only
// the cost of the initial navigate+check.
func (c ChromedpImporter) ensureSession(ctx context.Context, run chromedpRun, base, username, password string) error { //nolint:gocritic // ChromedpImporter is passed by value throughout this file
	if err := run(ctx, chromedp.Navigate(base), chromedp.WaitReady(chromedp.CSS("body")), chromedp.Sleep(time.Second)); err != nil {
		return fmt.Errorf("open Canvas: %w", err)
	}
	var loginPage bool
	var checkErr error
	if c.loginPageDetected != nil {
		loginPage, checkErr = c.loginPageDetected(ctx)
	} else {
		checkErr = run(ctx, evaluateInto(loginPageDetectedJS, &loginPage))
	}
	if checkErr != nil {
		return fmt.Errorf("check Canvas login state: %w", checkErr)
	}
	if !loginPage {
		return nil
	}
	if username == "" || password == "" {
		return fmt.Errorf("canvas session expired or missing; set CANVAS_USERNAME and CANVAS_PASSWORD to log in automatically")
	}
	if c.submitLogin != nil {
		return c.submitLogin(ctx, username, password)
	}
	if err := run(ctx,
		chromedp.WaitVisible(chromedp.CSS(usernameSelector)),
		chromedp.SendKeys(chromedp.CSS(usernameSelector), username),
		chromedp.SendKeys(chromedp.CSS(passwordSelector), password),
		chromedp.Click(chromedp.CSS(loginButtonSelector)),
	); err != nil {
		return fmt.Errorf("submit Canvas login: %w", err)
	}
	// Submitting triggers a real navigation (often through an SSO redirect
	// chain); evaluating JS in the same instant the execution context is
	// torn down for that navigation intermittently fails with a CDP "target
	// navigated or closed" error. runResilient retries exactly that error, and
	// the poll itself only succeeds once the new document no longer shows the
	// login form, so no fixed settle delay is needed.
	if err := runResilient(ctx, run, chromedp.Poll[chromedp.Void](loginSucceededJS(canvasOrigin(base)), chromedp.WithPollingTimeout(20*time.Second))); err != nil {
		return fmt.Errorf("log in to Canvas (check CANVAS_USERNAME / CANVAS_PASSWORD): %w", err)
	}
	return nil
}

// Import drives Canvas's browser UI to create or append to req's Item Bank
// and upload req.Package into it, recovering from a UI/CDP timeout by
// re-checking Canvas for actual content before failing (see
// docs/item-bank-import-flake.md) rather than always erroring out.
func (c ChromedpImporter) Import(ctx context.Context, req *Request) (Result, error) { //nolint:gocyclo,gocritic // browser UI state machine; ChromedpImporter passed by value throughout this file
	if req == nil {
		return Result{}, fmt.Errorf("item bank import request is required")
	}
	// Names are matched against the list's rendered text, which collapses
	// whitespace: trim BankName (rejecting runs a row could never match) and
	// collapse ExpectedBankName (the package title) the same way as the title
	// read back from the page.
	normalized := *req
	req = &normalized
	var nameErr error
	if req.BankName, nameErr = NormalizeBankName(req.BankName); nameErr != nil {
		return Result{}, nameErr
	}
	req.ExpectedBankName = strings.TrimSpace(req.ExpectedBankName)
	base, err := url.Parse(req.BaseURL)
	if err != nil || base.Scheme == "" || base.Host == "" {
		return Result{}, fmt.Errorf("invalid Canvas base URL %q", req.BaseURL)
	}
	browser, cancel, err := newBrowserContext(ctx, req.BrowserURL, req.ChromeProfileDir)
	if err != nil {
		return Result{}, err
	}
	defer cancel()
	// sessionCtx retains the browser tab's own context, with no deadline
	// beyond the tab's lifetime, so timeout-recovery helpers below can derive
	// their own fresh bounded context instead of reusing browser's — which,
	// when the failure being recovered from is workCancel's own deadline
	// expiring, is already a dead context that can't navigate or evaluate
	// anything.
	sessionCtx := browser
	browser, workCancel := context.WithTimeout(browser, importTimeout(req.ExpectedItemCount))
	defer workCancel()
	run := c.run
	if run == nil {
		run = chromedp.Do
	}
	if req.BrowserURL == "" {
		if err := c.ensureSession(browser, run, req.BaseURL, req.Username, req.Password); err != nil {
			return Result{}, err
		}
	}
	base.Path = "/courses/" + url.PathEscape(req.CourseID) + "/banks"
	base.RawQuery = ""

	// The Banks list is paginated (50 banks per page (page size 50), sorted by name),
	// so the bank may not be on the first page the navigation renders. Filter
	// the list through the page's search box right after navigating, in the
	// same run call, so every list read below (existence check, baseline
	// count, open-bank click) sees the bank wherever it would have paginated
	// to. The search appends to the navigation's run call, rather than
	// being its own call, to keep Import()'s run-call sequence unchanged.
	if err := run(browser, chromedp.Navigate(base.String()), chromedp.WaitReady(chromedp.CSS("body")), bankSearchTasks(req.BankName)); err != nil {
		return Result{}, fmt.Errorf("open Item Banks: %w", err)
	}
	name := jsString(req.BankName)
	var found bool
	var findErr error
	if c.findBank != nil {
		found, findErr = c.findBank(browser, name)
	} else {
		// Live-confirmed (Copilot review, PR #77): this initial existence
		// check hits the exact same "React bank list hasn't rendered yet"
		// race as the post-create visibility check below and every other
		// read of this list in the file. A one-shot Evaluate here could
		// misreport an EXISTING bank as absent right after a fresh
		// navigate/login, sending Import() down the create-bank path and
		// creating a duplicate — the poll-based checks elsewhere in this
		// function exist precisely to prevent that class of false negative.
		found, findErr = c.evaluatePollBool(browser, run, bankExistsJS(name), 15*time.Second)
	}
	if findErr != nil {
		return Result{}, fmt.Errorf("find Item Bank: %w", findErr)
	}
	if c.findBank == nil {
		// Judge existence only from a searched list that looks settled, and
		// re-read it AFTER settling: an exact-name row can arrive after the
		// existence poll above gave up, and the existing-bank policy below must
		// see the current result, or a bank would be created twice (even with
		// --on-existing=fail). With 50+ matches the exact-name bank can also
		// sit on a page that is never shown, hence the failure when the list
		// never settles.
		poll := func(ctx context.Context, js string, d time.Duration) (bool, error) {
			return c.evaluatePollBool(ctx, run, js, d)
		}
		if err := awaitSearchSettled(browser, poll, req.BankName); err != nil {
			return Result{}, fmt.Errorf("find Item Bank: %w", err)
		}
		if nowFound, err := c.evaluateBool(browser, run, bankExistsNowJS(name)); err != nil {
			return Result{}, fmt.Errorf("find Item Bank: %w", err)
		} else if nowFound {
			found = true
		}
	}
	if found && req.OnExisting == ExistingFail {
		return Result{}, fmt.Errorf("item bank %q already exists (use --on-existing=append)", req.BankName)
	}
	if found {
		// Identically named banks cannot be told apart by name: the row
		// helpers would import into whichever is first in the DOM.
		if err := c.ensureUniqueBank(browser, run, req.BankName); err != nil {
			return Result{}, fmt.Errorf("find Item Bank: %w", err)
		}
	}
	if !found {
		// Live-confirmed (headless E2E against a real course): the Banks
		// page's React content, including the top-level "Create Bank"
		// button, can still be hydrating after WaitReady("body") and the 1s
		// settle above — especially on a cold profile that just logged in
		// via ensureSession, with no prior render on this page to warm up.
		// A one-shot click here previously raced that render and missed
		// with no retry, which is exactly the "dialog never opens" headless
		// flake docs/item-bank-import-flake.md couldn't explain. Poll for
		// up to 15s instead of clicking once.
		opened, err := c.evaluatePollBool(browser, run, clickTextJS(buttonOrLinkTags, "Create Bank", false), 15*time.Second)
		if err != nil {
			return Result{}, fmt.Errorf("open create bank dialog: %w", err)
		}
		if !opened {
			return Result{}, fmt.Errorf(`open create bank dialog: "Create Bank" button not found`)
		}
		if err := run(browser, chromedp.WaitVisible(chromedp.CSS("[role=dialog] input"))); err != nil {
			return Result{}, fmt.Errorf("wait for bank-name field: %w", err)
		}
		if err := run(browser, chromedp.SendKeys(chromedp.CSS("[role=dialog] input"), req.BankName)); err != nil {
			return Result{}, fmt.Errorf("fill bank name: %w", err)
		}
		// The wait above resolves to "[role=dialog] input" (the bank-NAME text
		// field, first in document order), not this checkbox — wait
		// specifically for the checkbox itself before clicking it so the click
		// target always matches an element this step actually confirmed is
		// visible first.
		if err := run(browser, chromedp.WaitVisible(chromedp.CSS(shareWithCourseCheckboxSelector))); err != nil {
			return Result{}, fmt.Errorf("wait for share-with-course checkbox: %w", err)
		}
		// Live-confirmed root cause (docs/item-bank-import-flake.md): a
		// hit-test chromedp.Click here silently fails to flip this InstUI
		// checkbox's checked state (no chromedp error, box never checks). The
		// bank is still created (201) but unshared/private to the course, so
		// it never appears in this course's bank list — every downstream step
		// (findBank, opening the bank, the import dialog) then searches for a
		// bank invisible to it and hangs. Dispatch a direct JS .click() instead
		// (same fix as clickEditBankGroupJS). checkCheckboxJS (unlike
		// clickJS/clickSelectorJS) only clicks when the box isn't already
		// checked and returns its final .checked value, not just whether an
		// element was found — a plain JS .click() toggles state, so reusing
		// clickSelectorJS here could silently *uncheck* a box Canvas already
		// defaulted to checked while still reporting a clean "found" success.
		// Check that returned .checked value via evaluateBool instead of
		// discarding it — a miss here is exactly the failure class this whole
		// fix exists to catch, so it must not go silent again at this call
		// site.
		checked, err := c.evaluateBool(browser, run, checkCheckboxJS(shareWithCourseCheckboxSelector))
		if err != nil {
			return Result{}, fmt.Errorf("share bank with course: %w", err)
		}
		if !checked {
			return Result{}, fmt.Errorf(`share bank with course: "Share with course" checkbox not found or not checked`)
		}
		// WaitEnabled, not just WaitVisible (Copilot review, PR #77): a JS
		// .click() on a disabled button is a no-op, same reasoning as the
		// Import-button and "Add this bank to quiz" button waits elsewhere in
		// this file — Canvas can render this submit button before enabling it
		// (e.g. while still validating the name/checkbox), so a click right
		// after WaitVisible alone could silently fire on a still-disabled
		// button, reporting success while never actually submitting.
		if err := run(browser, chromedp.WaitEnabled(chromedp.CSS(createBankSubmitSelector))); err != nil {
			return Result{}, fmt.Errorf("wait for create bank submit button: %w", err)
		}
		submitted, err := c.evaluateBool(browser, run, clickSelectorJS(createBankSubmitSelector))
		if err != nil {
			return Result{}, fmt.Errorf("submit create bank: %w", err)
		}
		if !submitted {
			return Result{}, fmt.Errorf("submit create bank: submit button not found")
		}
		// The dialog closing is the signal that the create request was accepted;
		// navigating away before then could abort it.
		if err := run(browser, chromedp.Poll[chromedp.Void](dialogClosedJS, chromedp.WithPollingTimeout(15*time.Second))); err != nil {
			return Result{}, fmt.Errorf("submit create bank: %w", err)
		}
		// Search again after the fresh navigation (which discards the earlier
		// filter): the new bank can sort onto a later list page, so the
		// visibility check below must read the search results, not page 1.
		if err := run(browser, chromedp.Navigate(base.String()), chromedp.WaitReady(chromedp.CSS("body")), bankSearchTasks(req.BankName)); err != nil {
			return Result{}, fmt.Errorf("return to Item Banks: %w", err)
		}
		// Verify the bank actually exists in the course's bank list before
		// proceeding — the class of bug above (a click that plain didn't
		// happen) would otherwise silently carry on into the 240s+
		// timeout/retry cascade the rest of Import() uses for a different,
		// unrelated race (UI/autosave lag). Fail fast here instead with a
		// clear, specific error. Polled (not a one-shot evaluate): body-ready
		// doesn't mean the React bank list has actually finished rendering
		// yet, so a bare one-shot check can report "not found" on a run that
		// actually succeeded. Live-confirmed repeatedly: 15s, then 30s, both
		// proved occasionally too tight for this same course-Banks-list read
		// — reproduced a fourth time at 30s with the machine otherwise
		// healthy (722MB free, no resource contention), and with
		// evaluatePollBoolViaRun's ctx.Err() disambiguation (see its own doc
		// comment) confirming this was a genuine "polled and never found it"
		// result, not this function's own outer budget expiring — so the
		// render latency itself, not a resource-contention artifact, is the
		// real cause. Likely compounded by this sandbox course accumulating
		// many stray test banks over repeated runs (see
		// docs/item-bank-import-flake.md's "Stray test banks" note) — a
		// longer list plausibly renders more slowly. Bumped to 60s; the
		// underlying render-latency variance itself is not fully understood
		// and deserves verification against a fresh/different course (see
		// that same doc's customer-reliability follow-up).
		confirmed, confirmErr := c.evaluatePollBool(browser, run, bankExistsJS(name), 60*time.Second)
		if confirmErr != nil {
			return Result{}, fmt.Errorf("verify created Item Bank is visible: %w", confirmErr)
		}
		if !confirmed {
			// Deliberately not pinned to a single cause: any of the create-bank
			// clicks above (dialog open, checkbox, submit) could have silently
			// missed, or Canvas's own render could still be lagging despite the
			// poll. The "Create Bank" step already committed server-side by
			// this point, so a stray, unshared Item Bank may now exist in
			// Canvas and need manual cleanup (same concern noted near
			// recoverStuckImport's doc comment for the timeout-recovery path).
			return Result{}, fmt.Errorf("created Item Bank %q was not found in the course bank list afterward (the bank may not have been created, or a click earlier in the create-bank sequence may have silently missed; a stray, unshared Item Bank may now exist in Canvas and need manual cleanup)", req.BankName)
		}
		// Refuse a duplicate of the name before any row is clicked: the
		// open-bank click below takes the first matching row.
		if err := c.ensureUniqueBank(browser, run, req.BankName); err != nil {
			return Result{}, fmt.Errorf("created Item Bank %q: %w", req.BankName, err)
		}
	}
	// Recorded before the import dialog opens so a later timeout-recovery
	// check (recoverStuckImport) can require the bank's item count to have
	// actually grown, not just be non-zero - an ExistingAppend import onto a
	// bank that already had content would otherwise satisfy a bare "count >
	// 0" check even when this run's own upload never completed. A bank this
	// call just created (found == false) is definitionally empty, no read
	// needed. For an existing bank the read is best-effort: -1 means unknown,
	// and callers below must treat that as "can't confirm", not silently
	// fall back to 0 - a false 0 baseline reintroduces exactly the bug this
	// baseline exists to prevent.
	//
	// Read from the Item Banks LIST row, before opening the bank: the bank
	// detail page paginates its question cards at 50 per page, so counting
	// rendered cards there undercounts any bank with more than 50 questions
	// (see bankListQuestionCountJS). The list page is still the loaded
	// document at this point.
	baselineItemCount := 0
	if found {
		baselineItemCount = -1
		// A few bounded attempts: the count cell can still be hydrating on
		// the first read, and a false "unknown" aborts the whole import below.
		for attempt := range 3 {
			if attempt > 0 {
				if err := runResilient(browser, run, waitBankRowReady(req.BankName, "", recoverReadInterval)); err != nil && !isTimeoutLike(err) {
					break
				}
			}
			if n, ok := c.stableBankItemCount(browser, run, req.BankName, ""); ok {
				baselineItemCount = n
				break
			}
		}
	}
	// An unknown baseline on an existing bank can't be told apart from 0
	// when computing the append target below (baseline + package count), so
	// a false 0 would let a bad expected-total check pass or fail
	// incorrectly. Abort before mutating anything rather than uploading a
	// package this run can't verify.
	if found && baselineItemCount < 0 && req.ExpectedItemCount > 0 {
		return Result{}, fmt.Errorf("could not read existing Item Bank %q's baseline question count; refusing to import without a way to verify the result", req.BankName)
	}
	// Exact match, not substring: bankExistsJS (the existence check and
	// post-create verify just above) already matches req.BankName exactly, so
	// this open-bank click must too. A substring match here previously let a
	// course containing both "Chapter 1" and "Chapter 11" silently open
	// whichever one happened to render first in the DOM when targeting
	// "Chapter 1" - the exact checks above correctly confirm "Chapter 1"
	// exists, but a substring click could then import into "Chapter 11"
	// instead, reporting success while silently writing to the wrong bank.
	// Polled, not one-shot: the list may re-render (e.g. the search results
	// replacing the first page) between the checks above and this click, and
	// clickBankRowJS only clicks, and so stops the poll, once the row exists.
	opened, err := c.evaluatePollBool(browser, run, clickBankRowJS(req.BankName, ""), 15*time.Second)
	if err != nil {
		return Result{}, fmt.Errorf("open Item Bank %q: %w", req.BankName, err)
	}
	if !opened {
		return Result{}, fmt.Errorf("open Item Bank %q: bank not found in list", req.BankName)
	}
	// The detail route is awaited together with the actions button: right after
	// the click the page can still be the list, which has no bank id.
	if err := run(browser,
		chromedp.Poll[chromedp.Void](bankDetailRouteJS, chromedp.WithPollingTimeout(15*time.Second)),
		chromedp.WaitVisible(chromedp.CSS(`button[data-popover-trigger="true"]`)),
	); err != nil {
		return Result{}, fmt.Errorf("wait for Item Bank actions: %w", err)
	}
	// The bank the import is filling, by id, before anything is uploaded: the
	// rename and any timeout recovery must act on this bank, not on another
	// one that happens to carry the same title.
	importLocation, locErr := c.readLocation(browser, run)
	if locErr != nil {
		return Result{}, fmt.Errorf("read Item Bank URL: %w", locErr)
	}
	importBankID := bankIDFromURL(importLocation)
	triggerClicked, err := c.evaluateBool(browser, run, clickSelectorJS(`button[data-popover-trigger="true"]`))
	if err != nil {
		return Result{}, fmt.Errorf("open import actions: %w", err)
	}
	if !triggerClicked {
		return Result{}, fmt.Errorf("open import actions: popover trigger button not found")
	}
	// Nothing settled between opening the popover and clicking its menu item
	// before — the menu is InstUI-animated in, so wait for it to actually
	// render before trying to click inside it.
	if err := run(browser, chromedp.WaitVisible(chromedp.CSS(`[role="menuitem"]`))); err != nil {
		return Result{}, fmt.Errorf("wait for import menu: %w", err)
	}
	menuItemClicked, err := c.evaluateBool(browser, run, clickSelectorJS(`[role="menuitem"]`))
	if err != nil {
		return Result{}, fmt.Errorf("open import dialog: %w", err)
	}
	if !menuItemClicked {
		return Result{}, fmt.Errorf("open import dialog: menu item not found")
	}
	var stage string
	var stageErr error
	if err := run(browser, chromedp.SetUploadFiles(chromedp.CSS("input[type=file]"), []string{req.Package})); err != nil {
		stage, stageErr = attachPackageStep, err
	}
	if stageErr == nil {
		// WaitEnabled still uses a real hit-test-free chromedp check (it only
		// polls a DOM property, never clicks); only the click itself switches
		// to JS dispatch, for the same InstUI hit-test-miss reason as the
		// create-bank checkbox above. The click targets the exact same node
		// the WaitEnabled XPath waited on (via clickXPathJS), rather than a
		// separately-derived CSS+text match — a dialog with more than one
		// Import-containing button (e.g. one that later reads "Importing…")
		// could otherwise let the wait and the click resolve to different
		// elements.
		if err := run(browser, chromedp.WaitEnabled(chromedp.Search(importButtonXPath))); err != nil {
			stage, stageErr = submitImportStep, err
		}
		if stageErr == nil {
			clicked, err := c.evaluateBool(browser, run, clickXPathJS(importButtonXPath))
			if err != nil {
				stage, stageErr = submitImportStep, err
			} else if !clicked {
				stage, stageErr = submitImportStep, fmt.Errorf("import button not found")
			}
		}
	}
	if stageErr == nil {
		if err := run(browser, chromedp.Poll[chromedp.Void](`document.body.innerText.includes('has imported successfully!')`, chromedp.WithPollingTimeout(60*time.Second))); err != nil {
			stage, stageErr = waitImportCompleteStep, err
		}
	}
	if stageErr != nil {
		// A plain timeout here (as opposed to a selector/logic error) can mean
		// the upload/import already completed server-side and Canvas's own UI
		// just hasn't caught up — the same race confirmQuizPersisted already
		// guards against on the random-quiz-group path, just upstream of it on
		// this plain bank-import path. Re-navigate fresh and check for actual
		// content before giving up: recovering here also avoids leaving behind
		// the stray, empty Item Bank a bare error would (the "Create Bank" step
		// above already committed server-side by this point).
		if !isTimeoutLike(stageErr) || !c.recoverStuckImport(sessionCtx, run, base.String(), req.BankName, req.ExpectedBankName, baselineItemCount, importBankID) {
			return Result{}, fmt.Errorf("%s: %w", stage, stageErr)
		}
		// The recovered failure can be workCancel's own deadline expiring, in
		// which case browser is now a dead context — every remaining step
		// below must run against a fresh bounded child of sessionCtx instead.
		workCancel()
		browser, workCancel = context.WithTimeout(sessionCtx, importTimeout(req.ExpectedItemCount))
		defer workCancel()
	}
	bankTitle := req.BankName
	if req.ExpectedBankName != "" {
		var titleErr error
		if c.bankTitle != nil {
			bankTitle, titleErr = c.bankTitle(browser)
		} else {
			titleErr = run(browser,
				chromedp.Poll[chromedp.Void](bankTitleMatchesJS(req.ExpectedBankName), chromedp.WithPollingTimeout(30*time.Second)),
				evaluateInto(bankTitleJS, &bankTitle),
			)
		}
		if titleErr != nil {
			return Result{}, fmt.Errorf("read Item Bank title: %w", titleErr)
		}
		// Keep the title exactly as the page renders it (only trimmed): it is
		// what the list's rows and edit controls carry, so it is what the
		// rename addresses. Folding is for comparison only.
		bankTitle = strings.TrimSpace(bankTitle)
		if bankTitle == "" {
			return Result{}, fmt.Errorf("imported Item Bank title is empty")
		}
		if collapseSpace(bankTitle) != collapseSpace(req.ExpectedBankName) {
			return Result{}, fmt.Errorf("imported Item Bank title = %q, want %q", bankTitle, req.ExpectedBankName)
		}
		// Canvas names a New Quizzes Item Bank after the imported QTI
		// package's assessment title, discarding req.BankName even when
		// importing into an existing, correctly-named bank. Rename it back
		// to what was requested so --bank-name is actually honored.
		if req.BankName != "" && bankTitle != req.BankName {
			// The importer is on its own bank's detail page here: remember its
			// id so a duplicate title (another bank already named like the
			// package) can be told apart from this bank by id.
			bankURL, urlErr := c.readLocation(browser, run)
			if urlErr != nil {
				return Result{}, fmt.Errorf("read Item Bank URL: %w", urlErr)
			}
			renameID := importBankID
			if renameID == "" {
				renameID = bankIDFromURL(bankURL)
			}
			var renameErr error
			if c.renameBank != nil {
				renameErr = c.renameBank(browser, bankTitle, req.BankName)
			} else {
				renameErr = renameBankUI(browser, run, c.evalBool, base.String(), bankTitle, req.BankName, renameID)
			}
			if renameErr != nil {
				if errors.Is(renameErr, errRenameUnverified) {
					// The new title was already saved: do not claim the old one.
					return Result{}, fmt.Errorf("the import succeeded: the questions are in Item Bank %q (%s); a rename from %q to %q was saved but could not be verified as applying to this bank (another bank with the same title may have been the one edited), so check the titles of both banks in Canvas (%w)", bankIDFromURL(bankURL), bankURL, bankTitle, req.BankName, renameErr)
				}
				if errors.Is(renameErr, errRenameOutcomeUnknown) {
					// Neither "renamed" nor "not renamed" may be claimed.
					return Result{}, fmt.Errorf("the import succeeded: the questions are in Item Bank %q (%s); the rename from %q to %q was attempted but its outcome is unknown, so check the bank's title in Canvas (%w)", bankIDFromURL(bankURL), bankURL, bankTitle, req.BankName, renameErr)
				}
				if errors.Is(renameErr, errAmbiguousBank) || errors.Is(renameErr, errImportedBankNotListed) {
					return Result{}, fmt.Errorf("the import succeeded: the questions are in Item Bank %q (%s), which is still titled %q; it was not renamed to %q because it could not be identified among the banks with that title (%w); nothing was edited", bankIDFromURL(bankURL), bankURL, bankTitle, req.BankName, renameErr)
				}
				return Result{}, fmt.Errorf("rename Item Bank %q to %q: %w", bankTitle, req.BankName, renameErr)
			}
			bankTitle = req.BankName
		}
	}
	itemCount := 0
	if req.ExpectedItemCount > 0 {
		// req.ExpectedItemCount is the package's own item count. For a fresh
		// bank (baselineItemCount == 0) that's also the bank's expected final
		// total, but ExistingAppend imports onto a bank that already had
		// content — the bank's rendered total after import is the pre-import
		// baseline plus the package count, not the package count alone. A
		// negative (unknown) baseline can't reach here: the guard above
		// already aborted before upload rather than let this compute the
		// wrong target.
		expectedTotal := req.ExpectedItemCount
		if baselineItemCount > 0 {
			expectedTotal += baselineItemCount
		}
		var countErr error
		if c.bankItemCount != nil {
			itemCount, countErr = c.bankItemCount(browser)
		} else {
			itemCount, countErr = c.pollBankItemCount(sessionCtx, run, base.String(), req.BankName, expectedTotal)
			// Copilot review (PR #77): pollBankItemCount runs against
			// sessionCtx (no deadline of its own) precisely so its own up-to-3
			// retries — up to 180s worst case — aren't bound by browser's
			// outer deadline. But every step AFTER this one (the location
			// read below) still uses that same original browser value, which
			// can have expired while pollBankItemCount was busy on its own
			// budget. Rebind to a fresh child of sessionCtx so the location
			// read isn't silently run against an already-dead context.
			//
			// Live-confirmed: explicitly calling the OLD workCancel() here
			// first (mirroring the stuck-import recovery path above, which
			// only ever reaches its own rebind after browser's deadline has
			// already fired or is being abandoned) tore down the live
			// chromedp session outright — not just a Go-level context
			// cancellation, but something that made the browser tab itself
			// stop responding to the very next action, surfacing as "context
			// canceled" on the location read moments later. Unlike the
			// recovery path, browser is still very much alive and in active
			// use here, so don't cancel it early — just let it expire on its
			// own schedule via its already-deferred cancel once the function
			// returns; briefly holding two live timeout contexts is harmless.
			browser, workCancel = context.WithTimeout(sessionCtx, importTimeout(req.ExpectedItemCount))
			defer workCancel()
		}
		if countErr != nil {
			return Result{}, fmt.Errorf("read imported Item Bank question count: %w", countErr)
		}
		if itemCount != expectedTotal {
			return Result{}, fmt.Errorf("imported Item Bank question count = %d, want %d", itemCount, expectedTotal)
		}
	}
	location, locationErr := c.readLocation(browser, run)
	if locationErr != nil {
		return Result{}, fmt.Errorf("read Item Bank URL: %w", locationErr)
	}
	return Result{BankURL: location, BankID: bankIDFromURL(location), BankName: bankTitle, QuestionCount: itemCount}, nil
}

// countPollWait is how long pollBankItemCount waits per attempt for the list
// count to match.
func (c ChromedpImporter) countPollWait() time.Duration { //nolint:gocritic // ChromedpImporter is passed by value throughout this file
	if c.countPollTimeout > 0 {
		return c.countPollTimeout
	}
	return 30 * time.Second
}

// readLocation returns the browser's current URL (the location hook in tests).
func (c ChromedpImporter) readLocation(ctx context.Context, run chromedpRun) (string, error) { //nolint:gocritic // ChromedpImporter is passed by value throughout this file
	if c.location != nil {
		return c.location(ctx)
	}
	var location string
	err := run(ctx, capture(chromedp.Location(), &location))
	return location, err
}

// PreflightRandomQuiz checks that the derived quiz title is available before
// Item Bank import mutates Canvas.
func (c ChromedpImporter) PreflightRandomQuiz(ctx context.Context, req *QuizRequest) error { //nolint:gocritic // ChromedpImporter is passed by value throughout this file
	if err := validateQuizRequest(req, false); err != nil {
		return err
	}
	base, err := canvasURL(req.BaseURL, req.CourseID, "/quizzes")
	if err != nil {
		return err
	}
	browser, cancel, err := newBrowserContext(ctx, req.BrowserURL, req.ChromeProfileDir)
	if err != nil {
		return err
	}
	defer cancel()
	browser, workCancel := context.WithTimeout(browser, 90*time.Second)
	defer workCancel()
	run := c.run
	if run == nil {
		run = chromedp.Do
	}
	if req.BrowserURL == "" {
		if err := c.ensureSession(browser, run, req.BaseURL, req.Username, req.Password); err != nil {
			return err
		}
	}
	if err := run(browser, chromedp.Navigate(base), chromedp.WaitReady(chromedp.CSS("body")), chromedp.Sleep(time.Second)); err != nil {
		return fmt.Errorf("open Quizzes: %w", err)
	}
	return c.checkQuizCollision(browser, run, QuizTitle(req.BankName))
}

// CreateRandomQuiz drives Canvas's New Quizzes builder. Canvas does not expose
// creation of Item Bank-backed quiz groups through its public API, so this
// intentionally uses only visible UI controls in an authenticated browser.
func (c ChromedpImporter) CreateRandomQuiz(ctx context.Context, req *QuizRequest) (QuizResult, error) { //nolint:gocyclo,gocritic // browser UI state machine; ChromedpImporter passed by value throughout this file
	if err := validateQuizRequest(req, true); err != nil {
		return QuizResult{}, err
	}
	base, err := canvasURL(req.BaseURL, req.CourseID, "/quizzes")
	if err != nil {
		return QuizResult{}, err
	}
	browser, cancel, err := newBrowserContext(ctx, req.BrowserURL, req.ChromeProfileDir)
	if err != nil {
		return QuizResult{}, err
	}
	defer cancel()
	// 180s was too tight once persistence confirmation (re-navigate + two
	// polls, up to 3 attempts) was added after the in-page checks below.
	//
	// Re-checked against this diff's inner poll budgets (all run against this
	// same budget-bound browser context, ensureSession included — it costs up
	// to ~23s on a cold login: 2 settle Sleeps + a 20s loginSucceededJS poll):
	// ensureSession (~23s) + "wait for quiz setup" (10s) + "wait for Item Bank
	// action" (30s) + "select Item Bank"'s poll (15s) + "wait for bank group
	// to appear" (30s) + "verify random group" (10s) = ~118s of steady-state
	// poll time, plus confirmQuizPersisted's worst case of 3 retry attempts at
	// two ~2s settles + a 20s bankGroupPresent poll + a 10s randomGroup poll
	// each (~34s/attempt, ~102s for 3), plus this function's own handful of
	// 1-2s settle Sleep()s between steps (~7s) — roughly 118+102+7 ~= 227s
	// worst case. 300s leaves real headroom (~70s) above that; the previous
	// 240s left only ~13s once ensureSession and the corrected
	// confirmQuizPersisted math are actually counted.
	//
	// The picker selection (selectPickerBank) replaces the old 15s poll with
	// at most ~83s (10s search box, 3 typing attempts of 5s+6s, 10s for the
	// typed value, 30s for the filter to complete; typically 2-3s), so the
	// 227s worst case above becomes ~295s and the budget stays 360s.
	browser, workCancel := context.WithTimeout(browser, 360*time.Second)
	defer workCancel()
	run := c.run
	if run == nil {
		run = chromedp.Do
	}
	if req.BrowserURL == "" {
		if err := c.ensureSession(browser, run, req.BaseURL, req.Username, req.Password); err != nil {
			return QuizResult{}, err
		}
	}

	quizTitle := QuizTitle(req.BankName)
	if err := run(browser, chromedp.Navigate(base), chromedp.WaitReady(chromedp.CSS("body")), chromedp.Sleep(time.Second)); err != nil {
		return QuizResult{}, fmt.Errorf("open Quizzes: %w", err)
	}
	if err := c.checkQuizCollision(browser, run, quizTitle); err != nil {
		return QuizResult{}, err
	}
	steps := []struct {
		label string
		do    func(context.Context) error
	}{
		// The visible "+" is a separate icon, not part of the button's
		// textContent (recorded live: the actual text is "Quiz/Survey"). Routes
		// through evaluateBool (rather than a bare chromedp.Evaluate(..., nil))
		// so a click that silently misses errors out here instead of running
		// on into steps that assume the quiz builder actually opened.
		{"open quiz creator", func(ctx context.Context) error {
			ok, err := c.evaluateBool(ctx, run, clickTextInsensitiveJS("Quiz/Survey"))
			if err != nil {
				return err
			}
			if !ok {
				return fmt.Errorf(`"Quiz/Survey" control not found`)
			}
			return nil
		}},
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
		// expected and not an error — but "radio clicked, no submit button
		// found" (clicked_no_submit) leaves the dialog in a half-interacted
		// state and must be a clear error here, not silently tolerated the
		// same way "no dialog" is (see interpretEngineChoiceResult's doc
		// comment for why: the failure mode this whole diff exists to
		// eliminate elsewhere — a silently missed click letting execution
		// fall into an unbounded downstream wait — was still possible here
		// otherwise).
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
			return runResilient(ctx, run, chromedp.SetValue(chromedp.CSS(quizTitleSelector), quizTitle))
		}},
		{buildQuizStep, func(ctx context.Context) error {
			ok, err := c.evaluateBool(ctx, run, clickTextInsensitiveJS("Build"))
			if err != nil {
				return err
			}
			if !ok {
				return fmt.Errorf(`"Build" control not found`)
			}
			return nil
		}},
		// Same navigation race as above: "Build" navigates to the quiz's
		// build page, and the next step's poll is the settle condition.
		{"wait for Item Bank action", func(ctx context.Context) error {
			return runResilient(ctx, run, chromedp.Poll[chromedp.Void](addFromBankReadyJS, chromedp.WithPollingTimeout(30*time.Second)))
		}},
		{"open Item Bank picker", func(ctx context.Context) error {
			ok, err := c.evaluateBool(ctx, run, clickTextInsensitiveJS("Add from item bank"))
			if err != nil {
				return err
			}
			if !ok {
				return fmt.Errorf(`"Add from item bank" control not found`)
			}
			return nil
		}},
		{"select Item Bank", func(ctx context.Context) error {
			// Wait for the picker dialog itself to render before searching it
			// for the bank entry — nothing previously waited between opening
			// the picker and clicking inside it.
			if err := runResilient(ctx, run, chromedp.WaitVisible(chromedp.CSS(pickerDialogSelector))); err != nil {
				return err
			}
			// The picker lists banks 50 per page, so the bank is found by
			// searching, never by reading only what rendered first; see
			// selectPickerBank.
			return c.selectPickerBank(ctx, run, strings.TrimSpace(req.BankName))
		}},
		// Mirrors the Import-button pattern above: wait for the button to
		// actually become enabled before clicking it, and click the exact same
		// node the wait matched (via clickXPathJS on textXPathInsensitive's
		// XPath) rather than a separately-derived JS matcher, for the same
		// reason as the Import-button fix in Import(). A CDP click on a
		// disabled button reports success but adds nothing — this is one of
		// the root causes of quizzes being created with zero content.
		{"add Item Bank to quiz", func(ctx context.Context) error {
			// WaitEnabled still uses a real hit-test-free chromedp check (it
			// only polls a DOM property, never clicks); only the click itself
			// switches to JS dispatch, for the same InstUI hit-test-miss
			// reason as the create-bank checkbox in Import().
			addBankXPath := textXPathInsensitive("Add this bank to quiz")
			if err := runResilient(ctx, run, chromedp.WaitEnabled(chromedp.Search(addBankXPath))); err != nil {
				return err
			}
			ok, err := c.evaluateBool(ctx, run, clickXPathJS(addBankXPath))
			if err != nil {
				return err
			}
			if !ok {
				return fmt.Errorf(`"Add this bank to quiz" button not found`)
			}
			return nil
		}},
		// The bank group's edit control doesn't render until the panel
		// finishes settling after the bank is added; the next step polls for
		// exactly that control.
		{"wait for bank group to appear", func(ctx context.Context) error {
			return runResilient(ctx, run, chromedp.Poll[chromedp.Void](bankGroupPresentJS, chromedp.WithPollingTimeout(30*time.Second)))
		}},
		{"edit Item Bank group", func(ctx context.Context) error {
			ok, err := c.evaluateBool(ctx, run, clickEditBankGroupJS)
			if err != nil {
				return err
			}
			if !ok {
				return fmt.Errorf(`the per-group "Edit Bank containing questions..." control was not found`)
			}
			return nil
		}},
		{"wait for edit panel", func(ctx context.Context) error {
			return runResilient(ctx, run, chromedp.Poll[chromedp.Void](radioLabelPresentJS("Randomly select questions"), chromedp.WithPollingTimeout(10*time.Second)))
		}},
		{"enable random questions", func(ctx context.Context) error {
			ok, err := c.evaluateBool(ctx, run, clickRadioLabelJS("Randomly select questions"))
			if err != nil {
				return err
			}
			if !ok {
				return fmt.Errorf(`the "Randomly select questions" option was not found`)
			}
			return nil
		}},
		// The "Number of questions" field only exists after the radio above
		// switches the panel into random-selection mode, so poll for it.
		{"locate question count field", func(ctx context.Context) error {
			ok, err := c.evaluatePollBool(ctx, run, markQuestionCountInputJS(), 10*time.Second)
			if err != nil {
				return err
			}
			if !ok {
				return fmt.Errorf(`the "Number of questions" field was not found`)
			}
			return nil
		}},
		{"set question count", func(ctx context.Context) error {
			return runResilient(ctx, run, chromedp.Steps(
				// Deliberately left as chromedp.Click, not JS dispatch: the
				// following SendKeys needs real keyboard focus on this InstUI
				// NumberInput, which a JS .click() doesn't reliably give it.
				// Do not "fix" this into clickJS/evaluateBool without checking
				// that focus still works for the SendKeys below.
				chromedp.Click(chromedp.CSS(questionCountSelector)),
				chromedp.SendKeys(chromedp.CSS(questionCountSelector), fmt.Sprintf("%d", req.QuestionCount)),
			))
		}},
		{"save Item Bank group", func(ctx context.Context) error {
			ok, err := c.evaluateBool(ctx, run, clickTextInsensitiveJS("Done"))
			if err != nil {
				return err
			}
			if !ok {
				return fmt.Errorf(`"Done" control not found`)
			}
			return nil
		}},
		{"verify random group", func(ctx context.Context) error {
			return runResilient(ctx, run, chromedp.Poll[chromedp.Void](randomGroupJS(req.BankName, req.QuestionCount), chromedp.WithPollingTimeout(10*time.Second)))
		}},
	}
	for _, step := range steps {
		if err := step.do(browser); err != nil {
			return QuizResult{}, fmt.Errorf("%s: %w", step.label, err)
		}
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
	// The in-page "verify random group" poll above can be satisfied by
	// Canvas's optimistic UI before its backend autosave has actually
	// persisted the Item Bank group — this is exactly what produced a quiz
	// that reported success, had a valid URL, and contained zero questions.
	// Re-navigate fresh (not Reload) and re-check from scratch before
	// reporting success.
	if err := c.confirmQuizPersisted(browser, run, quizURL, req.BankName, req.QuestionCount); err != nil {
		return QuizResult{}, err
	}
	return QuizResult{QuizURL: quizURL, Title: quizTitle, QuestionCount: req.QuestionCount}, nil
}

// confirmQuizPersisted re-navigates to the just-created quiz (a real
// Navigate, not Reload — a reload can be served from bfcache/client-side
// router state and so wouldn't disprove the optimistic-UI theory) and
// re-checks, from that fresh document, that the Item Bank random-selection
// group is actually present. It retries a few times since Canvas's autosave
// can lag slightly behind the UI action that triggered it.
func (c ChromedpImporter) confirmQuizPersisted(ctx context.Context, run chromedpRun, quizURL, bankName string, count int) error { //nolint:gocritic // ChromedpImporter is passed by value throughout this file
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
		if err := runResilient(ctx, run, chromedp.Poll[chromedp.Void](bankGroupPresentJS, chromedp.WithPollingTimeout(20*time.Second))); err != nil {
			lastErr = err
			continue
		}
		if err := runResilient(ctx, run, chromedp.Poll[chromedp.Void](randomGroupJS(bankName, count), chromedp.WithPollingTimeout(10*time.Second))); err != nil {
			lastErr = err
			continue
		}
		return nil
	}
	return fmt.Errorf("quiz was created but Canvas did not persist its Item Bank group (re-navigated to %s, no random group for %q with %d questions): %w", quizURL, bankName, count, lastErr)
}

// clickBankRowJS opens the Item Banks list entry named primary — or, if not
// found, the entry named fallback. Canvas renames an imported New Quizzes
// Item Bank after the QTI package's own assessment title until the caller's
// rename-back step (later in Import()) runs, so a fresh re-navigate during
// that window can find the bank listed under that title instead of
// req.BankName. Only body-row name buttons match (see bankRowButtonFinderJS),
// so a bank named "Questions" never clicks the table's header button. Uses a direct JS .click() (like clickEditBankGroupJS above)
// rather than chromedp.Click's real mouse-event dispatch, so a miss on both
// names returns false immediately instead of blocking on a selector that
// will never appear.
func clickBankRowJS(primary, fallback string) string {
	return `(() => {
		let target = ` + bankRowButtonFinderJS(jsString(primary)) + `;
		if (!target && ` + jsString(fallback) + `) { target = ` + bankRowButtonFinderJS(jsString(fallback)) + `; }
		if (target) { target.click(); return true; }
		return false;
	})()`
}

// bankHeaderRowFnJS is the JS arrow function that returns a table's header
// row: its first thead row, or its first row when there is no thead.
const bankHeaderRowFnJS = `t => t && (t.querySelector('thead tr') || t.querySelector('tr'))`

// bankRowButtonFinderJS returns a JS expression that evaluates to the name
// <button> of the Item Banks list body row whose innerText.trim() equals the
// name, or undefined when there is none. nameLiteral must already be a
// quoted JS string literal (jsString output). It is the single definition of
// "body-row name button" shared by every bank-row lookup (bankListQuestionCountJS,
// clickBankRowJS, bankExistsJS), so counting a bank and opening it can never
// resolve different elements: the button must sit in a <tr>, outside <thead>,
// and in a row that is not the table's header row. Without that scoping a
// bank literally named "Questions" would match the sortable "Questions"
// header button. The button must also be the row's first button (its name
// control, which may follow a selection checkbox cell): later action buttons
// such as "Edit bank {title}" are never name buttons, so a bank literally
// named "Edit bank Other" can't resolve to bank "Other"'s edit action.
// Matching is exact, never substring.
func bankRowButtonFinderJS(nameLiteral string) string {
	return `(` + bankRowButtonsJS(nameLiteral) + `)[0]`
}

// bankRowButtonsJS returns a JS expression that evaluates to the array of
// every body-row name button whose innerText.trim() equals the name (see
// bankRowButtonFinderJS for the scoping rules). More than one element means
// the list holds identically named banks.
func bankRowButtonsJS(nameLiteral string) string {
	return `(() => {
		const headerOf = ` + bankHeaderRowFnJS + `;
		return Array.from(document.querySelectorAll('button')).filter(b => {
			const tr = b.closest('tr');
			return tr && ` + foldSpaceJS + `(b.innerText) === ` + foldSpaceJS + `(` + nameLiteral + `) && !b.closest('thead') && tr !== headerOf(tr.closest('table')) && b === tr.querySelector('button');
		});
	})()`
}

// clickBankRowNthJS clicks the nth (0-based) body-row name button equal to
// name, returning whether there was one.
func clickBankRowNthJS(name string, n int) string {
	return `(() => {
		const target = (` + bankRowButtonsJS(jsString(name)) + `)[` + strconv.Itoa(n) + `];
		if (target) { target.click(); return true; }
		return false;
	})()`
}

// bankNameCountJS is the number of body rows whose name button equals name
// exactly (see bankRowButtonsJS).
func bankNameCountJS(name string) string {
	return bankRowButtonsJS(jsString(name)) + `.length`
}

// bankUniqueJS is true when at most one body row is named name exactly.
func bankUniqueJS(name string) string {
	return `(` + bankNameCountJS(name) + `) <= 1`
}

// errAmbiguousBank is wrapped by every "ambiguous: N banks named X" error:
// identically named banks that the name-based row helpers cannot tell apart
// (they would pick the first row in the DOM).
var errAmbiguousBank = errors.New("ambiguous")

func newAmbiguousBankErr(n int, name string) error {
	return fmt.Errorf("%w: %d banks named %q", errAmbiguousBank, n, name)
}

// ensureUniqueBankViaRun fails with errAmbiguousBank when the list currently
// loaded holds more than one bank named name.
func ensureUniqueBankViaRun(ctx context.Context, run chromedpRun, name string) error {
	var n int
	if err := runResilient(ctx, run, evaluateInto(bankNameCountJS(name), &n)); err != nil {
		return fmt.Errorf("count Item Banks named %q: %w", name, err)
	}
	if n > 1 {
		return newAmbiguousBankErr(n, name)
	}
	return nil
}

// bankNameCountVia returns how many banks are named name, deciding "at most
// one" through check (the evalBool-style hook, so renameBankUI's tests can
// drive it) and reading the exact count only when it is not.
func bankNameCountVia(ctx context.Context, run chromedpRun, check func(context.Context, string) (bool, error), name string) (int, error) {
	ok, err := check(ctx, bankUniqueJS(name))
	if err != nil {
		return 0, fmt.Errorf("count Item Banks named %q: %w", name, err)
	}
	if ok {
		return 1, nil
	}
	var n int
	if err := runResilient(ctx, run, evaluateInto(bankNameCountJS(name), &n)); err != nil {
		return 0, fmt.Errorf("count Item Banks named %q: %w", name, err)
	}
	return n, nil
}

// ensureUniqueBankVia fails with errAmbiguousBank when more than one bank is
// named name, deciding uniqueness through check (the evalBool-style hook, so
// renameBankUI's tests can drive it) and reading the count only to report it.
func ensureUniqueBankVia(ctx context.Context, run chromedpRun, check func(context.Context, string) (bool, error), name string) error {
	ok, err := check(ctx, bankUniqueJS(name))
	if err != nil {
		return fmt.Errorf("count Item Banks named %q: %w", name, err)
	}
	if ok {
		return nil
	}
	return ensureUniqueBankViaRun(ctx, run, name)
}

// errImportedBankNotListed means the bank the importer just filled could not be
// found among the listed banks carrying its title, so no rename was attempted.
var errImportedBankNotListed = errors.New("the imported bank was not found in the list")

// selectRenameTarget returns the position, among the identically named rows
// of the (searched) list, of the bank the importer is working on, so the
// caller can click that row's edit control. When the importer's bank id is
// known (bankID, from the detail page URL the importer is on before renaming)
// the bank is always identified by it, even when one row carries the title:
// each matching row is opened in turn and its route compared, and nothing is
// edited unless a row is proven to be the imported bank. Failing that it
// returns the ambiguity error (several rows) or errImportedBankNotListed (one
// row, another bank). With no id, one row is used and several are ambiguous. A bank that never lists is errImportedBankNotListed.
func selectRenameTarget(ctx context.Context, run chromedpRun, poll func(context.Context, string, time.Duration) (bool, error), check func(context.Context, string) (bool, error), banksURL, name, bankID string) (int, error) {
	listed, err := poll(ctx, bankExistsJS(jsString(name)), 15*time.Second)
	if err != nil {
		return 0, err
	}
	if !listed {
		// Never fall through to row 0: a bank titled like this could appear
		// later, during the edit-control poll, and be edited unverified.
		return 0, fmt.Errorf("%w: no bank titled %q was listed", errImportedBankNotListed, name)
	}
	if err := awaitSearchSettled(ctx, poll, name); err != nil {
		return 0, err
	}
	n, err := bankNameCountVia(ctx, run, check, name)
	if err != nil {
		return 0, err
	}
	if bankID == "" {
		if n <= 1 {
			return 0, nil
		}
		return 0, newAmbiguousBankErr(n, name)
	}
	// The importer's own bank is known by id, so verify it even when a single
	// row carries the title: that row may be ANOTHER bank (the searched list can
	// omit the imported one), and nothing must be edited until the row is
	// proven to be the imported bank.
	idx, err := bankIndexByID(ctx, run, banksURL, name, bankID, max(n, 1))
	if err != nil {
		return 0, err
	}
	if idx < 0 {
		if n <= 1 {
			return 0, fmt.Errorf("%w: the only listed bank titled %q is not Item Bank %q", errImportedBankNotListed, name, bankID)
		}
		return 0, newAmbiguousBankErr(n, name)
	}
	// The last click left the browser on a detail page: back to the searched
	// list for the edit control.
	if err := run(ctx, chromedp.Navigate(banksURL), chromedp.WaitReady(chromedp.CSS("body")), bankSearchTasks(name)); err != nil {
		return 0, fmt.Errorf("return to Item Banks: %w", err)
	}
	// The position was proven on earlier visits; row order between visits is
	// an assumption, so on this fresh visit wait for the list to settle and
	// refuse to continue unless it holds the same number of matching rows.
	// (The edit control carries no bank id, so this narrows, but cannot
	// remove, the chance that tied rows swapped places.)
	if err := awaitSearchSettled(ctx, poll, name); err != nil {
		return 0, err
	}
	again, err := bankNameCountVia(ctx, run, check, name)
	if err != nil {
		return 0, err
	}
	if again != max(n, 1) {
		return 0, fmt.Errorf("%w: the banks titled %q changed between visits (%d matching rows, then %d)", errAmbiguousBank, name, max(n, 1), again)
	}
	return idx, nil
}

// bankIndexByID opens each of the n identically named rows in turn (list
// order, which is stable between visits) and returns the position of the one
// whose detail route carries id, or -1 when none does.
func bankIndexByID(ctx context.Context, run chromedpRun, banksURL, name, id string, n int) (int, error) {
	for k := range n {
		if k > 0 {
			if err := run(ctx, chromedp.Navigate(banksURL), chromedp.WaitReady(chromedp.CSS("body")), bankSearchTasks(name)); err != nil {
				return -1, fmt.Errorf("return to Item Banks: %w", err)
			}
		}
		clicked, err := evaluatePollBoolViaRun(ctx, run, clickBankRowNthJS(name, k), 15*time.Second)
		if err != nil {
			return -1, err
		}
		if !clicked {
			return -1, nil
		}
		got, err := openedBankID(ctx, run)
		if err != nil {
			return -1, err
		}
		if got == id {
			return k, nil
		}
	}
	return -1, nil
}

// openedBankID waits for the browser to be on a bank's detail route and
// returns that bank's id.
func openedBankID(ctx context.Context, run chromedpRun) (string, error) {
	if err := runResilient(ctx, run, chromedp.Poll[chromedp.Void](bankDetailRouteJS, chromedp.WithPollingTimeout(15*time.Second))); err != nil {
		return "", err
	}
	var path string
	if err := runResilient(ctx, run, evaluateInto(`location.pathname`, &path)); err != nil {
		return "", err
	}
	return bankIDFromURL(path), nil
}

// verifyOpenedBankID fails when the bank the browser opened is not bank id
// (skipped when id is unknown): the renamed bank must be the importer's own.
func verifyOpenedBankID(ctx context.Context, run chromedpRun, id string) error {
	if id == "" {
		return nil
	}
	got, err := openedBankID(ctx, run)
	if err != nil {
		return err
	}
	if got != id {
		return fmt.Errorf("opened Item Bank %q after the rename, want the imported bank %q", got, id)
	}
	return nil
}

// openUniqueBank clicks the named bank's row, polled (for the same re-render
// reason as Import()'s open-bank click), after refusing duplicates, then
// checks the opened bank is wantID (when known).
func openUniqueBank(ctx context.Context, run chromedpRun, poll func(context.Context, string, time.Duration) (bool, error), check func(context.Context, string) (bool, error), name, wantID string) error {
	if err := awaitSearchSettled(ctx, poll, name); err != nil {
		return err
	}
	if err := ensureUniqueBankVia(ctx, run, check, name); err != nil {
		return err
	}
	opened, err := poll(ctx, clickBankRowJS(name, ""), 15*time.Second)
	if err != nil {
		return err
	}
	if !opened {
		return fmt.Errorf("%q not found in bank list", name)
	}
	return verifyOpenedBankID(ctx, run, wantID)
}

// errListNotConfirmed means the searched list did not settle (a full page of
// matches, or rows that kept changing), so a name lookup cannot be trusted.
var errListNotConfirmed = errors.New("could not confirm the searched Banks list has settled (a full page of matches may hide further banks)")

// awaitSearchSettled waits for the searched list for name to look settled
// (bankSearchStableJS: applied and unchanged for a stability window). No
// Canvas completion signal is known, so this is best-effort, not proof: a
// duplicate that renders later than the window can still be missed. A list that
// never settles fails safely (re-reading unchanged stale rows would not help).
func awaitSearchSettled(ctx context.Context, poll func(context.Context, string, time.Duration) (bool, error), name string) error {
	ok, err := poll(ctx, bankSearchStableJS(strings.TrimSpace(name)), bankSearchSettledWait)
	if err != nil {
		return fmt.Errorf("check searched Banks list for %q: %w", name, err)
	}
	if !ok {
		return fmt.Errorf("%w: %q", errListNotConfirmed, name)
	}
	return nil
}

// bankSearchSettledWait bounds awaitSearchSettled: the list must be applied
// and then stay unchanged for the stability window (3s).
const bankSearchSettledWait = 20 * time.Second

// ensureUniqueBank is ensureUniqueBankViaRun with the bankNameCount test hook
// (which replaces the settled check as well). In production it first requires
// the searched list to look settled.
func (c ChromedpImporter) ensureUniqueBank(ctx context.Context, run chromedpRun, name string) error { //nolint:gocritic // ChromedpImporter is passed by value throughout this file
	if c.bankNameCount == nil {
		if err := awaitSearchSettled(ctx, func(ctx context.Context, js string, d time.Duration) (bool, error) {
			return c.evaluatePollBool(ctx, run, js, d)
		}, name); err != nil {
			return err
		}
		return ensureUniqueBankViaRun(ctx, run, name)
	}
	n, err := c.bankNameCount(ctx, name)
	if err != nil {
		return fmt.Errorf("count Item Banks named %q: %w", name, err)
	}
	if n > 1 {
		return newAmbiguousBankErr(n, name)
	}
	return nil
}

// navigateBanksListTasks re-navigates fresh (not Reload - a reload can be
// served from bfcache/client-side router state and so wouldn't disprove the
// optimistic-UI theory) to the Item Banks list at banksURL and settles, so a
// caller can read the list's rows from a freshly loaded document. When
// searchName is non-empty the list is then filtered through the page's
// search box (see bankSearchTasks), because the unfiltered list is paginated
// and the bank may be on a later page.
func navigateBanksListTasks(banksURL, searchName string) chromedp.Action[chromedp.Void] {
	actions := []chromedp.Action[chromedp.Void]{
		chromedp.Sleep(preNavigateDelay),
		chromedp.Navigate(banksURL),
		chromedp.WaitReady(chromedp.CSS("body")),
	}
	if strings.TrimSpace(searchName) != "" {
		actions = append(actions, bankSearchTasks(searchName))
	}
	steps := chromedp.Steps(actions...)
	// A distinct func literal (rather than returning steps directly) gives this
	// batch its own code pointer, so tests can tell it apart from other
	// Steps batches passed to a mocked run.
	return func(ctx context.Context, t *chromedp.Target) (chromedp.Void, error) { return steps(ctx, t) }
}

// errBankRowNotFound reports that the bank's row was absent from the list when
// it was clicked, typically a transient re-render; callers may retry.
var errBankRowNotFound = errors.New("item bank row not found in list")

// openBankFromListTasks opens, from the Item Banks list page, the bank listed
// as either bankName or expectedBankName, waiting for its actions button to
// confirm the detail page - not just the list page - actually finished
// rendering before a caller reads anything on it.
func openBankFromListTasks(bankName, expectedBankName string) chromedp.Action[chromedp.Void] {
	steps := chromedp.Steps(
		clickBankRowAction(bankName, expectedBankName),
		// The click navigates client-side from the list to the bank's detail
		// route (/banks/<id>); wait for that route change itself, since the
		// list page could otherwise satisfy the actions-button wait below
		// before navigation happens.
		chromedp.Poll[chromedp.Void](bankDetailRouteJS, chromedp.WithPollingTimeout(15*time.Second)),
		chromedp.WaitVisible(chromedp.CSS(`button[aria-haspopup="true"]`)),
	)
	// Distinct func literal, same test-identification reason as navigateBanksListTasks.
	return func(ctx context.Context, t *chromedp.Target) (chromedp.Void, error) { return steps(ctx, t) }
}

// recoverStuckImport re-navigates fresh to the Item Banks list and checks
// whether the bank's question count actually grew past baselineItemCount
// (the count read just before the import dialog was opened) - used after a
// timeout on the attach/submit/wait-completion sequence above to tell
// "Canvas actually finished the import, the UI/CDP hiccup was spurious"
// apart from "the import genuinely didn't happen". The count is read from the
// bank's row in the list, not from the detail page's rendered cards, because
// the detail page paginates at 50 questions (see bankListQuestionCountJS).
// Requiring growth past the baseline (not just count > 0) matters for
// ExistingAppend: a bank that already had content before this run's own
// upload would otherwise satisfy a bare non-zero check even when the
// upload never completed. baselineItemCount == -1 means the pre-upload read
// failed - treated as non-recoverable rather than falling back to 0, since
// a false 0 baseline reintroduces exactly the false-positive this baseline
// exists to prevent. A positive result reopens the bank, leaving the browser
// positioned on the bank's page, exactly where the rest of Import() expects
// to be after a normal completion.
func (c ChromedpImporter) recoverStuckImport(sessionCtx context.Context, run chromedpRun, banksURL, bankName, expectedBankName string, baselineItemCount int, wantBankID string) bool { //nolint:gocritic // ChromedpImporter is passed by value throughout this file
	if baselineItemCount < 0 {
		return false
	}
	// sessionCtx is the browser tab's own context, not the deadline-bounded
	// one the failed step above used - that deadline expiring is exactly one
	// of the timeout-shaped errors this recovery runs for, so reusing it
	// would try to navigate/evaluate on an already-dead context.
	ctx, cancel := context.WithTimeout(sessionCtx, recoverStuckImportTimeout)
	defer cancel()
	visit := 0
	if err := runResilient(ctx, run, navigateBanksListTasks(banksURL, bankSearchName(bankName, expectedBankName, visit))); err != nil {
		return false
	}
	alternates := len(bankSearchTerms(bankName, expectedBankName)) > 1
	// The list can take a while to hydrate after navigation (see
	// docs/item-bank-import-flake.md), so a missing row or unstable pair of
	// reads is retried within the recovery deadline. A stable count at or
	// below baseline is retried too, since the list may lag a finished import;
	// only growth past baseline (or running out of attempts) ends the loop.
	backToList := false
	rowMissing := false
	for attempt := range recoverReadAttempts {
		if attempt > 0 {
			// A failed open can leave the browser on the detail page (the
			// click navigated, then the task was retried there), so return
			// to the list before reading again. A missing row with two
			// candidate names also re-navigates, searching for the other
			// name: the filter only lists banks matching the name searched.
			tasks := waitBankRowReady(bankName, expectedBankName, recoverReadInterval)
			if backToList || (rowMissing && alternates) {
				visit++
				tasks = navigateBanksListTasks(banksURL, bankSearchName(bankName, expectedBankName, visit))
				backToList = false
			}
			if err := runResilient(ctx, run, tasks); err != nil && !isTimeoutLike(err) {
				return false
			}
		}
		count, ok := c.stableBankItemCount(ctx, run, bankName, expectedBankName)
		rowMissing = !ok
		if !ok {
			continue
		}
		if count <= baselineItemCount {
			// A stable pre-import total can be the list lagging a backend
			// import that already finished, so keep polling for growth.
			continue
		}
		// Growth is confirmed; a row that vanished again is a transient
		// re-render, so retry the read-and-open rather than give up.
		err := c.openRecoveredBank(ctx, run, bankName, expectedBankName, visit, wantBankID)
		if err == nil {
			return true
		}
		if errors.Is(err, errBankRowNotFound) {
			backToList = true
			continue
		}
		return false
	}
	return false
}

// errRecoveredBankMismatch means the bank recovery opened is not the imported one.
var errRecoveredBankMismatch = errors.New("the reopened bank is not the imported one")

// openRecoveredBank reopens the bank from the searched list. The searched name
// can match a stranded bank carrying the same title as well as the imported
// one, and the row read and click take the first row, so it succeeds only when
// the bank that opens is the imported one (by id) or, with no id known, when
// the searched name is unique.
func (c ChromedpImporter) openRecoveredBank(ctx context.Context, run chromedpRun, bankName, expectedBankName string, visit int, wantBankID string) error { //nolint:gocritic // ChromedpImporter is passed by value throughout this file
	if wantBankID == "" {
		if err := c.ensureUniqueBank(ctx, run, bankSearchName(bankName, expectedBankName, visit)); err != nil {
			return err
		}
	}
	if err := runResilient(ctx, run, openBankFromListTasks(bankName, expectedBankName)); err != nil {
		return err
	}
	if wantBankID == "" {
		return nil
	}
	loc, err := c.readLocation(ctx, run)
	if err != nil {
		return err
	}
	if bankIDFromURL(loc) != wantBankID {
		return errRecoveredBankMismatch
	}
	return nil
}

// pollBankItemCountAttemptTimeout bounds one pollBankItemCount attempt: the
// fresh navigation and search (typically a few seconds, up to about 125s when
// the search box is slow; bankSearchWorstCase, 123s, is a conservative bound),
// the 30s count poll, and opening the bank. 200s covers that bound (about
// 123 + 30 + 15 + a few seconds of settles).
const pollBankItemCountAttemptTimeout = 200 * time.Second

// recoverStuckImportTimeout bounds the whole recovery check; see
// recoverReadAttempts for how it is spent. 240s covers the first search at its
// bound (123s) plus the read loop; a second search at its bound would not fit,
// but that needs the search box to be slow twice in a row, and the loop's other
// failures end it early.
const recoverStuckImportTimeout = 240 * time.Second

const (
	// recoverReadAttempts is sized to fit recoverStuckImport's context
	// (recoverStuckImportTimeout): each attempt costs up to recoverReadInterval
	// plus the one-second settle inside stableBankItemCount, so 10 attempts use
	// roughly 40 seconds. The initial navigation (about three seconds) and every
	// re-navigation add a search (typically a few seconds; up to about 125s in
	// the worst case, which the generous budget absorbs, as the loop's other
	// failures end it early), and the final reopen needs room too.
	recoverReadAttempts = 10
	recoverReadInterval = 3 * time.Second
)

// bankListItemCount reads the bank's total question count once, from its row
// in the Item Banks list currently loaded in the browser. ok is false when
// no row matches (not rendered yet, or not listed under either name) or the
// read itself failed. Tests substitute bankItemCount for the same reason
// they substitute evalBool: the mocked run field never populates
// chromedp.Evaluate's out-parameter.
func (c ChromedpImporter) bankListItemCount(ctx context.Context, run chromedpRun, bankName, expectedBankName string) (int, bool) { //nolint:gocritic // ChromedpImporter is passed by value throughout this file
	if c.bankItemCount != nil {
		n, err := c.bankItemCount(ctx)
		return n, err == nil && n >= 0
	}
	var n int
	err := run(ctx, evaluateInto(bankListQuestionCountJS(bankName, expectedBankName), &n))
	return n, err == nil && n >= 0
}

// stableBankItemCount reads the bank's list-row question count twice, a
// short settle apart, and only reports it when both reads agree. The list
// can still be mid-render right after a page load - a single transient read
// (a missing row, or a partial count) would otherwise corrupt a baseline
// used to compute an ExistingAppend import's expected final total, or let
// recoverStuckImport compare against a stale pre-render snapshot.
func (c ChromedpImporter) stableBankItemCount(ctx context.Context, run chromedpRun, bankName, expectedBankName string) (int, bool) { //nolint:gocritic // ChromedpImporter is passed by value throughout this file
	first, ok := c.bankListItemCount(ctx, run, bankName, expectedBankName)
	if !ok {
		return 0, false
	}
	if err := run(ctx, chromedp.Sleep(time.Second)); err != nil {
		return 0, false
	}
	second, ok := c.bankListItemCount(ctx, run, bankName, expectedBankName)
	if !ok || second != first {
		return 0, false
	}
	return first, true
}

// pollBankItemCount waits for the imported bank's total question count to
// match expected, then leaves the browser on the bank's detail page. The
// count is read from the bank's row in the Item Banks list, never from the
// detail page's rendered cards: Canvas paginates the detail page at 50
// questions, so a card count can never reach the total for a larger bank
// (see bankListQuestionCountJS). Every attempt navigates fresh to banksURL
// (not Reload), searches for bankName (only that name: this runs after the
// rename was confirmed, so a row under the pre-rename title belongs to some
// other bank), polls the list row until the count matches, and on a match
// opens the bank (the rest of Import() reads the detail page's URL). A
// timeout on an attempt retries from a fresh document, mirroring
// confirmQuizPersisted's re-navigate-and-recheck pattern for the same class
// of "backend already succeeded, UI/count hasn't caught up yet" race. Only a
// timeout-shaped error triggers a retry; a selector/logic error,
// closed-target error, or cancellation returns immediately instead of
// burning the retry budget on an error a re-navigate can't fix.
//
// pollBankItemCount takes sessionCtx - the browser tab's own context, not the
// deadline-bounded one Import()'s other steps use - because a timeout-shaped
// error triggering a retry here can be that outer deadline itself expiring,
// in which case reusing it would try to navigate/evaluate on an already-dead
// context. Each attempt gets its own fresh bounded child instead.
func (c ChromedpImporter) pollBankItemCount(sessionCtx context.Context, run chromedpRun, banksURL, bankName string, expected int) (int, error) { //nolint:gocritic // ChromedpImporter is passed by value throughout this file
	var lastErr error
	for range 3 {
		ctx, cancel := context.WithTimeout(sessionCtx, pollBankItemCountAttemptTimeout)
		// Always search (and match) the final bankName, never the pre-rename
		// title: this runs after the rename was confirmed, and matching a
		// row under the old title could report a different bank's count.
		if err := runResilient(ctx, run, navigateBanksListTasks(banksURL, bankName)); err != nil {
			cancel()
			if !isTimeoutLike(err) {
				return 0, err
			}
			lastErr = err
			continue
		}
		// As soon as the bank's row is listed, refuse duplicates: a clear
		// "ambiguous" error now beats three 30s count-poll timeouts later.
		if err := runResilient(ctx, run, chromedp.Poll[chromedp.Void](bankExistsJS(jsString(bankName)), chromedp.WithPollingTimeout(30*time.Second))); err != nil {
			cancel()
			if !isTimeoutLike(err) {
				return 0, err
			}
			lastErr = err
			continue
		}
		if err := c.ensureUniqueBank(ctx, run, bankName); err != nil {
			cancel()
			return 0, err
		}
		if err := runResilient(ctx, run, chromedp.Poll[chromedp.Void](bankListCountMatchesJS(bankName, "", expected), chromedp.WithPollingTimeout(c.countPollWait()))); err != nil {
			cancel()
			if !isTimeoutLike(err) {
				return 0, err
			}
			lastErr = err
			continue
		}
		itemCount, ok := c.bankListItemCount(ctx, run, bankName, "")
		if !ok {
			cancel()
			lastErr = fmt.Errorf("read Item Bank %q question count from list: row not found", bankName)
			continue
		}
		err := runResilient(ctx, run, openBankFromListTasks(bankName, ""))
		cancel()
		if err != nil {
			if !isTimeoutLike(err) && !errors.Is(err, errBankRowNotFound) {
				return 0, err
			}
			lastErr = err
			continue
		}
		return itemCount, nil
	}
	return 0, lastErr
}

func validateQuizRequest(req *QuizRequest, requireBankID bool) error {
	if req == nil {
		return fmt.Errorf("random quiz request is required")
	}
	if req.QuestionCount <= 0 {
		return fmt.Errorf("random quiz question count must be positive: %d", req.QuestionCount)
	}
	if strings.TrimSpace(req.BankName) == "" {
		return fmt.Errorf("random quiz Item Bank name is required")
	}
	if _, err := NormalizeBankName(req.BankName); err != nil {
		return err
	}
	if requireBankID && strings.TrimSpace(req.BankID) == "" {
		return fmt.Errorf("random quiz Item Bank ID is required")
	}
	return nil
}

// renameBankUI renames an Item Bank through the Banks list's "Edit bank"
// dialog, then reopens the bank under its new title so callers land back on
// the bank detail page they were on before the rename. evalBool, when
// non-nil, overrides both the click-checking and poll-checking behavior the
// same way ChromedpImporter.evalBool/evaluatePollBool do for
// evaluateBool/evaluatePollBool — renameBankUI is a free function (not a
// ChromedpImporter method) so it takes the hook as a parameter instead: the
// mocked run field tests use never populates chromedp.Evaluate's
// out-parameter, so a test needs some way to report a click's found/clicked
// (or a poll's found) signal as true.
func renameBankUI(ctx context.Context, run chromedpRun, evalBool func(context.Context, string) (bool, error), banksURL, oldTitle, newTitle, bankID string) error {
	clickCheck := func(ctx context.Context, js string) (bool, error) { return evaluateBoolViaRun(ctx, run, js) }
	pollCheck := func(ctx context.Context, js string, timeout time.Duration) (bool, error) {
		return evaluatePollBoolViaRun(ctx, run, js, timeout)
	}
	if evalBool != nil {
		clickCheck = evalBool
		pollCheck = func(ctx context.Context, js string, _ time.Duration) (bool, error) { return evalBool(ctx, js) }
	}
	// Search for the old title after navigating: the unfiltered Banks list is
	// paginated, so its "Edit bank" control may not be on the first page.
	if err := run(ctx, chromedp.Navigate(banksURL), chromedp.WaitReady(chromedp.CSS("body")), bankSearchTasks(oldTitle)); err != nil {
		return fmt.Errorf("open Item Banks: %w", err)
	}
	// The accessible name ("Edit bank {title}") comes from a visually-hidden
	// text node inside the button, not a literal aria-label attribute, so
	// this matches on text content like the rest of this file's helpers do.
	// Live-confirmed (headless E2E): there is no settle between the navigate
	// above and this click, and the Banks list's React content can still be
	// hydrating at this point (same render race as Import()'s "Create Bank"
	// button click) — poll instead of a one-shot click.
	//
	// Exact match, not substring: a substring match on "Edit bank "+oldTitle
	// would let a course containing both "Edit bank Chapter 1" and "Edit bank
	// Chapter 11" controls silently click the wrong one when renaming
	// "Chapter 1" — the same bank-name mismatch bug fixed at Import()'s
	// open-bank click site (see its doc comment).
	// Identically named banks would make the name-based controls below pick
	// the first in the DOM, possibly renaming the wrong bank (the normal case
	// is another bank already titled like the package, e.g. a stranded earlier
	// run): wait for the bank's row, then tell the duplicates apart by id.
	idx, err := selectRenameTarget(ctx, run, pollCheck, clickCheck, banksURL, oldTitle, bankID)
	if err != nil {
		return fmt.Errorf("open edit bank dialog: %w", err)
	}
	opened, err := pollCheck(ctx, editBankActionNthJS(oldTitle, idx), 15*time.Second)
	if err != nil {
		return fmt.Errorf("open edit bank dialog: %w", err)
	}
	if !opened {
		return fmt.Errorf("open edit bank dialog: %q not found", "Edit bank "+oldTitle)
	}
	if err := run(ctx, chromedp.WaitVisible(chromedp.CSS("[role=dialog] input"))); err != nil {
		return fmt.Errorf("wait for bank-name field: %w", err)
	}
	// chromedp.Clear sets the DOM value directly, which this React-controlled
	// input ignores (its own onChange-tracked state is untouched, so a
	// following SendKeys appends to the old title instead of replacing it).
	// Deterministically move to the end and backspace the known old title
	// length instead, then type: real key events React's handlers see.
	// One Backspace per character, not per byte: a byte count would send too
	// few (or too many, when it also overcounts) key events for a
	// non-ASCII title and leave stale characters behind.
	clearOldTitle := strings.Repeat(kb.Backspace, utf8.RuneCountInString(oldTitle))
	if err := run(ctx,
		// Deliberately left as chromedp.Click, not JS dispatch: the following
		// SendKeys needs real keyboard focus on this React-controlled input,
		// which a JS .click() doesn't reliably give it. Do not "fix" this into
		// clickJS/evaluateBool without checking that focus still works.
		chromedp.Click(chromedp.CSS("[role=dialog] input")),
		chromedp.SendKeys(chromedp.CSS("[role=dialog] input"), kb.End+clearOldTitle+newTitle),
	); err != nil {
		return fmt.Errorf("set bank name: %w", err)
	}
	saved, err := clickCheck(ctx, clickTextJS([]string{`[role="dialog"] button`, `[role="dialog"] a`}, "Save Changes", true))
	if err != nil {
		return fmt.Errorf("save bank name: %w", err)
	}
	if !saved {
		return fmt.Errorf(`save bank name: "Save Changes" button not found`)
	}
	// The dialog closing is the signal that the rename was accepted.
	if err := run(ctx, chromedp.Poll[chromedp.Void](dialogClosedJS, chromedp.WithPollingTimeout(15*time.Second))); err != nil {
		// Save Changes was clicked but the dialog never confirmed closing:
		// the save may or may not have committed.
		return fmt.Errorf("%w: the edit dialog did not close after Save Changes: %w", errRenameOutcomeUnknown, err)
	}
	return reopenRenamedBank(ctx, run, pollCheck, clickCheck, banksURL, newTitle, bankID)
}

// errRenameOutcomeUnknown marks a rename whose Save Changes was clicked but
// whose dialog never closed: the title may or may not have changed.
var errRenameOutcomeUnknown = errors.New("the rename outcome is unknown")

// errRenameUnverified marks a failure AFTER the rename was saved: the bank may
// already carry its new title, so callers must not claim it is unchanged.
var errRenameUnverified = errors.New("the rename was saved but could not be verified")

// reopenRenamedBank reloads the list and reopens the bank under its new title,
// after the rename was saved. Every error is wrapped in errRenameUnverified.
func reopenRenamedBank(ctx context.Context, run chromedpRun, pollCheck func(context.Context, string, time.Duration) (bool, error), clickCheck func(context.Context, string) (bool, error), banksURL, newTitle, bankID string) error {
	if err := reopenRenamedBankSteps(ctx, run, pollCheck, clickCheck, banksURL, newTitle, bankID); err != nil {
		return fmt.Errorf("%w: reopen renamed Item Bank: %w", errRenameUnverified, err)
	}
	return nil
}

func reopenRenamedBankSteps(ctx context.Context, run chromedpRun, pollCheck func(context.Context, string, time.Duration) (bool, error), clickCheck func(context.Context, string) (bool, error), banksURL, newTitle, bankID string) error {
	// WaitReady("body") alone confirms the document is ready, not that the
	// React bank list has finished rendering; the poll below waits for that.
	// Search for the new title for the same pagination reason as above.
	if err := run(ctx, chromedp.Navigate(banksURL), chromedp.WaitReady(chromedp.CSS("body")), bankSearchTasks(newTitle)); err != nil {
		return err
	}
	// Same "body-ready isn't React-ready" race Import()'s post-create-bank
	// check guards against (see evaluatePollBool's use site there): this
	// reopens the SAME bank list right after a rename, so a one-shot check
	// immediately after the Sleep above can just as easily land on a render
	// that hasn't caught up yet and report a false "not found". Poll for the
	// bank's new title to actually be present before attempting the click,
	// rather than a single blind attempt.
	// Live-confirmed: both 5s and 15s were occasionally too tight for
	// Canvas's own render/autosave latency here (intermittent live failure,
	// not reproducible every run — this reopens the same course Banks list
	// Import()'s post-create-bank check reads, and a course accumulating
	// many banks over repeated runs may render that list more slowly).
	// Bumped to 30s to match this file's other bank-list-reading polls
	// (addFromBankReadyJS, bankListCountMatchesJS) that already use that
	// budget for the same kind of Canvas-side latency.
	visible, err := pollCheck(ctx, bankExistsJS(jsString(newTitle)), 30*time.Second)
	if err != nil {
		return err
	}
	if !visible {
		return fmt.Errorf("%q not found in bank list", newTitle)
	}
	// Exact match, not substring — same bank-name mismatch bug fixed at
	// Import()'s open-bank click site: a substring match could reopen a
	// different bank whose name merely contains newTitle as a prefix.
	if err := openUniqueBank(ctx, run, pollCheck, clickCheck, newTitle, bankID); err != nil {
		return err
	}
	return nil
}

func (c ChromedpImporter) checkQuizCollision(ctx context.Context, run chromedpRun, title string) error { //nolint:gocritic // ChromedpImporter is passed by value throughout this file
	var collision bool
	var err error
	if c.quizExists != nil {
		collision, err = c.quizExists(ctx, title)
	} else {
		err = run(ctx, evaluateInto(quizExistsJS(title), &collision))
	}
	if err != nil {
		return fmt.Errorf("check quiz title collision: %w", err)
	}
	if collision {
		return fmt.Errorf("quiz %q already exists", title)
	}
	return nil
}

// evaluateBool runs a JS boolean-returning expression and reports its
// result. Production evaluates js directly via chromedp; tests inject
// evalBool because the mocked `run` field never populates out-parameters
// passed to chromedp.Evaluate, so any check reading a boolean result out of
// the page must go through this hook to be observable under test.
func (c ChromedpImporter) evaluateBool(ctx context.Context, run chromedpRun, js string) (bool, error) { //nolint:gocritic // ChromedpImporter is passed by value throughout this file
	if c.evalBool != nil {
		return c.evalBool(ctx, js)
	}
	return evaluateBoolViaRun(ctx, run, js)
}

// evaluateBoolViaRun is evaluateBool's production (non-hook) path, factored
// out as a free function so call sites with no ChromedpImporter receiver at
// hand (e.g. renameBankUI) can still check a click's found/clicked signal
// instead of discarding it.
func evaluateBoolViaRun(ctx context.Context, run chromedpRun, js string) (bool, error) {
	var ok bool
	err := runResilient(ctx, run, evaluateInto(js, &ok))
	return ok, err
}

// evaluatePollBool is evaluateBool's polling counterpart: it waits (via
// chromedp.Poll) up to timeout for js to become true, rather than reading it
// once. Used where body-ready doesn't guarantee the page's React content has
// actually finished rendering yet (see its use site in Import()). Tests
// substitute the same evalBool hook evaluateBool uses, one-shot, since
// chromedp.Poll can't be observed through a mocked run field either. See
// evaluatePollBoolViaRun's doc comment for the full (false, nil)-vs-error
// contract this delegates to in production.
func (c ChromedpImporter) evaluatePollBool(ctx context.Context, run chromedpRun, js string, timeout time.Duration) (bool, error) { //nolint:gocritic // ChromedpImporter is passed by value throughout this file
	if c.evalBool != nil {
		return c.evalBool(ctx, js)
	}
	return evaluatePollBoolViaRun(ctx, run, js, timeout)
}

// evaluatePollBoolViaRun is evaluatePollBool's production (non-hook) path,
// factored out as a free function so call sites with no ChromedpImporter
// receiver at hand (e.g. renameBankUI's post-rename reopen) can poll for a
// condition instead of only being able to one-shot evaluateBoolViaRun — the
// same reasoning evaluateBoolViaRun's doc comment gives for its own split
// from evaluateBool.
//
// isTimeoutLike matches both "this specific chromedp.Poll's own
// WithPollingTimeout expired" and "ctx's own outer deadline (e.g. Import()'s
// workCancel budget) expired while this poll was in flight" — chromedp
// surfaces both as the same "context deadline exceeded"-shaped error, with no
// way to tell them apart from the error alone. Collapsing both to a clean
// (false, nil) "not found" (as this used to do unconditionally) is correct
// for the first case — callers build clear "not found" error messages around
// it — but wrong for the second: a caller's own time budget running out
// mid-poll says nothing about whether the element exists, and reporting it as
// a confirmed "not found" produced a live, misleading "Item Bank was not
// found" error that was actually just Import()'s 150s budget expiring.
// Disambiguate by checking ctx.Err() once the poll gives up: if ctx is
// already done — its own deadline expired, or it was explicitly canceled
// (ctx.Err() is context.Canceled rather than DeadlineExceeded, e.g. a Ctrl-C
// or a parent cancellation) — that outer event is what actually happened, so
// surface it as a real, distinguishable error instead of a false-negative
// "not found"; only report the clean (false, nil) when ctx is still live and
// it was genuinely this poll's own timeout that elapsed.
func evaluatePollBoolViaRun(ctx context.Context, run chromedpRun, js string, timeout time.Duration) (bool, error) {
	err := runResilient(ctx, run, chromedp.Poll[chromedp.Void](js, chromedp.WithPollingTimeout(timeout)))
	if err != nil {
		if isTimeoutLike(err) {
			if ctx.Err() != nil {
				return false, fmt.Errorf("operation's own context ended while polling, not a confirmed not-found (%w)", ctx.Err())
			}
			return false, nil
		}
		return false, err
	}
	return true, nil
}

func canvasURL(rawBase, courseID, path string) (string, error) {
	base, err := url.Parse(rawBase)
	if err != nil || base.Scheme == "" || base.Host == "" {
		return "", fmt.Errorf("invalid Canvas base URL %q", rawBase)
	}
	base.Path = "/courses/" + url.PathEscape(courseID) + path
	base.RawQuery = ""
	base.Fragment = ""
	return base.String(), nil
}

func hasQuizSuffix(name string) bool {
	fields := strings.Fields(name)
	return len(fields) > 0 && strings.EqualFold(fields[len(fields)-1], "Quiz")
}

// QuizTitle derives a New Quiz title from its final Item Bank title.
func QuizTitle(name string) string {
	name = strings.TrimSpace(name)
	if hasQuizSuffix(name) {
		return name
	}
	return name + " Quiz"
}

func bankIDFromURL(raw string) string {
	parsed, err := url.Parse(raw)
	if err != nil {
		return ""
	}
	parts := strings.Split(strings.Trim(parsed.Path, "/"), "/")
	for i := 0; i+1 < len(parts); i++ {
		if parts[i] == "banks" {
			return parts[i+1]
		}
	}
	return ""
}

// questionCountMarkerAttr flags the "Number of questions" input once located
// by markQuestionCountInputJS, so a subsequent chromedp.Click/SendKeys can
// select it by a stable attribute instead of Instructure UI's dynamically
// numbered ids (e.g. "NumberInput___1"), which aren't reproducible.
const questionCountMarkerAttr = "data-pdf2qti-question-count"

// questionCountSelector selects the input questionCountMarkerAttr flagged.
const questionCountSelector = `input[` + questionCountMarkerAttr + `]`

// markQuestionCountInputJS finds the "Number of questions" field by its
// label text, not a selector: recorded live, this panel is not a dialog (no
// role="dialog" wrapper) and has multiple plain input[type=text] fields
// (source bank picker, question count, points per question), all with
// Instructure-generated ids whose numeric suffix does not reflect visual
// order. The label is a <span>, not a <label> element. The field itself is
// the sole <input> inside the smallest ancestor that contains exactly one.
func markQuestionCountInputJS() string {
	return `(() => {
		const span = Array.from(document.querySelectorAll('span')).find(s => s.children.length === 0 && s.textContent.trim() === 'Number of questions');
		if (!span) return false;
		let cur = span.parentElement;
		for (let i = 0; i < 5 && cur; i++) {
			const inputs = cur.querySelectorAll('input');
			if (inputs.length === 1) {
				inputs[0].setAttribute('` + questionCountMarkerAttr + `', '1');
				return true;
			}
			cur = cur.parentElement;
		}
		return false;
	})()`
}

const (
	quizTitleSelector = `input[name="name"], input[aria-label*="Assignment Name" i], input[placeholder*="Assignment Name" i]`
	bankTitleJS       = `(() => { const h = document.querySelector('h1'); return h ? h.innerText.trim() : ''; })()`
	// Live-confirmed: the engine-choice dialog's radio label reads "New
	// Quizzes/Surveys", not a bare "New Quizzes" — the exact-equality match
	// this used to use never matched it, so the radio was never selected,
	// the dialog never got submitted, and every downstream step (starting
	// with "wait for quiz title") hung until the outer timeout. Matched via
	// startsWith rather than includes so an unrelated label that merely
	// mentions "new quizzes" elsewhere in its text can't false-match.
	//
	// Returns one of three strings, not a plain boolean, so the call site
	// (CreateRandomQuiz's "select New Quizzes if prompted" step) can tell
	// "no dialog present" (expected, not an error) apart from "radio
	// clicked but never actually submitted" (a real error — see
	// interpretEngineChoiceResult): "no_dialog" when the radio itself isn't
	// found at all; "clicked_no_submit" when the radio was found and
	// clicked but no submit/continue button was found afterward;
	// "submitted" when the radio was clicked and the submit/continue button
	// was also found and clicked. This "submit" search has never been
	// live-validated (the exact-match bug this replaced meant the radio was
	// never actually clicked in any prior live run) — if Canvas's
	// engine-choice dialog turns out to auto-advance on radio selection
	// alone, or labels its control something other than a bare
	// "Submit"/"Continue", a genuinely successful click could otherwise be
	// misreported as "clicked_no_submit". Guard against that: if the radio
	// itself is no longer in the document after being clicked (the dialog
	// closed/advanced on its own), treat that as success too, not a miss.
	selectNewQuizEngineJS = `(() => { const nodes = Array.from(document.querySelectorAll('label,button,[role="radio"]')); const engine = nodes.find(el => el.innerText.trim().toLowerCase().startsWith('new quizzes')); if (!engine) return 'no_dialog'; engine.click(); const submit = Array.from(document.querySelectorAll('button')).find(el => /^(submit|continue)$/i.test(el.innerText.trim())); if (!submit) return engine.isConnected ? 'clicked_no_submit' : 'submitted'; submit.click(); return 'submitted'; })()`
	quizSetupReadyJS      = `Boolean(document.querySelector('input[name="name"], input[aria-label*="Assignment Name" i], input[placeholder*="Assignment Name" i]')) || document.body.innerText.toLowerCase().includes('new quizzes')`
	addFromBankReadyJS    = `document.body.innerText.toLowerCase().includes('add from item bank')`
	// bankGroupPresentJS checks for the same structural marker
	// clickEditBankGroupJS keys on — the per-group "Edit Bank containing
	// questions N through M." control that only renders once Canvas has
	// actually added the bank group to the quiz's page.
	bankGroupPresentJS = `Array.from(document.querySelectorAll('[role="button"], button')).some(e => e.textContent.trim().startsWith('Edit Bank containing questions'))`

	// Recorded live against UNT's Canvas instance (unt.instructure.com), which
	// can present either of two different login forms depending on how the
	// session got there: navigating straight to /login/canvas renders
	// Canvas's own React "new_login" UI (data-testid attributes, Canvas's own
	// test hooks); navigating to a protected course URL while unauthenticated
	// instead redirects through UNT's actual Shibboleth SSO gateway
	// (sso.unt.edu), a plain server-rendered form with no data-testid at all.
	// Both happen to use the same plain #username/#password ids for their
	// fields, so selecting on those ids (rather than data-testid, which only
	// one of the two forms has) works across both.
	usernameSelector    = `#username`
	passwordSelector    = `#password`
	loginButtonSelector = `form button[type="submit"]`

	loginPageDetectedJS = `Boolean(document.querySelector('#username'))`
)

// loginSucceededJS is true once the page shows no login form AND is back on
// origin (the Canvas origin ensureSession logged in to). The origin check
// keeps the poll from passing on an SSO interstitial or IdP page that merely
// lacks a #username field while the redirect chain back into Canvas is still
// in flight. An empty origin (unparseable base URL) falls back to the
// form-absence check alone.
func loginSucceededJS(origin string) string {
	if origin == "" {
		return `!document.querySelector('#username')`
	}
	return `!document.querySelector('#username') && location.origin === ` + jsString(origin)
}

// canvasOrigin returns base's scheme://host, or "" when it can't be parsed.
func canvasOrigin(base string) string {
	u, err := url.Parse(base)
	if err != nil || u.Scheme == "" || u.Host == "" {
		return ""
	}
	return u.Scheme + "://" + u.Host
}

// interpretEngineChoiceResult turns selectNewQuizEngineJS's three-way string
// result into an error/no-error decision for CreateRandomQuiz's "select New
// Quizzes if prompted" step. Canvas doesn't always show the engine-choice
// dialog, so "no_dialog" is expected and not an error; "submitted" (radio
// clicked and the submit/continue control also found and clicked) is
// likewise success. Only "clicked_no_submit" — the radio was found and
// clicked, but no submit/continue button was found afterward — is a genuine
// error: silently tolerating it here (as an undifferentiated boolean used to)
// let execution fall straight into the unbounded WaitVisible(quizTitleSelector)
// that follows this step, hanging until CreateRandomQuiz's outer 240s budget
// expired with no clue this half-interacted dialog was the real cause — the
// exact failure shape (silently missed click -> unbounded downstream wait ->
// confusing timeout far from the real cause) the rest of this file's InstUI
// click fixes exist to eliminate. Any other/unrecognized value (including
// empty — e.g. under a test run mock that never populates chromedp.Evaluate's
// out-parameter) is treated permissively as a no-op success, matching this
// step's pre-existing tolerant behavior for "dialog absent".
func interpretEngineChoiceResult(outcome string) error {
	if outcome == "clicked_no_submit" {
		return fmt.Errorf("engine-choice dialog: radio selected but no submit/continue button found")
	}
	return nil
}

// bankTitleMatchesJS is true once the page heading equals title after the same
// whitespace folding collapseSpace applies in Go (runs of whitespace, including
// non-breaking spaces, become one space; JS \s lacks U+0085, so it is added),
// applied to BOTH sides, so a package title such as "Chapter\u00a01" matches
// its rendered heading however either is spelled.
func bankTitleMatchesJS(title string) string {
	return `(() => { const h = document.querySelector('h1'); return Boolean(h && ` + foldSpaceJS + `(h.innerText) === ` + foldSpaceJS + `(` + jsString(title) + `)); })()`
}

// foldSpaceJS is a JS function expression equivalent to collapseSpace.
const foldSpaceJS = `(s => s.replace(/[\s\u0085]+/g, ' ').trim())`

// bankListQuestionCountJS builds a JS expression for the total question
// count of the bank listed as primary - or, if not found, as fallback (same
// fallback semantics as clickBankRowJS) - read from the Item Banks list page.
// It evaluates to the integer count, or -1 when no row matches or the count
// cell isn't a number yet.
//
// The count comes from the list, not the bank detail page, because Canvas New
// Quizzes paginates the detail page at 50 questions per page (live check on
// a 76-question bank: 50 cards rendered, numbered 27..76, with page controls
// "1" and "2"), so counting rendered cards there can never reach a larger
// bank's true total. Each list row is a <tr> whose first cell holds a
// <button> with the bank name; the total sits in the column whose header
// text starts with "Questions", case-insensitively, so trailing screen-reader
// text like a sort label is tolerated (index 2 when the header can't be
// found). Row lookup uses the shared bankRowButtonFinderJS (body rows only), so a
// bank literally named "Questions" can't match the header button, and the cell must be digits and commas only
// (never a prefix parse). Matching is exact on whitespace-folded text (see foldSpaceJS), never
// substring, like clickBankRowJS and bankExistsJS: "Chapter 1" must not match
// "Chapter 11".
func bankListQuestionCountJS(primary, fallback string) string {
	return `(() => {
		const headerOf = ` + bankHeaderRowFnJS + `;
		let btn = ` + bankRowButtonFinderJS(jsString(primary)) + `;
		if (!btn && ` + jsString(fallback) + `) { btn = ` + bankRowButtonFinderJS(jsString(fallback)) + `; }
		if (!btn) { return -1; }
		const row = btn.closest('tr');
		let col = 2;
		const headRow = headerOf(row.closest('table'));
		if (headRow) {
			const idx = Array.from(headRow.children).findIndex(h => h.innerText.trim().toLowerCase().startsWith('questions'));
			if (idx >= 0) { col = idx; }
		}
		const cell = row.children[col];
		if (!cell) { return -1; }
		const text = cell.innerText.trim();
		if (!/^[\d,]+$/.test(text)) { return -1; }
		const n = parseInt(text.replace(/,/g, ''), 10);
		return Number.isNaN(n) ? -1 : n;
	})()`
}

// bankListCountMatchesJS builds the in-page poll predicate for
// pollBankItemCount: true once the bank's list-row question count equals
// count (see bankListQuestionCountJS).
func bankListCountMatchesJS(primary, fallback string, count int) string {
	return fmt.Sprintf("(%s) === %d", bankListQuestionCountJS(primary, fallback), count)
}

// textXPathInsensitive builds the case-insensitive text-match XPath
// expression used by the "add Item Bank to quiz" step in CreateRandomQuiz,
// which needs to WaitEnabled on the identical node before clicking it — see
// that step's doc comment for why the wait and click must resolve to exactly
// the same node.
func textXPathInsensitive(text string) string {
	lower := strings.ToLower(text)
	translate := "translate(normalize-space(), 'ABCDEFGHIJKLMNOPQRSTUVWXYZ', 'abcdefghijklmnopqrstuvwxyz')"
	return "//*[self::button or self::a or @role='button'][contains(" + translate + ", " + xpathString(lower) + ")]"
}

// clickJS returns a JS snippet that evaluates matchExpr (a JS expression
// yielding a single Element, or null/undefined on no match) and, if found,
// dispatches a real DOM .click() directly on it, instead of going through
// chromedp.Click's synthetic mouse-event hit-testing. Recorded live against
// Canvas's Instructure UI (InstUI) React components: a hit-test click at an
// InstUI control's computed center can silently miss (icon/facade wrappers,
// a checkbox visually covered by its own label) with no chromedp error and
// no visible effect — first diagnosed and fixed for the per-group "Edit Bank
// containing questions..." control (see clickEditBankGroupJS's doc comment
// below), generalized here so every other InstUI button/checkbox click in
// this file goes through the same, proven-reliable dispatch instead of each
// call site hand-rolling its own find-and-click snippet. Every clickJS-
// derived click site in this file routes its result through evaluateBool (or
// a clickCheck-style wrapper around it, e.g. renameBankUI's) and errors out
// on a miss — none pass a bare nil out-param and silently ignore it, since a
// silently-missed click is exactly the failure class this helper exists to
// catch (see docs/item-bank-import-flake.md).
func clickJS(matchExpr string) string {
	return `(() => {
		const target = ` + matchExpr + `;
		if (target) { target.click(); return true; }
		return false;
	})()`
}

// clickSelectorJS returns clickJS matching the first element found by a
// plain CSS selector — used both for a stable data-automation attribute
// (preferred wherever Canvas exposes one on an InstUI control; confirmed live
// for the create-bank submit button, since it is more robust than
// text-content matching to Canvas UI copy/wording changes) and other plain
// selectors with no such attribute, like the Item Bank actions popover
// trigger and its menu item.
func clickSelectorJS(selector string) string {
	return clickJS(`document.querySelector(` + jsString(selector) + `)`)
}

// checkCheckboxJS returns a JS snippet that ensures the checkbox matched by
// selector ends up checked, clicking it only if it isn't already, and
// returns its final .checked value — not just whether an element was found.
// A plain clickJS/clickSelectorJS .click() toggles a checkbox's state, so
// reusing either against a checkbox Canvas may already default to checked
// (the create-bank "Share with course" checkbox) could silently *uncheck* it
// while still reporting a clean "found" success; this checks state first so
// the same call is idempotent regardless of the checkbox's starting state.
// Kept as its own small helper rather than folded into clickSelectorJS/
// clickJS, since every other click site in this file genuinely wants an
// unconditional toggle-by-click and this one specifically must not.
func checkCheckboxJS(selector string) string {
	return `(() => {
		const target = document.querySelector(` + jsString(selector) + `);
		if (!target) return false;
		if (!target.checked) target.click();
		return target.checked;
	})()`
}

// clickTextJS returns clickJS matching the first element among tags (a list
// of tag names or compound CSS selectors, ORed together) whose trimmed
// innerText matches text — exact equality when exact is true, substring
// otherwise. Uses innerText (like every other JS helper in this file — see
// bankExistsJS, clickBankRowJS), not textContent: innerText excludes hidden
// and duplicate text, which is exactly what avoids a nested icon label
// duplicating text into an element's own textContent (recorded live:
// Canvas's top-level "Create Bank" button's textContent actually renders as
// "Create BankBank", which innerText.trim() does not reproduce). Substring
// matching is deliberately forgiving of that kind of artifact regardless.
func clickTextJS(tags []string, text string, exact bool) string {
	selector := strings.Join(tags, ",")
	cmp := "el.innerText.trim().includes(" + jsString(text) + ")"
	if exact {
		cmp = "el.innerText.trim() === " + jsString(text)
	}
	return clickJS(`Array.from(document.querySelectorAll(` + jsString(selector) + `)).find(el => ` + cmp + `)`)
}

// editBankActionJS clicks the Banks list row's "Edit bank {title}" action.
// It skips a row's first button (the bank-name control, see
// bankRowButtonFinderJS), so renaming "X" can't click the name button of a
// bank literally titled "Edit bank X".
func editBankActionJS(title string) string { return editBankActionNthJS(title, 0) }

// editBankActionNthJS clicks the nth (0-based) matching "Edit bank {title}"
// action, for lists holding identically named banks.
func editBankActionNthJS(title string, n int) string {
	return clickJS(`Array.from(document.querySelectorAll(` + jsString(strings.Join(buttonOrLinkTags, ",")) + `)).filter(el => {
			const tr = el.closest('tr');
			return ` + foldSpaceJS + `(el.innerText) === ` + foldSpaceJS + `(` + jsString("Edit bank "+title) + `) && !(tr && el === tr.querySelector('button'));
		})[` + strconv.Itoa(n) + `]`)
}

// clickTextInsensitiveJS is clickTextJS's case-insensitive-substring
// counterpart, matching among button/a/[role="button"] elements — the same
// element set textXPathInsensitive's XPath matched, kept for the InstUI
// controls (e.g. "Quiz/Survey", "Build", "Done") that render their
// clickable text with a case Canvas doesn't guarantee.
func clickTextInsensitiveJS(text string) string {
	lower := strings.ToLower(text)
	return clickJS(`Array.from(document.querySelectorAll('button,a,[role="button"]')).find(el => el.innerText.trim().toLowerCase().includes(` + jsString(lower) + `))`)
}

// clickXPathJS returns clickJS matching the first element found by
// document.evaluate(xpath, ...) — used where a click must land on exactly the
// same node a chromedp WaitEnabled/WaitVisible XPath expression already
// waited on (see importButtonXPath's use in Import() and the "add Item Bank
// to quiz" step in CreateRandomQuiz), so the two can't resolve to different
// elements in a dialog with more than one matching button.
func clickXPathJS(xpath string) string {
	return clickJS(`document.evaluate(` + jsString(xpath) + `, document, null, XPathResult.FIRST_ORDERED_NODE_TYPE, null).singleNodeValue`)
}

// clickEditBankGroupJS matches the per-group "Edit Bank containing questions
// N through M." control that appears on a bank group after it's added to a
// quiz. Recorded live: the "All / Random" button visible at the top of the
// panel is a separate *add more content* action (adds another bank/group),
// not this group's edit toggle — clicking it does not reach the "Randomly
// select questions" configuration this needs. It dispatches a JS .click()
// rather than chromedp.Click's real mouse-event dispatch: recorded live, a
// hit-test-based click at this element's computed center silently misses it
// (no panel opens, no error), while a direct .click() call reliably reaches
// its handler. Returns its own boolean success signal (found-and-clicked or
// not) so callers can go through evaluateBool and error out instead of
// silently no-oping on a selector miss.
const clickEditBankGroupJS = `(() => {
	const target = Array.from(document.querySelectorAll('[role="button"], button')).find(e => e.textContent.trim().startsWith('Edit Bank containing questions'));
	if (target) { target.click(); return true; }
	return false;
})()`

// clickRadioLabelJS clicks the <label> whose text matches (case-insensitive),
// via JS .click() rather than textXPathInsensitive's XPath. Instructure's
// radio buttons render their clickable text inside a <label>, not a
// button/a/[role=button] — the tag set textXPathInsensitive's XPath matches
// — so it never finds these controls at all. Returns its own boolean success
// signal so callers can go through evaluateBool and error out instead of
// silently no-oping on a selector miss.
func clickRadioLabelJS(text string) string {
	lower := strings.ToLower(text)
	return `(() => {
		const target = Array.from(document.querySelectorAll('label')).find(l => l.textContent.trim().toLowerCase().includes(` + jsString(lower) + `));
		if (target) { target.click(); return true; }
		return false;
	})()`
}

func quizExistsJS(title string) string {
	return `Array.from(document.querySelectorAll('a,button,[role="button"],h2,h3')).some(el => el.innerText.trim() === ` + jsString(title) + `)`
}

func randomGroupJS(bankName string, count int) string {
	return fmt.Sprintf(`(() => { const text = document.body.innerText.toLowerCase(); return text.includes(%q) && text.includes('random') && text.includes(%q); })()`, strings.ToLower(strings.TrimSpace(bankName)), fmt.Sprintf("%d", count))
}

// createBankSubmitSelector selects the create-bank dialog's submit button by
// its stable data-automation attribute (confirmed live), rather than by text
// content, so it isn't fragile to a future Canvas UI copy change. This is a
// different button from the top-level "Create Bank" list button that opens
// this dialog (clicked via clickTextJS, substring-matched) — see
// clickTextJS's doc comment for the textContent-duplication artifact
// confirmed live on that button, not this one.
const createBankSubmitSelector = `[data-automation="sdk-create-bank-button"]`

// shareWithCourseCheckboxSelector selects the create-bank dialog's "Share
// with course" checkbox — a distinct element from the "[role=dialog] input"
// selector the bank-NAME text field's own wait uses (that plain selector
// matches the name field first, since it comes first in document order), so
// this exists to give the checkbox's own wait/click sites a selector that
// unambiguously targets it.
const shareWithCourseCheckboxSelector = `[role=dialog] input[type=checkbox]`

// bankExistsJS builds a JS boolean expression: true when a body row of the
// Item Banks list has a name button equal to name (an already-quoted JS
// string literal). Uses bankRowButtonFinderJS, so a header button with the
// same text never counts.
func bankExistsJS(name string) string {
	return `Boolean(` + bankRowButtonFinderJS(name) + `)`
}

// bankSearchMarkerAttr flags the Banks page's search input once located by
// markBankSearchInputJS, so chromedp.Click/SendKeys can address it by a
// stable attribute (same technique as questionCountMarkerAttr).
const bankSearchMarkerAttr = "data-pdf2qti-bank-search"

// bankSearchSelector selects the input bankSearchMarkerAttr flagged.
const bankSearchSelector = `input[` + bankSearchMarkerAttr + `]`

const (
	// bankSearchLocateTimeout bounds the wait for the search box to render
	// (the Banks page's React content can still be hydrating after body-ready).
	bankSearchLocateTimeout = 10 * time.Second
	// bankSearchSettleTimeout bounds the wait for the typed term to land in
	// the input's value, i.e. for React to have accepted the input events.
	bankSearchSettleTimeout = 10 * time.Second
	// bankSearchNoBoxTimeout bounds the wait, after the search box fails to
	// appear, for positive evidence that the unfiltered list is one page.
	bankSearchNoBoxTimeout = 30 * time.Second
	// bankSearchWorstCase is the longest one searched list visit can take: the
	// box located only at the very end of the fallback wait (10s + 30s), then
	// typing (10s) and the filtered results (20s), then the stable-list check
	// of the uniqueness checks (20s), plus up to three typing attempts (3 x (5s + 6s) = 33s) = 123s.
	bankSearchWorstCase = bankSearchLocateTimeout + bankSearchNoBoxTimeout + bankSearchSettleTimeout + bankSearchAppliedTimeout + bankSearchSettledWait + bankSearchTypeAttempts*(bankSearchRemarkTimeout+bankSearchTypeTimeout)
	// bankSearchTypeAttempts, bankSearchRemarkTimeout and bankSearchTypeTimeout
	// bound typing into the search box: up to this many attempts, each
	// re-marking the input (it may have been remounted) and then clicking and
	// typing under a short deadline.
	bankSearchTypeAttempts  = 3
	bankSearchRemarkTimeout = 5 * time.Second
	bankSearchTypeTimeout   = 6 * time.Second
	// bankSearchAppliedTimeout bounds the wait for the list to re-render as
	// the filtered results. Live, results appear within a few seconds; the
	// bound is generous because the list's render time varies (see
	// docs/item-bank-import-flake.md) and a timeout here is not fatal.
	bankSearchAppliedTimeout = 20 * time.Second
)

// bankListPageSize is the Banks list's page size, 50 banks (live-observed);
// bankListPageSizeStr is the same for embedding in JS.
const bankListPageSizeStr = "50"

// bankNoResultsJS is true when the page shows the empty state of a search that
// matched nothing. Live-verified wording: the heading "No Results Found",
// followed by a note that the filter is set to "Courses" and can be adjusted to
// "Shared with Me". "No search results found" is accepted too; case is ignored.
const bankNoResultsJS = `/\bno (search )?results found\b/i.test(document.body.innerText)`

// markBankSearchInputJS finds the Banks page's search box and flags it with
// bankSearchMarkerAttr, returning true once found. Live-verified on the real
// page: it is a textbox whose accessible name is "Search Banks" (visible
// label "Bank"), so it is matched by placeholder, aria-label or label text
// containing "search banks" (case-insensitive), with a type=search input as
// the last resort. Inputs inside a dialog are never candidates. Any earlier
// flag is cleared first so exactly one input carries it.
func markBankSearchInputJS() string {
	return `(() => {
		document.querySelectorAll('input[` + bankSearchMarkerAttr + `]').forEach(i => i.removeAttribute('` + bankSearchMarkerAttr + `'));
		const inputs = Array.from(document.querySelectorAll('input')).filter(i => !i.closest('[role="dialog"]') && i.type !== 'checkbox' && i.type !== 'radio' && i.type !== 'hidden');
		const has = s => (s || '').toLowerCase().includes('search banks');
		const labelText = i => Array.from(i.labels || []).map(l => l.textContent).join(' ');
		const target = inputs.find(i => has(i.getAttribute('placeholder')))
			|| inputs.find(i => has(i.getAttribute('aria-label')))
			|| inputs.find(i => has(labelText(i)))
			|| inputs.find(i => i.type === 'search');
		if (!target) { return false; }
		target.setAttribute('` + bankSearchMarkerAttr + `', '1');
		return true;
	})()`
}

// bankSearchValueLenJS is the length of the flagged search input's current
// value, so the caller can backspace exactly that much before typing.
func bankSearchValueLenJS() string {
	return `(() => { const i = document.querySelector('` + bankSearchSelector + `'); return i ? Array.from(i.value).length : 0; })()`
}

// bankSearchValueIsJS is true once the flagged search input's value equals
// term exactly, i.e. the typed text has landed in the (React-controlled) input.
func bankSearchValueIsJS(term string) string {
	return `(() => {
		const i = document.querySelector('` + bankSearchSelector + `');
		return Boolean(i) && ` + foldSpaceJS + `(i.value) === ` + foldSpaceJS + `(` + jsString(term) + `);
	})()`
}

// bankSearchAppliedJS is true once the list shows the filtered results for
// term: the search input holds term AND either the "No Results Found" empty
// state is shown with zero bank rows (see bankNoResultsJS), or at least one and
// fewer than a full page (50) of body rows exist and every row's name button
// contains term (case-insensitively). With no marked search box at all, only
// bankSingleListPageJS evidence counts. Right after typing, the list can still show the old,
// unfiltered page, which this rejects; a full page of matches is rejected too,
// since matches may continue on later pages and uniqueness cannot be judged
// from it (a stale first page whose rows all happen to contain the term looks
// just like that). Body rows
// are scoped like bankRowButtonFinderJS (outside thead, not the header row).
func bankSearchAppliedJS(term string) string {
	return `(() => {
		const i = document.querySelector('` + bankSearchSelector + `');
		// No marked search box (the supported fallback for a list with no box):
		// the only acceptable evidence is a confirmed single page.
		if (!i) { return ` + bankSingleListPageJS + `; }
		if (` + foldSpaceJS + `(i.value) !== ` + foldSpaceJS + `(` + jsString(term) + `)) { return false; }
		const names = ` + bankBodyNameButtonsExpr + `;
		// The empty state counts only with zero bank rows, so a bank whose
		// title contains "No Results Found" cannot pass for it.
		if (names.length === 0 && ` + bankNoResultsJS + `) { return true; }
		const q = ` + foldSpaceJS + `(` + jsString(term) + `).toLowerCase();
		return names.length > 0 && names.length < ` + bankListPageSizeStr + ` && names.every(b => ` + foldSpaceJS + `(b.innerText).toLowerCase().includes(q));
	})()`
}

// bankBodyNameButtonsExpr is a JS expression for the name buttons of the
// list's body rows (scoped like bankRowButtonFinderJS).
const bankBodyNameButtonsExpr = `(() => {
		const headerOf = ` + bankHeaderRowFnJS + `;
		return Array.from(document.querySelectorAll('tr'))
			.filter(tr => !tr.closest('thead') && tr !== headerOf(tr.closest('table')))
			.map(tr => tr.querySelector('button'))
			.filter(Boolean);
	})()`

// bankSearchStableMS is how long the searched list must stay unchanged
// (same row names, input still equal to the term) before it counts as settled.
const bankSearchStableMS = "3000"

// bankSearchStableJS is a stateful poll predicate: it is true only once
// bankSearchAppliedJS has held with the exact same set of row names (or the
// same no-results state) for bankSearchStableMS, i.e. on reads about 3s
// apart. No Canvas completion signal for the filtered list is known, so this
// stability window is the mitigation against a list that renders in stages
// (a partial page passing before a duplicate row appears). The state lives on
// window, so it resets on every navigation, and on any change of rows or term.
func bankSearchStableJS(term string) string {
	return `(() => {
		if (!(` + bankSearchAppliedJS(term) + `)) { window.__pdf2qtiSearchStable = null; return false; }
		const sig = (` + bankBodyNameButtonsExpr + `.length === 0) ? '\u0000no-results' : ` + bankBodyNameButtonsExpr + `.map(b => b.innerText.trim()).join('\n');
		const now = Date.now();
		const s = window.__pdf2qtiSearchStable;
		if (!s || s.sig !== sig || s.term !== ` + jsString(term) + `) {
			window.__pdf2qtiSearchStable = {sig: sig, term: ` + jsString(term) + `, since: now};
			return false;
		}
		return now - s.since >= ` + bankSearchStableMS + `;
	})()`
}

// bankSingleListPageJS is true on positive evidence that the unfiltered list
// is a single page: the Banks table (the table whose header row has the Name
// and Questions columns, so skeleton rows or other tables on the page cannot
// satisfy it) has rendered with fewer than one page size (50) of body rows (a
// full page would mean more banks may be on later pages), or the page shows an
// explicit empty state. The empty-state wording is a guess, since the real
// page's has not been seen; the wait then simply runs out and reports an
// error. Body rows are scoped like bankRowButtonFinderJS.
const bankSingleListPageJS = `(() => {
	const headerOf = ` + bankHeaderRowFnJS + `;
	const heads = h => Array.from(h.children).map(c => c.innerText.trim().toLowerCase());
	const table = Array.from(document.querySelectorAll('table')).find(t => {
		const h = headerOf(t);
		return h && heads(h).includes('name') && heads(h).some(x => x.startsWith('questions'));
	});
	if (table) {
		const rows = Array.from(table.querySelectorAll('tr')).filter(tr => !tr.closest('thead') && tr !== headerOf(table));
		if (rows.length > 0) { return rows.length < ` + bankListPageSizeStr + `; }
	}
	return /\bno (item )?banks\b|\bdon['\u2019]t have any (item )?banks\b/i.test(document.body.innerText);
})()`

// bankSearchTerms returns the distinct, non-blank names (whitespace-trimmed),
// in order.
func bankSearchTerms(names ...string) []string {
	var terms []string
	seen := make(map[string]bool, len(names))
	for _, n := range names {
		n = strings.TrimSpace(n)
		if n == "" || seen[n] {
			continue
		}
		seen[n] = true
		terms = append(terms, n)
	}
	return terms
}

// bankSearchName picks the name to search for on the given (0-based) list
// visit: the requested name first, then, on later visits, alternating with
// the name Canvas gives the bank until it is renamed (expectedBankName). A
// retry loop that re-navigates calls this with an increasing visit count so a
// bank listed under the other name is eventually found, without one fixed
// short wait deciding the first name is missing.
func bankSearchName(bankName, expectedBankName string, visit int) string {
	terms := bankSearchTerms(bankName, expectedBankName)
	if len(terms) == 0 {
		return ""
	}
	return terms[visit%len(terms)]
}

// bankSearchTasks filters the Item Banks list through the page's search box.
// The list is paginated (50 banks per page (page size 50), sorted by name), so reading
// only the rendered first page misreports any bank on a later page as
// missing; searching for the bank's name brings it onto the page. Live
// behaviour (real Canvas page, a course with 59 banks): the list filters as
// you type with no Enter or button, results appear within a few seconds, an
// exact-name search lists the matching banks on one page, and "No search
// results found" is shown when nothing matches. Every bank-row lookup
// (bankExistsJS, clickBankRowJS, bankListQuestionCountJS) still matches the
// name exactly, so the search only narrows the list: a "Chapter 1" search
// that also lists "Chapter 12" never matches the latter.
//
// Run it right after a fresh navigation to the list (a navigation discards
// the filter, so each fresh navigation needs its own search). It waits for
// the box to render, focuses it, backspaces whatever the input already holds,
// types the term as real key events (setting .value directly would not update
// the React state), waits for the value to settle, and finally waits for the
// filtered results (bankSearchAppliedJS) so a following one-shot row read or
// click cannot land on the still-unfiltered first page. That last wait is not
// fatal when it times out: Canvas's matching rules are not documented, so the
// caller's own polled exact-match checks decide.
//
// If no search box appears (a course with zero banks may render none) the
// unfiltered list is used only on positive evidence that it is a single page
// (bankSingleListPageJS: rendered with fewer than a full page of rows, or an
// explicit empty state). Otherwise it keeps waiting, then returns an error:
// the bank could be on a page that is never read.
func bankSearchTasks(name string) chromedp.Action[chromedp.Void] {
	term := strings.TrimSpace(name)
	return func(ctx context.Context, t *chromedp.Target) (chromedp.Void, error) {
		if term == "" {
			return chromedp.Void{}, nil
		}
		fail := func(err error) (chromedp.Void, error) {
			return chromedp.Void{}, fmt.Errorf("search Item Banks for %q: %w", term, err)
		}
		if _, err := chromedp.Poll[chromedp.Void](markBankSearchInputJS(), chromedp.WithPollingTimeout(bankSearchLocateTimeout))(ctx, t); err != nil {
			if !isTimeoutLike(err) || ctx.Err() != nil {
				return fail(err)
			}
			// Not found yet. Keep waiting for EITHER the box (it can appear
			// late, even with a full page rendered) OR positive evidence that
			// the unfiltered list is a single page; fail rather than risk a
			// bank sitting on a page never read.
			either := `(` + markBankSearchInputJS() + `) || (` + bankSingleListPageJS + `)`
			if _, waitErr := chromedp.Poll[chromedp.Void](either, chromedp.WithPollingTimeout(bankSearchNoBoxTimeout))(ctx, t); waitErr != nil {
				return fail(fmt.Errorf("search box not found and the list is not confirmed to be a single page: %w", waitErr))
			}
			hasBox, evalErr := chromedp.Evaluate[bool](`Boolean(document.querySelector('`+bankSearchSelector+`'))`)(ctx, t)
			if evalErr != nil {
				return fail(evalErr)
			}
			if !hasBox {
				return chromedp.Void{}, nil
			}
		}
		if err := typeBankSearchTerm(ctx, t, term); err != nil {
			return fail(err)
		}
		if _, err := chromedp.Poll[chromedp.Void](bankSearchValueIsJS(term), chromedp.WithPollingTimeout(bankSearchSettleTimeout))(ctx, t); err != nil {
			return fail(err)
		}
		if _, err := chromedp.Poll[chromedp.Void](bankSearchAppliedJS(term), chromedp.WithPollingTimeout(bankSearchAppliedTimeout))(ctx, t); err != nil && (!isTimeoutLike(err) || ctx.Err() != nil) {
			return fail(err)
		}
		return chromedp.Void{}, nil
	}
}

// typeBankSearchTerm focuses the flagged search input and types term into it.
// Click and SendKeys wait for the input's selector with no deadline of their
// own, and a React remount can drop the marker (the node is replaced), which
// would hang them for the whole context. So each attempt re-marks the input
// first and runs the interaction under a short deadline, retrying a bounded
// number of times on a timeout.
func typeBankSearchTerm(ctx context.Context, t *chromedp.Target, term string) error {
	return typeSearchTerm(ctx, t, term, markBankSearchInputJS())
}

// typeSearchTerm is typeBankSearchTerm for any search box: markJS flags the
// input (with bankSearchMarkerAttr) on each attempt, so the Banks page and the
// quiz builder's picker dialog share the typing logic.
func typeSearchTerm(ctx context.Context, t *chromedp.Target, term, markJS string) error {
	var err error
	for range bankSearchTypeAttempts {
		if err = typeSearchTermOnce(ctx, t, term, markJS); err == nil {
			return nil
		}
		if !isTimeoutLike(err) || ctx.Err() != nil {
			return err
		}
	}
	return err
}

func typeSearchTermOnce(ctx context.Context, t *chromedp.Target, term, markJS string) error {
	if _, err := chromedp.Poll[chromedp.Void](markJS, chromedp.WithPollingTimeout(bankSearchRemarkTimeout))(ctx, t); err != nil {
		return err
	}
	current, err := chromedp.Evaluate[int](bankSearchValueLenJS())(ctx, t)
	if err != nil {
		return err
	}
	actx, cancel := context.WithTimeout(ctx, bankSearchTypeTimeout)
	defer cancel()
	// chromedp.Click, not JS dispatch: SendKeys needs real focus (same as the
	// other React inputs filled in this file). The term is typed
	// whitespace-folded: key events cannot type a non-breaking space (it is
	// dropped), and every comparison folds both sides.
	steps := chromedp.Steps(
		chromedp.Click(chromedp.CSS(bankSearchSelector)),
		chromedp.SendKeys(chromedp.CSS(bankSearchSelector), kb.End+strings.Repeat(kb.Backspace, current)+collapseSpace(term)),
	)
	_, err = steps(actx, t)
	return err
}

// bankExistsNowJS is bankExistsJS as a one-shot read of an already settled
// list (a distinct expression, so a caller can tell it from the polled one).
func bankExistsNowJS(name string) string {
	return `!!(` + bankExistsJS(name) + `)`
}

func jsString(s string) string { return fmt.Sprintf("%q", s) }

func xpathString(s string) string {
	if !strings.Contains(s, "'") {
		return "'" + s + "'"
	}
	if !strings.Contains(s, `"`) {
		return `"` + s + `"`
	}
	parts := strings.Split(s, "'")
	quoted := make([]string, 0, len(parts)*2)
	for n, part := range parts {
		if part != "" {
			quoted = append(quoted, "'"+part+"'")
		}
		if n < len(parts)-1 {
			quoted = append(quoted, `"'"`)
		}
	}
	return "concat(" + strings.Join(quoted, ",") + ")"
}

// capture adapts a value-returning chromedp action to the void-only
// chromedpRun seam: it runs a and stores its result in *out, preserving the
// out-parameter style the pre-generic chromedp API used. Under a mocked run
// the action never executes, so *out stays at its zero value — the same
// reason the evalBool-style test hooks exist.
func capture[T any](a chromedp.Action[T], out *T) chromedp.Action[chromedp.Void] {
	return func(ctx context.Context, t *chromedp.Target) (chromedp.Void, error) {
		v, err := a(ctx, t)
		if err != nil {
			return chromedp.Void{}, err
		}
		*out = v
		return chromedp.Void{}, nil
	}
}

// evaluateInto evaluates js and stores the decoded result in *out. Like the
// old Evaluate(js, &out), a JS null/undefined result for a non-nilable T is
// returned as chromedp.ErrJSNull / chromedp.ErrJSUndefined.
func evaluateInto[T any](js string, out *T) chromedp.Action[chromedp.Void] {
	return capture(chromedp.Evaluate[T](js), out)
}

// clickBankRowAction clicks the bank row, failing with errBankRowNotFound when
// the row is absent.
func clickBankRowAction(bankName, expectedBankName string) chromedp.Action[chromedp.Void] {
	return func(ctx context.Context, t *chromedp.Target) (chromedp.Void, error) {
		clicked, err := chromedp.Evaluate[bool](clickBankRowJS(bankName, expectedBankName))(ctx, t)
		if err != nil {
			return chromedp.Void{}, err
		}
		if !clicked {
			return chromedp.Void{}, fmt.Errorf("%w: %q", errBankRowNotFound, bankName)
		}
		return chromedp.Void{}, nil
	}
}

// bankDetailRouteJS is true once the page is on a bank's detail route
// (/banks/<id>), as opposed to the bare Item Banks list (/banks).
const bankDetailRouteJS = `/\/banks\/[^\/?#]+/.test(location.pathname)`

// waitBankRowReady polls (up to timeout) for the Item Banks list row of
// bankName, or expectedBankName as a fallback, to be rendered with a readable
// question count. Callers treat a timeout as "proceed to the read anyway",
// which then reports the row as missing the same way it always did.
func waitBankRowReady(bankName, expectedBankName string, timeout time.Duration) chromedp.Action[chromedp.Void] {
	return chromedp.Poll[chromedp.Void]("("+bankListQuestionCountJS(bankName, expectedBankName)+") >= 0", chromedp.WithPollingTimeout(timeout))
}

// radioLabelPresentJS is true when a <label> containing text (case-insensitive)
// exists - the presence condition clickRadioLabelJS needs before it can click.
func radioLabelPresentJS(text string) string {
	return `Array.from(document.querySelectorAll('label')).some(l => l.textContent.trim().toLowerCase().includes(` + jsString(strings.ToLower(text)) + `))`
}

// dialogClosedJS is true once no dialog is open - the signal that a dialog's
// submit (create bank, rename bank) was accepted. Polled with a bounded timeout
// rather than WaitNotPresent so a dialog that stays open (e.g. a validation
// error) fails within 15s instead of the whole outer budget.
const dialogClosedJS = `!document.querySelector("[role=dialog]")`
