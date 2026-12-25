package itembank

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/chromedp/chromedp"
)

// The quiz builder's "Add from item bank" picker dialog.
//
// Observed on the live New Quizzes builder (2026-12-24; same document as the
// page, no iframe; not re-verified since):
//   - Opened by a button; it opens one dialog labelled "Browse item banks". The
//     shell renders first, the bank rows about 0.5s later.
//   - A search box (input type=search) filters by substring, server side, after
//     about a 0.5s debounce. Old rows stay, then vanish and the dialog text
//     shows "Loading...", then (0.7-1.0s in total) the filtered rows plus
//     pagination, or the text "No Results Found".
//   - Each bank is a title button whose h2 text is the exact bank name. Its
//     row also holds duplicate, share, edit and delete buttons: only the title
//     button is ever clicked.
//   - 50 banks per page with NUMBERED pagination (no infinite scroll and no
//     load-more control); the current page button has aria-current="page".
//   - Every search is GET /api/banks?page=1&course_id=...&search=<term>, which
//     appears in performance.getEntriesByType('resource') once it has finished.
//
// Strategy: type the exact name into the search box, then wait until the
// filtered list is provably the answer to that search (see pickerStateFnJS).
// In ONE evaluation decide and click: exactly one title button whose
// whitespace-folded text equals the name (case-sensitive) on a single-page
// result is clicked. Several is ambiguous; none (or "No Results Found") is not
// found. More than one page of results is "not confirmed" and never clicked,
// because a match could be on another page. The first row is never a fallback.
//
// A response for a shorter term (or the empty search) that finishes after ours
// can replace the rows with a superset list, which may lack the target (it is
// cut to 50 rows) or be paginated; every rendered title must therefore contain
// the term, or the list is stale and polling continues.
//
// Known residual: nothing observable says the app has rendered a response
// that already finished; a stale list whose rows ALL contain the term (an
// older response for the same term, or a list that happens to match) and no
// "Loading..." is accepted.

// Selectors of the observed markup.
const (
	pickerDialogSelector     = `[role="dialog"][aria-label="Browse item banks"]`
	pickerSearchSelector     = `input[type="search"][data-automation="sdk-search-bank-textinput"]`
	pickerTitleSelector      = `button[data-automation="sdk-banks-list-bank-title-link"]`
	pickerPaginationSelector = `[role="navigation"][data-cid="Pagination"]`
	// pickerBanksPath is the end of the search request's URL path.
	pickerBanksPath = "/api/banks"
)

const (
	// pickerBoxTimeout bounds the wait for the dialog's search box.
	pickerBoxTimeout = 10 * time.Second
	// pickerFilterTimeout bounds the wait for the filter to complete.
	pickerFilterTimeout = 30 * time.Second
)

// errPickerNoSearchBox is returned when the picker dialog shows no search box.
var errPickerNoSearchBox = errors.New("the Item Bank picker has no search box")

// pickerNotConfirmedHint explains errListNotConfirmed to the user.
const pickerNotConfirmedHint = "the search did not finish, failed, or the result spans several pages"

// pickerOutcomeVar holds why pickerChooseJS did not click.
const pickerOutcomeVar = "window.__pdf2qtiPickerOutcome"

// pickerStateFnJS defines state(term): the picker's current list and whether it
// is the completed answer to the search for term. ready needs ALL of: the box
// holds term; a finished successful /api/banks request whose decoded search
// parameter equals term (entries are cleared before typing, so an earlier
// term's request does not count; a failed request has no 2xx status); no
// "Loading..." text outside the title buttons (belt and braces: an app that
// shows a spinner over stale rows; no test needs it, because a pending search
// has no finished request entry yet); and either title buttons that ALL
// contain the term (case-insensitively, as the server filters), or "No
// Results Found". pickerChooseJS re-evaluates this in its own evaluation, so
// the decision never uses a list that failed it.
const pickerStateFnJS = `const fold = ` + foldSpaceJS + `;
	const state = term => {
		const q = fold(term);
		const d = document.querySelector('` + pickerDialogSelector + `');
		const input = d && d.querySelector('` + pickerSearchSelector + `');
		const titles = d ? Array.from(d.querySelectorAll('` + pickerTitleSelector + `')) : [];
		let text = '';
		if (d) {
			const c = d.cloneNode(true);
			c.querySelectorAll('` + pickerTitleSelector + `').forEach(e => e.remove());
			text = fold(c.textContent);
		}
		const pager = d && d.querySelector('` + pickerPaginationSelector + `');
		const pages = pager ? Array.from(pager.querySelectorAll('li button')).filter(b => /^[0-9]+$/.test(fold(b.textContent))).length : 0;
		const answered = performance.getEntriesByType('resource').some(e => {
			let u;
			try { u = new URL(e.name, location.href); } catch (x) { return false; }
			return u.pathname.endsWith('` + pickerBanksPath + `') && fold(u.searchParams.get('search') || '') === q && e.responseStatus >= 200 && e.responseStatus < 300;
		});
		// The server filters by case-insensitive substring, so every title of
		// the answer to this search contains the term; a title that does not
		// is a stale list (a response for a shorter term, or the empty search,
		// finished after ours and replaced the rows).
		const lower = q.toLowerCase();
		const matching = titles.every(b => fold(b.innerText).toLowerCase().includes(lower));
		const listed = titles.length > 0 ? matching : /no results found/i.test(text);
		const ready = Boolean(input) && fold(input.value) === q && answered && !/loading\.\.\./i.test(text) && listed;
		return {titles: titles, pages: pages, ready: ready};
	};`

