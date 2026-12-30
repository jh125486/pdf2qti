// Whitebox tests for the multi-bank quiz builder: the order of its steps, which
// group it edits and what it reports when it fails part-way.
package itembank

import (
	"cmp"
	"context"
	"errors"
	"slices"
	"strconv"
	"strings"
	"testing"
	"testing/synctest"

	"github.com/chromedp/chromedp"
)

const testQuizURL = "https://canvas.example.edu/courses/7/assignments/3?display=full_width"

// quizHarness drives CreateQuiz against mocks and records what it did.
type quizHarness struct {
	runCalls int
	failAt   int // fails this (non-focus) run call
	// js records every expression sent through the evalBool hook, in order.
	js []string
	// opened lists the groups whose editor was opened (0-based), in order.
	opened []int
	// sourceOf maps a group position to the bank it draws from.
	sourceOf map[int]string
	// draws are what the quiz's groups show once configured, in order.
	draws []QuizDraw
	// failStep fails every run call made while this step is current.
	failStep string
	// stateReads counts the group editors read.
	stateReads int
	// locationErr fails reading the quiz URL.
	locationErr error
	// failOn fails (false, nil) the hook call whose JS contains this text.
	failOn string
	// errOn fails (with an error) the hook call whose JS contains this text.
	errOn string
	// errNth, when positive, fails only the nth hook call matching errOn.
	errNth int
	// errMsg is the error errOn returns (default "result unreadable").
	errMsg  string
	errSeen int
	// cancelAt cancels the run's context, through cancel, when a run call is
	// made while this step is current.
	cancelAt string
	cancel   context.CancelFunc
}

func (h *quizHarness) importer() ChromedpImporter { //nolint:gocyclo // one mock standing in for the whole browser
	var last = -1
	return ChromedpImporter{
		bankNameCount: oneBankNamed,
		run: func(ctx context.Context, actions ...chromedp.Action[chromedp.Void]) error {
			if isFocusCall(actions) {
				return nil
			}
			if h.cancelAt != "" && stepOf(ctx) == h.cancelAt {
				h.cancel()
			}
			if h.failStep != "" && stepOf(ctx) == h.failStep {
				return errors.New("browser failed")
			}
			h.runCalls++
			if h.failAt != 0 && h.runCalls == h.failAt {
				return errors.New("browser failed")
			}
			return nil
		},
		groupState: func(_ context.Context, k int) (groupState, error) {
			h.stateReads++
			if k >= len(h.draws) {
				return groupState{}, nil
			}
			return groupState{Source: h.draws[k].BankName, Random: true, Count: strconv.Itoa(h.draws[k].Count)}, nil
		},
		quizLocation: func(context.Context) (string, error) {
			if h.locationErr != nil {
				return "", h.locationErr
			}
			return testQuizURL, nil
		},
		quizExists: func(context.Context, string) (bool, error) { return false, nil },
		evalBool: func(_ context.Context, js string) (bool, error) {
			h.js = append(h.js, js)
			if h.errOn != "" && strings.Contains(js, h.errOn) {
				h.errSeen++
				if h.errNth == 0 || h.errSeen == h.errNth {
					return false, errors.New(cmp.Or(h.errMsg, "result unreadable"))
				}
			}
			if h.failOn != "" && strings.Contains(js, h.failOn) {
				return false, nil
			}
			for k := range 8 {
				if js == clickGroupEditJS(k) {
					last = k
					h.opened = append(h.opened, k)
				}
			}
			if strings.Contains(js, "const findSource") && strings.Contains(js, "fold(input.value) ===") {
				// The Source bank check: it embeds exactly one bank name.
				for pos, bank := range h.sourceOf {
					if pos == last && js == sourceBankIsJS(bank) {
						return true, nil
					}
				}
				return false, nil
			}
			return true, nil
		},
	}
}

func multiReq(draws ...QuizDraw) *MultiQuizRequest {
	return &MultiQuizRequest{BaseURL: "https://canvas.example.edu", BrowserURL: "http://127.0.0.1:9222", CourseID: "7", Title: "Practice Mix", Draws: draws}
}

