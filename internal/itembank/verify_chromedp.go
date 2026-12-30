package itembank

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/chromedp/cdproto/cdp"
	"github.com/chromedp/cdproto/network"
	"github.com/chromedp/chromedp"
)

// How Canvas serves a bank's questions (observed live): opening
// <base>/courses/<course>/banks/<bank id> makes the page itself fetch
//
//	GET https://<quiz-api host>/api/banks/<bank id>/bank_entries/search?page=1
//
// and answer JSON ({"total": N, "entries": [...]}, 50 entries per page). The
// verifier takes that response out of the browser's own network traffic
// (Network domain events, the body read after loadingFinished); it never reads
// a token and never makes a request of its own. More pages come from the
// page's numbered pagination buttons, whose clicks make the page fetch
// page=2, 3, and so on.
const (
	// bankEntriesPathSuffix ends the URL path of the search request; the host
	// is never matched.
	bankEntriesPathSuffix = "/bank_entries/search"
	// bankEntriesPageTimeout bounds the wait for one page's response.
	bankEntriesPageTimeout = 60 * time.Second
	// bankEntriesPollInterval is how often a wait looks for a captured page.
	bankEntriesPollInterval = 25 * time.Millisecond
)

// entriesCapture collects the bank-entries responses a page makes, by page
// number, from the browser's network events.
type entriesCapture struct {
	bankID   string
	mu       sync.Mutex
	session  cdp.Session
	cancel   context.CancelFunc
	requests map[network.RequestID]int
	finished map[network.RequestID]bool
	pages    map[int]capturedEntries
}

type capturedEntries struct {
	body []byte
	err  error
}

func newEntriesCapture(bankID string) *entriesCapture {
	return &entriesCapture{
		bankID:   bankID,
		requests: map[network.RequestID]int{},
		finished: map[network.RequestID]bool{},
		pages:    map[int]capturedEntries{},
	}
}

// attach enables the Network domain and starts collecting. It must run before
// the navigation whose requests it should see.
func (c *entriesCapture) attach(ctx context.Context, t *chromedp.Target) (chromedp.Void, error) {
	if _, err := cdp.Call(ctx, t, network.Enable, network.EnableParams{}); err != nil {
		return chromedp.Void{}, fmt.Errorf("enable network events: %w", err)
	}
	cctx, cancel := context.WithCancel(ctx)
	c.mu.Lock()
	c.session, c.cancel = t, cancel
	c.mu.Unlock()
	responses := cdp.Events(cctx, t, network.ResponseReceived)
	finished := cdp.Events(cctx, t, network.LoadingFinished)
	failed := cdp.Events(cctx, t, network.LoadingFailed)
	go func() {
		for ev, err := range responses {
			if err != nil {
				return
			}
			c.onResponse(cctx, &ev)
		}
	}()
	go func() {
		for ev, err := range finished {
			if err != nil {
				return
			}
			c.onFinished(cctx, ev.RequestID)
		}
	}()
	go func() {
		for ev, err := range failed {
			if err != nil {
				return
			}
			c.onFailed(&ev)
		}
	}()
	return chromedp.Void{}, nil
}

func (c *entriesCapture) stop() {
	c.mu.Lock()
	cancel := c.cancel
	c.mu.Unlock()
	if cancel != nil {
		cancel()
	}
}

// entriesPage returns the page number a search request is for, or ok=false
// when rawURL is not a bank-entries search of the bank bankID.
func entriesPage(rawURL, bankID string) (page int, ok bool) {
	u, err := url.Parse(rawURL)
	if err != nil || !strings.HasSuffix(u.Path, "/banks/"+bankID+bankEntriesPathSuffix) {
		return 0, false
	}
	page = 1
	if p, err := strconv.Atoi(u.Query().Get("page")); err == nil && p > 0 {
		page = p
	}
	return page, true
}