// pickerReadyJS is true once the filter for term has completed.
func pickerReadyJS(term string) string {
	return `(function pickerReady() {
	` + pickerStateFnJS + `
	return state(` + jsString(term) + `).ready;
})()`
}

// pickerChooseJS decides and clicks in ONE evaluation. It clicks (and returns
// true) only when the filter is complete, fits on one page and exactly one
// enabled title button's folded text equals name. Otherwise it clicks nothing
// and records the reason in pickerOutcomeVar.
func pickerChooseJS(name string) string {
	return `(function pickerChoose() {
	` + pickerStateFnJS + `
	const s = state(` + jsString(name) + `);
	const no = why => { ` + pickerOutcomeVar + ` = why; return false; };
	if (!s.ready) { return no('unconfirmed'); }
	if (s.pages > 1) { return no('multipage'); }
	const m = s.titles.filter(b => fold(b.innerText) === fold(` + jsString(name) + `));
	if (m.length > 1) { return no('ambiguous:' + m.length); }
	if (m.length === 0) { return no('none'); }
	if (m[0].disabled || m[0].getAttribute('aria-disabled') === 'true') { return no('disabled'); }
	m[0].click();
	return true;
})()`
}

// markPickerSearchInputJS flags the picker's search box with
// bankSearchMarkerAttr (so typeSearchTerm and bankSearchValueIsJS work on it
// unchanged), returning true once found.
func markPickerSearchInputJS() string {
	return `(() => {
		document.querySelectorAll('input[` + bankSearchMarkerAttr + `]').forEach(i => i.removeAttribute('` + bankSearchMarkerAttr + `'));
		const i = document.querySelector('` + pickerDialogSelector + ` ` + pickerSearchSelector + `');
		if (!i) { return false; }
		i.setAttribute('` + bankSearchMarkerAttr + `', '1');
		return true;
	})()`
}

// pickerResetTimingsJS empties the resource timing buffer (so only requests
// made from now on can answer the search) and makes room for the page's
// requests.
const pickerResetTimingsJS = `(() => { performance.clearResourceTimings(); performance.setResourceTimingBufferSize(1000); return true; })()`

// pickerSearchTasks waits for the picker's search box (errPickerNoSearchBox
// when it never appears), clears the resource timings and types term.
func pickerSearchTasks(term string, boxWait time.Duration) chromedp.Action[chromedp.Void] {
	return func(ctx context.Context, t *chromedp.Target) (chromedp.Void, error) {
		fail := func(err error) (chromedp.Void, error) {
			return chromedp.Void{}, fmt.Errorf("search the Item Bank picker for %q: %w", term, err)
		}
		if _, err := chromedp.Poll[chromedp.Void](markPickerSearchInputJS(), chromedp.WithPollingTimeout(boxWait))(ctx, t); err != nil {
			if isTimeoutLike(err) && ctx.Err() == nil {
				return fail(errPickerNoSearchBox)
			}
			return fail(err)
		}
		if _, err := chromedp.Evaluate[bool](pickerResetTimingsJS)(ctx, t); err != nil {
			return fail(err)
		}
		if err := typeSearchTerm(ctx, t, term, markPickerSearchInputJS()); err != nil {
			return fail(err)
		}
		if _, err := chromedp.Poll[chromedp.Void](bankSearchValueIsJS(term), chromedp.WithPollingTimeout(bankSearchSettleTimeout))(ctx, t); err != nil {
			return fail(err)
		}
		return chromedp.Void{}, nil
	}
}

// selectPickerBank picks the bank named name in the open picker dialog (see
// the file comment for the rules).
func (c ChromedpImporter) selectPickerBank(ctx context.Context, run chromedpRun, name string) error { //nolint:gocritic // ChromedpImporter is passed by value throughout this file
	term := strings.TrimSpace(name)
	if term == "" {
		return errors.New("item bank name is empty")
	}
	boxWait, filterWait := pickerBoxTimeout, pickerFilterTimeout
	if c.pickerBoxWait > 0 {
		boxWait = c.pickerBoxWait
	}
	if c.pickerFilterWait > 0 {
		filterWait = c.pickerFilterWait
	}
	if err := runResilient(ctx, run, pickerSearchTasks(term, boxWait)); err != nil {
		return err
	}
	notConfirmed := func(why string) error {
		return fmt.Errorf("%w: %q in the Item Bank picker (%s)", errListNotConfirmed, term, why)
	}
	ready, err := c.evaluatePollBool(ctx, run, pickerReadyJS(term), filterWait)
	if err != nil {
		return fmt.Errorf("check Item Bank picker list for %q: %w", term, err)
	}
	if !ready {
		return notConfirmed(pickerNotConfirmedHint)
	}
	clicked, err := c.evaluateBool(ctx, run, pickerChooseJS(term))
	if err != nil {
		return err
	}
	if clicked {
		return nil
	}
	var why string
	if err := runResilient(ctx, run, evaluateInto(`String(`+pickerOutcomeVar+` || '')`, &why)); err != nil {
		return fmt.Errorf("explain Item Bank picker result for %q: %w", term, err)
	}
	switch {
	case why == "unconfirmed":
		return notConfirmed("the list changed before it could be chosen from")
	case why == "multipage":
		return notConfirmed("more than one page of results, so a match could be on another page")
	case strings.HasPrefix(why, "ambiguous:"):
		var n int
		if _, err := fmt.Sscanf(why, "ambiguous:%d", &n); err != nil {
			n = 2
		}
		return newAmbiguousBankErr(n, term)
	case why == "disabled":
		return fmt.Errorf("item bank %q in the picker is disabled", term)
	default:
		return fmt.Errorf("item bank %q not found in picker", term)
	}
}