// pickedBanks returns the bank names the picker was asked for, in order.
func (h *quizHarness) pickedBanks(names ...string) []string {
	var picked []string
	for _, js := range h.js {
		for _, n := range names {
			if strings.HasPrefix(js, "(function pickerChoose()") && strings.Contains(js, "state("+jsString(n)+")") {
				picked = append(picked, n)
			}
		}
	}
	return picked
}

func TestChromedpImporterCreateQuiz_Table(t *testing.T) { //nolint:gocyclo // table covers the multi-bank state machine
	t.Parallel()
	alpha, beta, gamma := QuizDraw{"Alpha Bank", 3}, QuizDraw{"Beta Bank", 3}, QuizDraw{"Gamma Bank", 5}
	sources := func(names ...string) map[int]string {
		m := map[int]string{}
		for i, n := range names {
			m[i] = n
		}
		return m
	}
	for _, tt := range []struct {
		name        string
		draws       []QuizDraw
		sourceOf    map[int]string
		failAt      int
		failOn      string
		errOn       string
		errNth      int
		errMsg      string
		cancelAt    string
		wantMayBe   []string
		wantErr     string
		wantAdded   []string
		wantNotConf []string
		locationErr error
		wantURL     string
		failStep    string
		wantURLInEr bool
		wantCalls   int
		wantOpened  []int
		wantTotal   int
	}{
		{name: "two banks in order", draws: []QuizDraw{alpha, beta}, sourceOf: sources("Alpha Bank", "Beta Bank"), wantCalls: 24, wantOpened: []int{0, 1}, wantTotal: 6},
		{name: "three banks in order", draws: []QuizDraw{alpha, beta, gamma}, sourceOf: sources("Alpha Bank", "Beta Bank", "Gamma Bank"), wantCalls: 32, wantOpened: []int{0, 1, 2}, wantTotal: 11},
		{name: "second bank fails: the first stays added and the URL is reported", draws: []QuizDraw{alpha, beta}, sourceOf: sources("Alpha Bank", "Beta Bank"),
			failOn: `state("Beta Bank")`, wantErr: "select Item Bank \"Beta Bank\"", wantAdded: []string{"Alpha Bank"}, wantURLInEr: true, wantOpened: []int{0}},
		{name: "first bank fails: nothing added but the quiz exists", draws: []QuizDraw{alpha, beta}, sourceOf: sources("Alpha Bank", "Beta Bank"),
			failOn: `state("Alpha Bank")`, wantErr: "select Item Bank \"Alpha Bank\"", wantAdded: nil, wantURLInEr: true},
		{name: "browser failure during the second bank", draws: []QuizDraw{alpha, beta}, sourceOf: sources("Alpha Bank", "Beta Bank"),
			failAt: 20, wantErr: "browser failed", wantAdded: []string{"Alpha Bank"}, wantNotConf: []string{"Beta Bank"}, wantURLInEr: true},
		{name: "a failed group-count check is retried from a fresh page", draws: []QuizDraw{alpha, beta}, sourceOf: sources("Alpha Bank", "Beta Bank"),
			failAt: 24, wantCalls: 26, wantTotal: 6, wantOpened: []int{0, 1}},
		{name: "no group has the wanted source bank", draws: []QuizDraw{alpha, beta}, sourceOf: sources("Alpha Bank", "Other Bank"),
			wantErr: `"Beta Bank" as its Source bank`, wantAdded: []string{"Alpha Bank"}, wantNotConf: []string{"Beta Bank"}, wantURLInEr: true},
		{name: "the picker does not close after the bank was added", draws: []QuizDraw{alpha, beta}, sourceOf: sources("Alpha Bank", "Beta Bank"),
			failStep: `return to quiz "Alpha Bank"`, wantErr: "browser failed", wantNotConf: []string{"Alpha Bank"}, wantURLInEr: true},
		{name: "the URL cannot be read after Build: the quiz may exist, URL unknown", draws: []QuizDraw{alpha}, sourceOf: sources("Alpha Bank"),
			locationErr: errors.New("location unavailable"), wantErr: "URL unknown", wantURLInEr: true, wantURL: "-"},
		{name: "the wait after Build fails: the URL is still read", draws: []QuizDraw{alpha}, sourceOf: sources("Alpha Bank"),
			failStep: "wait for Item Bank action", wantErr: "browser failed", wantURLInEr: true},
		{name: "the wait after Build fails and the URL cannot be read either", draws: []QuizDraw{alpha}, sourceOf: sources("Alpha Bank"),
			failStep: "wait for Item Bank action", locationErr: errors.New("location unavailable"), wantErr: "URL unknown", wantURLInEr: true, wantURL: "-"},
		{name: "Build control missing: the quiz may exist already", draws: []QuizDraw{alpha}, sourceOf: sources("Alpha Bank"),
			failOn: "build", wantErr: "may exist", wantURLInEr: true, wantURL: "-"},
		{name: "the Add click was sent but its result cannot be read: the bank may be in the quiz", draws: []QuizDraw{alpha, beta}, sourceOf: sources("Alpha Bank", "Beta Bank"),
			errOn: "sdk-add-bank-to-quiz-button", wantErr: "result unreadable", wantMayBe: []string{"Alpha Bank"}, wantURLInEr: true},
		{name: "the Add button never became enabled: the bank is not listed", draws: []QuizDraw{alpha, beta}, sourceOf: sources("Alpha Bank", "Beta Bank"),
			failStep: `add Item Bank to quiz "Alpha Bank"`, wantErr: "browser failed", wantURLInEr: true},
		{name: "the Add button was not found: the bank is not listed", draws: []QuizDraw{alpha, beta}, sourceOf: sources("Alpha Bank", "Beta Bank"),
			failOn: "sdk-add-bank-to-quiz-button", wantErr: "button not found", wantURLInEr: true},
		{name: "a second bank's Add button never became enabled: the first stays configured", draws: []QuizDraw{alpha, beta}, sourceOf: sources("Alpha Bank", "Beta Bank"),
			failStep: `add Item Bank to quiz "Beta Bank"`, wantErr: "browser failed", wantAdded: []string{"Alpha Bank"}, wantURLInEr: true},
		{name: "a second bank's Add click result unreadable: the first is configured, the second may be added", draws: []QuizDraw{alpha, beta}, sourceOf: sources("Alpha Bank", "Beta Bank"),
			errOn: "sdk-add-bank-to-quiz-button", errNth: 2, wantErr: "result unreadable", wantAdded: []string{"Alpha Bank"}, wantMayBe: []string{"Beta Bank"}, wantURLInEr: true},
		{name: "the page was torn down during the Add click: unknown, so the bank may be added", draws: []QuizDraw{alpha}, sourceOf: sources("Alpha Bank"),
			errOn: "sdk-add-bank-to-quiz-button", errMsg: "Cannot find context with specified id", wantErr: "specified id", wantMayBe: []string{"Alpha Bank"}, wantURLInEr: true},
		{name: "the run was cancelled before the Add click: the click was never sent", draws: []QuizDraw{alpha}, sourceOf: sources("Alpha Bank"),
			cancelAt: `add Item Bank to quiz "Alpha Bank"`, wantErr: "context canceled", wantURLInEr: true},
		{name: "invalid request is not sent to the browser", draws: []QuizDraw{alpha, alpha}, wantErr: "more than once", wantCalls: 0},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			h := &quizHarness{cancelAt: tt.cancelAt, cancel: cancel, errNth: tt.errNth, errMsg: tt.errMsg, failStep: tt.failStep, failAt: tt.failAt, failOn: tt.failOn, errOn: tt.errOn, locationErr: tt.locationErr, sourceOf: tt.sourceOf, draws: tt.draws}
			result, err := h.importer().CreateQuiz(ctx, multiReq(tt.draws...))
			if tt.wantErr == "" {
				if err != nil {
					t.Fatalf("CreateQuiz() error = %v", err)
				}
				if result.QuizURL != testQuizURL || result.Title != "Practice Mix" || result.QuestionCount != tt.wantTotal || len(result.Draws) != len(tt.draws) {
					t.Fatalf("CreateQuiz() = %+v", result)
				}
				if h.runCalls != tt.wantCalls {
					t.Fatalf("browser action batches = %d, want %d", h.runCalls, tt.wantCalls)
				}
				if !slices.Equal(h.opened, tt.wantOpened) {
					t.Fatalf("groups opened = %v, want %v", h.opened, tt.wantOpened)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
				t.Fatalf("CreateQuiz() error = %v, want %q", err, tt.wantErr)
			}
			var build *QuizBuildError
			if tt.wantURLInEr != errors.As(err, &build) {
				t.Fatalf("CreateQuiz() error = %v, want a *QuizBuildError: %v", err, tt.wantURLInEr)
			}
			if build != nil {
				wantURL := testQuizURL
				if tt.wantURL == "-" {
					wantURL = ""
				}
				if build.QuizURL != wantURL || !slices.Equal(build.Added, tt.wantAdded) || !slices.Equal(build.NotConfigured, tt.wantNotConf) || !slices.Equal(build.MayBeAdded, tt.wantMayBe) {
					t.Fatalf("QuizBuildError = %+v, want URL %q, configured %v, not configured %v, may be added %v", build, wantURL, tt.wantAdded, tt.wantNotConf, tt.wantMayBe)
				}
				if !strings.Contains(err.Error(), "nothing was deleted") {
					t.Fatalf("error %q does not say that nothing was deleted", err)
				}
			}
			if tt.wantCalls != 0 || tt.name == "invalid request is not sent to the browser" {
				if h.runCalls != tt.wantCalls {
					t.Fatalf("browser action batches = %d, want %d", h.runCalls, tt.wantCalls)
				}
			}
		})
	}
}