func (c *entriesCapture) onResponse(ctx context.Context, ev *network.EventResponseReceived) {
	// The API is on another host, so the browser first sends a CORS preflight
	// to the same URL unless one is cached. It is answered 200 without a body.
	if ev.Response == nil || (ev.Type != network.ResourceTypeFetch && ev.Type != network.ResourceTypeXHR) {
		return
	}
	page, ok := entriesPage(ev.Response.URL, c.bankID)
	if !ok {
		return
	}
	if ev.Response.Status < 200 || ev.Response.Status > 299 {
		c.mu.Lock()
		c.pages[page] = capturedEntries{err: fmt.Errorf("the bank entries request for page %d was answered with HTTP %d", page, ev.Response.Status)}
		c.mu.Unlock()
		return
	}
	c.mu.Lock()
	c.requests[ev.RequestID] = page
	done := c.finished[ev.RequestID]
	c.mu.Unlock()
	if done {
		c.fetch(ctx, ev.RequestID, page)
	}
}

func (c *entriesCapture) onFinished(ctx context.Context, id network.RequestID) {
	c.mu.Lock()
	c.finished[id] = true
	page, known := c.requests[id]
	c.mu.Unlock()
	if known {
		c.fetch(ctx, id, page)
	}
}

func (c *entriesCapture) onFailed(ev *network.EventLoadingFailed) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if page, ok := c.requests[ev.RequestID]; ok {
		c.pages[page] = capturedEntries{err: fmt.Errorf("the bank entries request for page %d failed: %s", page, ev.ErrorText)}
	}
}

// fetch reads a finished response's body.
func (c *entriesCapture) fetch(ctx context.Context, id network.RequestID, page int) {
	c.mu.Lock()
	session := c.session
	c.mu.Unlock()
	res, err := cdp.Call(ctx, session, network.GetResponseBody, network.GetResponseBodyParams{RequestID: id})
	c.mu.Lock()
	defer c.mu.Unlock()
	if err != nil {
		c.pages[page] = capturedEntries{err: fmt.Errorf("read the bank entries response for page %d: %w", page, err)}
		return
	}
	c.pages[page] = capturedEntries{body: res.Body}
}

// wait returns the body captured for page, waiting up to timeout.
func (c *entriesCapture) wait(ctx context.Context, page int, timeout time.Duration) ([]byte, error) {
	timer := time.NewTimer(timeout)
	defer timer.Stop()
	ticker := time.NewTicker(bankEntriesPollInterval)
	defer ticker.Stop()
	for {
		c.mu.Lock()
		got, ok := c.pages[page]
		c.mu.Unlock()
		if ok {
			return got.body, got.err
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-timer.C:
			return nil, fmt.Errorf("page %d of the bank's questions did not load within %s", page, timeout)
		case <-ticker.C:
		}
	}
}

// clickPageButtonJS clicks the pagination button for page n: the button whose
// last line of text is the number, inside a navigation landmark when the page
// has one. It clicks nothing (false) when there is none or the choice is
// ambiguous.
func clickPageButtonJS(n int) string {
	return `(() => {
		const want = '` + strconv.Itoa(n) + `';
		const last = b => (b.innerText || '').split('\n').map(s => s.trim()).filter(Boolean).pop();
		const all = Array.from(document.querySelectorAll('button')).filter(b => last(b) === want && !b.disabled);
		const landmark = '[role="navigation"], nav, [data-cid="Pagination"]';
		const inNav = all.filter(b => b.closest(landmark));
		// A page with a navigation landmark paginates inside it: a matching
		// button elsewhere is not a page button. Without any landmark, every
		// matching button is a candidate.
		const pick = inNav.length > 0 ? inNav : (document.querySelector(landmark) ? [] : all);
		if (pick.length !== 1) { return false; }
		pick[0].click();
		return true;
	})()`
}

// readBankEntries opens a bank's detail page and returns every question the
// page loads, following the numbered pagination.
func readBankEntries(ctx context.Context, run chromedpRun, detailURL string) ([]Question, error) {
	bankID := bankIDFromURL(detailURL)
	if bankID == "" {
		return nil, fmt.Errorf("no bank id in %q", detailURL)
	}
	// Finding the bank by name leaves its page open, still fetching the same
	// questions. The navigation below drops that response's body, so it would be
	// seen but unreadable (observed live). Leave the page before collecting.
	setStep(ctx, "leaving the bank list before reading the bank")
	if err := run(ctx, chromedp.Navigate("about:blank")); err != nil {
		return nil, fmt.Errorf("leave the bank list: %w", err)
	}
	capture := newEntriesCapture(bankID)
	defer capture.stop()
	setStep(ctx, "starting to read the bank's questions")
	if err := run(ctx, capture.attach); err != nil {
		return nil, err
	}
	setStep(ctx, "opening the bank to read its questions")
	if err := run(ctx, chromedp.Navigate(detailURL), chromedp.WaitReady(chromedp.CSS("body"))); err != nil {
		return nil, fmt.Errorf("open the bank: %w", err)
	}
	setStep(ctx, "waiting for the bank's first page of questions")
	body, err := capture.wait(ctx, 1, bankEntriesPageTimeout)
	if err != nil {
		return nil, err
	}
	total, questions, err := ParseBankEntries(body)
	if err != nil {
		return nil, err
	}
	// The bank can hold far more than the package (append mode), and the
	// automatic budget was sized before its count was known.
	raiseBudget(ctx, verifyBudget(total))
	pageSize := len(questions)
	if pageSize == 0 && total > 0 {
		return nil, fmt.Errorf("the bank holds %d questions but Canvas returned none on its first page", total)
	}
	more, err := readFurtherPages(ctx, run, capture, total, pageSize)
	if err != nil {
		return nil, err
	}
	questions = append(questions, more...)
	if len(questions) != total {
		return nil, fmt.Errorf("the bank holds %d questions but %d were read", total, len(questions))
	}
	return questions, nil
}

// readFurtherPages clicks through the numbered pagination (pages 2 and on) and
// returns the questions of those pages.
func readFurtherPages(ctx context.Context, run chromedpRun, capture *entriesCapture, total, pageSize int) ([]Question, error) {
	if pageSize == 0 {
		return nil, nil
	}
	pages := (total + pageSize - 1) / pageSize
	var questions []Question
	for page := 2; page <= pages; page++ {
		setStep(ctx, fmt.Sprintf("reading page %d of %d of the bank's questions", page, pages))
		clicked, err := evaluatePollBoolViaRun(ctx, run, clickPageButtonJS(page), 15*time.Second)
		if err != nil {
			return nil, fmt.Errorf("go to page %d of the bank's questions: %w", page, err)
		}
		if !clicked {
			return nil, fmt.Errorf("the bank has %d questions on %d pages but page %d has no single numbered pagination button to click", total, pages, page)
		}
		body, err := capture.wait(ctx, page, bankEntriesPageTimeout)
		if err != nil {
			return nil, err
		}
		_, more, err := ParseBankEntries(body)
		if err != nil {
			return nil, err
		}
		questions = append(questions, more...)
	}
	return questions, nil
}

// liveBank is what reading a bank in Canvas produced.
type liveBank struct {
	URL       string
	ID        string
	Questions []Question
}

// verifyBudget is the automatic budget of one verification: finding the bank
// (one searched list visit at its worst), then up to 60s per page of 50
// questions plus the page navigation.
func verifyBudget(questions int) time.Duration {
	pages := max(1, (questions+49)/50)
	return 120*time.Second + bankSearchWorstCase + time.Duration(pages)*(bankEntriesPageTimeout+30*time.Second)
}