// TestChromedpImporterCreateQuiz_PicksEachBankInOrder checks the picker is
// asked for every bank, in the requested order, and each group is edited right
// after its own bank was added.
func TestChromedpImporterCreateQuiz_PicksEachBankInOrder(t *testing.T) {
	t.Parallel()
	draws := []QuizDraw{{"Gamma Bank", 2}, {"Alpha Bank", 4}, {"Beta Bank", 1}}
	h := &quizHarness{sourceOf: map[int]string{0: "Gamma Bank", 1: "Alpha Bank", 2: "Beta Bank"}, draws: draws}
	if _, err := h.importer().CreateQuiz(t.Context(), multiReq(draws...)); err != nil {
		t.Fatalf("CreateQuiz() error = %v", err)
	}
	if got, want := h.pickedBanks("Alpha Bank", "Beta Bank", "Gamma Bank"), []string{"Gamma Bank", "Alpha Bank", "Beta Bank"}; !slices.Equal(got, want) {
		t.Fatalf("banks picked = %v, want %v", got, want)
	}
	if !slices.Equal(h.opened, []int{0, 1, 2}) {
		t.Fatalf("groups opened = %v, want each new group once, in order", h.opened)
	}
}

// TestChromedpImporterEditBankGroup_Table covers choosing the group by its
// Source bank when the newest group is not the one that draws from the bank.
func TestChromedpImporterEditBankGroup_Table(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct {
		name       string
		idx        int
		sourceOf   map[int]string
		bank       string
		cancelFail bool
		wantOpened []int
		wantErr    string
	}{
		{name: "the newest group is the one", idx: 2, sourceOf: map[int]string{2: "Gamma"}, bank: "Gamma", wantOpened: []int{2}},
		{name: "an earlier group draws from the bank", idx: 2, sourceOf: map[int]string{0: "Gamma"}, bank: "Gamma", wantOpened: []int{2, 0}},
		{name: "found after trying every group", idx: 2, sourceOf: map[int]string{1: "Gamma"}, bank: "Gamma", wantOpened: []int{2, 0, 1}},
		{name: "no group draws from the bank", idx: 1, sourceOf: map[int]string{}, bank: "Gamma", wantOpened: []int{1, 0}, wantErr: `none of the 2 group(s) in the quiz has "Gamma" as its Source bank`},
		{name: "an editor that cannot be cancelled stops the search", idx: 1, sourceOf: map[int]string{0: "Gamma"}, bank: "Gamma", cancelFail: true, wantOpened: []int{1}, wantErr: "no Cancel button"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			h := &quizHarness{sourceOf: tt.sourceOf}
			if tt.cancelFail {
				h.failOn = cancelEditorJS
			}
			c := h.importer()
			err := c.editBankGroup(t.Context(), c.run, tt.idx, tt.bank)
			if tt.wantErr == "" && err != nil {
				t.Fatalf("editBankGroup() error = %v", err)
			}
			if tt.wantErr != "" && (err == nil || !strings.Contains(err.Error(), tt.wantErr)) {
				t.Fatalf("editBankGroup() error = %v, want %q", err, tt.wantErr)
			}
			if !slices.Equal(h.opened, tt.wantOpened) {
				t.Fatalf("groups opened = %v, want %v", h.opened, tt.wantOpened)
			}
		})
	}
}