// VerifyBank reads the bank named in req from Canvas, changing nothing, and
// compares its questions with the QTI package: count, type, stem, every choice
// and the answer key. Differences are returned in the result (see
// VerifyResult.Err); an error means the comparison could not be made.
func (c ChromedpImporter) VerifyBank(ctx context.Context, req *VerifyRequest) (result VerifyResult, err error) { //nolint:gocritic // ChromedpImporter is passed by value throughout this file
	if req == nil {
		return VerifyResult{}, errors.New("verify request is required")
	}
	if err := ValidateTimeout(req.Timeout); err != nil {
		return VerifyResult{}, err
	}
	name, err := NormalizeBankName(req.BankName)
	if err != nil {
		return VerifyResult{}, err
	}
	if name == "" {
		return VerifyResult{}, errors.New("item bank name is required")
	}
	req = &VerifyRequest{
		BaseURL: req.BaseURL, BrowserURL: req.BrowserURL, ChromeProfileDir: req.ChromeProfileDir,
		Username: req.Username, Password: req.Password, CourseID: req.CourseID, BankName: name,
		BankID: req.BankID, Package: req.Package, Append: req.Append, ExpectedQuestions: req.ExpectedQuestions, Timeout: req.Timeout,
	}
	ctx, tracker := withStepTracker(ctx)
	ctx, cancel := withRunTimeout(ctx, req.Timeout)
	defer cancel()
	defer func() { err = finishRun(ctx, tracker, req.Timeout, readOnlyTimeoutAdvice, err) }()
	setStep(ctx, "reading the package")
	pkg, err := ReadPackage(req.Package)
	if err != nil {
		return VerifyResult{}, err
	}
	// Reading the package can use up the whole limit: say so while the step is
	// still the one that ran out of time, not the browser step set below.
	if deadlinePassed(ctx) {
		return VerifyResult{}, context.DeadlineExceeded
	}
	if len(pkg.Questions) == 0 {
		return VerifyResult{}, fmt.Errorf("package %q contains no questions", req.Package)
	}
	if req.ExpectedQuestions > 0 && len(pkg.Questions) != req.ExpectedQuestions {
		return VerifyResult{}, fmt.Errorf("package %q: the import counts %d question items but %d were read for verification", req.Package, req.ExpectedQuestions, len(pkg.Questions))
	}
	setStep(ctx, "starting the browser")
	read := c.liveBank
	if read == nil {
		read = c.readLiveBank
	}
	live, err := read(ctx, req, len(pkg.Questions))
	if err != nil {
		return VerifyResult{}, err
	}
	diffs, warnings := Compare(pkg.Questions, live.Questions, req.Append)
	return VerifyResult{
		BankURL: live.URL, BankID: live.ID,
		PackageQuestions: len(pkg.Questions), LiveQuestions: len(live.Questions),
		Differences: diffs, Warnings: warnings,
	}, nil
}

// readLiveBank drives the browser: it finds the bank (by id when known, else by
// exact name through the searched list) and reads its questions.
func (c ChromedpImporter) readLiveBank(ctx context.Context, req *VerifyRequest, expected int) (bank liveBank, err error) { //nolint:gocritic // ChromedpImporter is passed by value throughout this file
	banksURL, err := canvasURL(req.BaseURL, req.CourseID, "/banks")
	if err != nil {
		return liveBank{}, err
	}
	browser, cancel, err := newBrowserContext(ctx, req.BrowserURL, req.ChromeProfileDir)
	if err != nil {
		return liveBank{}, err
	}
	defer cancel()
	browser, workCancel := withGrowingBudget(browser, quizBudget(req.Timeout, verifyBudget(expected)))
	defer workCancel()
	defer func() { err = budgetError(browser, err) }()
	run := c.run
	if run == nil {
		run = chromedp.Do
	}
	if err := startSession(browser, run); err != nil {
		return liveBank{}, err
	}
	if req.BrowserURL == "" {
		if err := c.ensureSession(browser, run, req.BaseURL, req.Username, req.Password); err != nil {
			return liveBank{}, err
		}
	}
	bankID := req.BankID
	if bankID == "" {
		setStep(browser, "searching the Banks list for "+req.BankName)
		if err := run(browser, chromedp.Navigate(banksURL), chromedp.WaitReady(chromedp.CSS("body")), bankSearchTasks(req.BankName)); err != nil {
			return liveBank{}, fmt.Errorf("open Item Banks: %w", err)
		}
		poll := func(ctx context.Context, js string, d time.Duration) (bool, error) {
			return c.evaluatePollBool(ctx, run, js, d)
		}
		check := func(ctx context.Context, js string) (bool, error) { return c.evaluateBool(ctx, run, js) }
		setStep(browser, "opening bank "+req.BankName)
		if err := openUniqueBank(browser, run, poll, check, req.BankName, ""); err != nil {
			return liveBank{}, fmt.Errorf("find Item Bank %q: %w", req.BankName, err)
		}
		if bankID, err = openedBankID(browser, run); err != nil {
			return liveBank{}, fmt.Errorf("read the opened bank's id: %w", err)
		}
	}
	detailURL, err := canvasURL(req.BaseURL, req.CourseID, "/banks/"+url.PathEscape(bankID))
	if err != nil {
		return liveBank{}, err
	}
	questions, err := readBankEntries(browser, run, detailURL)
	if err != nil {
		return liveBank{}, err
	}
	return liveBank{URL: detailURL, ID: bankID, Questions: questions}, nil
}