func TestChromedpImporterPreflightQuiz_Table(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct {
		name      string
		req       *MultiQuizRequest
		collision bool
		wantErr   string
		wantCalls int
	}{
		{name: "title free", req: multiReq(QuizDraw{"A", 1}), wantCalls: 1},
		{name: "title taken", req: multiReq(QuizDraw{"A", 1}), collision: true, wantCalls: 1, wantErr: `quiz "Practice Mix" already exists`},
		{name: "invalid request", req: &MultiQuizRequest{Title: " "}, wantErr: "quiz title is required"},
		{name: "invalid URL", req: &MultiQuizRequest{BaseURL: "://bad", Title: "T", Draws: []QuizDraw{{"A", 1}}}, wantErr: "invalid Canvas base URL"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			calls := 0
			c := ChromedpImporter{
				run: func(_ context.Context, actions ...chromedp.Action[chromedp.Void]) error {
					if !isFocusCall(actions) {
						calls++
					}
					return nil
				},
				quizExists: func(_ context.Context, title string) (bool, error) {
					if title != "Practice Mix" {
						t.Errorf("collision checked for %q, want the requested title", title)
					}
					return tt.collision, nil
				},
			}
			err := c.PreflightQuiz(t.Context(), tt.req)
			if tt.wantErr == "" && err != nil {
				t.Fatalf("PreflightQuiz() error = %v", err)
			}
			if tt.wantErr != "" && (err == nil || !strings.Contains(err.Error(), tt.wantErr)) {
				t.Fatalf("PreflightQuiz() error = %v, want %q", err, tt.wantErr)
			}
			if calls != tt.wantCalls {
				t.Fatalf("browser action batches = %d, want %d", calls, tt.wantCalls)
			}
		})
	}
}

// TestCreateRandomQuiz_IsTheOneBankCase proves the single-bank API builds the
// same quiz CreateQuiz would, titled by the unchanged rule.
func TestCreateRandomQuiz_IsTheOneBankCase(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct{ bank, wantTitle string }{
		{bank: "Alpha Bank", wantTitle: "Alpha Bank Quiz"},
		{bank: "Alpha Quiz", wantTitle: "Alpha Quiz"},
		{bank: "  Alpha Bank ", wantTitle: "Alpha Bank Quiz"},
	} {
		got := singleBankQuiz(&QuizRequest{BaseURL: "b", CourseID: "7", BankName: tt.bank, QuestionCount: 4})
		if got.Title != tt.wantTitle || len(got.Draws) != 1 || got.Draws[0] != (QuizDraw{BankName: strings.TrimSpace(tt.bank), Count: 4}) || got.CourseID != "7" {
			t.Errorf("singleBankQuiz(%q) = %+v", tt.bank, got)
		}
	}
}

func TestChromedpImporterConfirmQuizPersisted_Table(t *testing.T) {
	t.Parallel()
	draws := []QuizDraw{{"Chapter 1", 5}, {"Chapter 2", 3}}
	good := []groupState{{Source: "Chapter 1", Random: true, Count: "5"}, {Source: "Chapter 2", Random: true, Count: "3"}}
	with := func(i int, mod func(*groupState)) []groupState {
		out := slices.Clone(good)
		mod(&out[i])
		return out
	}
	for _, tt := range []struct {
		name    string
		states  []groupState
		wantErr string
	}{
		{name: "both groups as requested", states: good},
		{name: "wrong count", states: with(0, func(g *groupState) { g.Count = "4" }), wantErr: `count "4"`},
		{name: "a group that draws all questions", states: with(1, func(g *groupState) { g.Random, g.Count = false, "" }), wantErr: "all questions"},
		{name: "Chapter 1 vs Chapter 11", states: with(0, func(g *groupState) { g.Source = "Chapter 11" }), wantErr: `no group draws from "Chapter 1"`},
		{name: "a missing group", states: good[:1], wantErr: "did not persist"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			c := ChromedpImporter{
				run: func(context.Context, ...chromedp.Action[chromedp.Void]) error { return nil },
				evalBool: func(context.Context, string) (bool, error) {
					return true, nil
				},
				groupState: func(_ context.Context, k int) (groupState, error) {
					if k >= len(tt.states) {
						return groupState{}, errors.New("no such group")
					}
					return tt.states[k], nil
				},
			}
			err := c.confirmQuizPersisted(t.Context(), c.run, testQuizURL, draws)
			if tt.wantErr == "" && err != nil {
				t.Fatalf("confirmQuizPersisted() error = %v", err)
			}
			if tt.wantErr != "" && (err == nil || !strings.Contains(err.Error(), tt.wantErr)) {
				t.Fatalf("confirmQuizPersisted() error = %v, want %q", err, tt.wantErr)
			}
		})
	}
}

// TestChromedpImporterCreateQuiz_ReadsOnlyTheNewGroupPerBank proves the per-bank
// check opens just the group it configured, and the final check opens every
// group once: 5 banks make 5 + 5 editor openings.
func TestChromedpImporterCreateQuiz_ReadsOnlyTheNewGroupPerBank(t *testing.T) {
	t.Parallel()
	draws := []QuizDraw{{"A", 1}, {"B", 2}, {"C", 3}, {"D", 4}, {"E", 5}}
	h := &quizHarness{sourceOf: map[int]string{0: "A", 1: "B", 2: "C", 3: "D", 4: "E"}, draws: draws}
	if _, err := h.importer().CreateQuiz(t.Context(), multiReq(draws...)); err != nil {
		t.Fatalf("CreateQuiz() error = %v", err)
	}
	if want := 5 + 5; h.stateReads != want {
		t.Fatalf("group editors opened for reading = %d, want %d (one per bank, then every group once)", h.stateReads, want)
	}
}

// TestClickStep: a click that opens another page is sent once, and losing the
// page while reading its result means that it worked.
func TestClickStep(t *testing.T) {
	t.Parallel()
	failure := errors.New("evaluation failed")
	for _, tt := range []struct {
		name    string
		err     error
		wantErr string
	}{
		{name: "page torn down by the navigation", err: errors.New("Cannot find context with specified id (-32000)")},
		{name: "other error", err: failure, wantErr: failure.Error()},
		{name: "control missing", wantErr: "no such button"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			calls := 0
			run := func(context.Context, ...chromedp.Action[chromedp.Void]) error {
				calls++
				if calls > 1 {
					return nil // the new page, where the control is not found
				}
				return tt.err
			}
			err := ChromedpImporter{}.clickStep(run, "click", "true", "no such button").do(t.Context())
			if calls != 1 {
				t.Errorf("clicked %d times, want once", calls)
			}
			if tt.wantErr == "" && err != nil || tt.wantErr != "" && (err == nil || err.Error() != tt.wantErr) {
				t.Errorf("error = %v, want %q", err, tt.wantErr)
			}
		})
	}
}

// TestChromedpImporterBankGroupSteps_AddClickIsSentOnce proves the "add bank"
// click is evaluated once, with no retry after a navigation teardown: a first
// click that was sent must not be repeated, so its outcome is unknown and the
// bank is reported as one that may have been added.
func TestChromedpImporterBankGroupSteps_AddClickIsSentOnce(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		calls := 0
		c := ChromedpImporter{run: func(context.Context, ...chromedp.Action[chromedp.Void]) error {
			calls++
			if calls == 2 { // call 1 waits for the button, call 2 is the click
				return errors.New("Inspected target navigated or closed")
			}
			return nil
		}}
		var add []quizStep
		for _, step := range c.bankGroupSteps(c.run, 0, QuizDraw{"Alpha Bank", 3}) {
			if strings.HasPrefix(step.label, addBankStep) {
				add = append(add, step)
			}
		}
		if len(add) != 1 {
			t.Fatalf("add-bank steps = %d, want 1", len(add))
		}
		build := &quizBuild{mayExist: true}
		err := build.report(runQuizSteps(t.Context(), add, build.onStep))
		var buildErr *QuizBuildError
		if !errors.As(err, &buildErr) {
			t.Fatalf("error = %v, want a *QuizBuildError", err)
		}
		if calls != 2 || !slices.Equal(buildErr.MayBeAdded, []string{"Alpha Bank"}) {
			t.Fatalf("run calls = %d, MayBeAdded = %v; want 2 calls (no retry) and [Alpha Bank]", calls, buildErr.MayBeAdded)
		}
	})
}
