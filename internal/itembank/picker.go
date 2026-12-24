package itembank

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/chromedp/chromedp"
)

// The quiz builder's "Add from item bank" picker dialog.
//
// UNVERIFIED DOM: nothing in this repo (fixtures, docs) records the picker's
// real markup, and it was never inspected live. All that is known is that it
// is a [role="dialog"] whose bank list renders after the dialog shell and
// that a bank entry is a button/link whose text is the bank name (the earlier
// clickTextJS matcher worked live on that assumption). Everything about the
// picker that is a guess lives in the constants below so it is easy to adjust:
//
//   - pickerBankSelector: which dialog elements can be a bank entry.
//   - markPickerSearchInputJS: how its search/filter box is recognised (any
//     text input inside a dialog labelled "search", else type=search).
//   - pickerLoadMoreRe: wording of a "load more" control, used only when the
//     dialog has no search box.
//
// Strategy (same rules as the Banks page search, see bankSearchTasks): type the
// exact name into the picker's search box when it has one; otherwise scroll the
// dialog (and press any "load more" control) until its list stops changing.
// Then require the list to be stable for a window, and click the entry only
// when exactly one entry's whitespace-folded text equals the name. Zero
// matches or several matches is an error; the first row is never a fallback.

// pickerBankSelector selects the dialog elements that can be a bank entry.
const pickerBankSelector = `button,a,[role="button"],[role="option"]`

// pickerLoadMoreRe matches the text of a control that loads more picker rows.
const pickerLoadMoreRe = `/^(load|show|view) more\b/i`

const (
	// pickerSearchLocateTimeout bounds the wait for the picker's search box
	// before concluding it has none and falling back to scrolling.
	pickerSearchLocateTimeout = 5 * time.Second
	// pickerSettledWait bounds the wait for the list to look settled
	// (bankSearchStableMS unchanged).
	pickerSettledWait = bankSearchSettledWait
	// pickerClickWait bounds the poll for the single matching entry once the
	// list has settled; a miss after that is final.
	pickerClickWait = 5 * time.Second
)

// pickerCandidatesExpr is a JS expression evaluating to the picker's candidate
// elements (deduplicated, across every open dialog).
const pickerCandidatesExpr = `Array.from(new Set(Array.from(document.querySelectorAll('[role="dialog"]')).flatMap(d => Array.from(d.querySelectorAll(` + "`" + pickerBankSelector + "`" + `)))))`

// pickerMatchesExpr is a JS expression evaluating to the entries whose folded
// text equals name exactly (never substring), keeping only the innermost of
// nested matches so one bank is never counted twice.
func pickerMatchesExpr(name string) string {
	return `(() => {
		const m = ` + pickerCandidatesExpr + `.filter(el => ` + foldSpaceJS + `(el.innerText) === ` + foldSpaceJS + `(` + jsString(name) + `));
		return m.filter(el => !m.some(o => o !== el && el.contains(o)));
	})()`
}

func pickerMatchCountJS(name string) string { return pickerMatchesExpr(name) + `.length` }

// pickerUniqueJS is true when at most one entry is named name.
func pickerUniqueJS(name string) string { return `(` + pickerMatchCountJS(name) + `) <= 1` }

// pickerClickJS clicks the entry named name only when exactly one matches.
func pickerClickJS(name string) string {
	return `(() => {
		const m = ` + pickerMatchesExpr(name) + `;
		if (m.length !== 1) { return false; }
		m[0].click();
		return true;
	})()`
}

// markPickerSearchInputJS flags the picker's search box with
// bankSearchMarkerAttr (so typeSearchTerm and bankSearchValueIsJS work on
// it unchanged), returning true once found. Mirrors markBankSearchInputJS but
// looks only inside dialogs and accepts any label containing "search".
func markPickerSearchInputJS() string {
	return `(() => {
		document.querySelectorAll('input[` + bankSearchMarkerAttr + `]').forEach(i => i.removeAttribute('` + bankSearchMarkerAttr + `'));
		const inputs = Array.from(document.querySelectorAll('[role="dialog"] input')).filter(i => i.type !== 'checkbox' && i.type !== 'radio' && i.type !== 'hidden');
		const has = s => (s || '').toLowerCase().includes('search');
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

// pickerStableJS is a stateful poll predicate, true only once the picker list
// has been unchanged for bankSearchStableMS. With a flagged search box the
// input must also equal term. Without one, every evaluation scrolls the
// dialog's scrollable containers to the bottom and presses a "load more"
// control, so lazily loaded rows keep arriving until the list stops changing.
// The "load more" control is only the last candidate and never an entry named
// term; a different bank named like a load-more control that happens to be the
// last row would still be pressed (the real DOM is unverified).
func pickerStableJS(term string) string {
	return `(() => {
		const i = document.querySelector('` + bankSearchSelector + `');
		if (i) {
			if (` + foldSpaceJS + `(i.value) !== ` + foldSpaceJS + `(` + jsString(term) + `)) { window.__pdf2qtiPickerStable = null; return false; }
		} else {
			document.querySelectorAll('[role="dialog"] *').forEach(e => { if (e.scrollHeight > e.clientHeight + 1) { e.scrollTop = e.scrollHeight; } });
			// A bank entry is also a candidate, so a bank literally named
			// "Load more" must not be pressed as pagination: the control
			// must be the LAST candidate (it sits after the rows) and must
			// not carry the name being searched for.
			const all = ` + pickerCandidatesExpr + `;
			const more = all[all.length - 1];
			if (more && ` + pickerLoadMoreRe + `.test(` + foldSpaceJS + `(more.innerText)) && !more.disabled
				&& ` + foldSpaceJS + `(more.innerText).toLowerCase() !== ` + foldSpaceJS + `(` + jsString(term) + `).toLowerCase()) { more.click(); }
		}
		const sig = ` + pickerCandidatesExpr + `.map(e => ` + foldSpaceJS + `(e.innerText)).join('\n');
		const now = Date.now();
		const s = window.__pdf2qtiPickerStable;
		if (!s || s.sig !== sig || s.term !== ` + jsString(term) + `) {
			window.__pdf2qtiPickerStable = {sig: sig, term: ` + jsString(term) + `, since: now};
			return false;
		}
		return now - s.since >= ` + bankSearchStableMS + `;
	})()`
}

// pickerSearchTasks types name into the picker's search box. When the dialog
// has none within pickerSearchLocateTimeout it does nothing (the stability
// check then scrolls instead); that is not an error.
func pickerSearchTasks(name string) chromedp.Action[chromedp.Void] {
	term := strings.TrimSpace(name)
	return func(ctx context.Context, t *chromedp.Target) (chromedp.Void, error) {
		if term == "" {
			return chromedp.Void{}, nil
		}
		fail := func(err error) (chromedp.Void, error) {
			return chromedp.Void{}, fmt.Errorf("search the Item Bank picker for %q: %w", term, err)
		}
		if _, err := chromedp.Poll[chromedp.Void](markPickerSearchInputJS(), chromedp.WithPollingTimeout(pickerSearchLocateTimeout))(ctx, t); err != nil {
			if isTimeoutLike(err) && ctx.Err() == nil {
				return chromedp.Void{}, nil
			}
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
	if err := runResilient(ctx, run, pickerSearchTasks(name)); err != nil {
		return err
	}
	settled, err := c.evaluatePollBool(ctx, run, pickerStableJS(name), pickerSettledWait)
	if err != nil {
		return fmt.Errorf("check Item Bank picker list for %q: %w", name, err)
	}
	if !settled {
		return fmt.Errorf("%w: %q in the Item Bank picker", errListNotConfirmed, name)
	}
	unique, err := c.evaluateBool(ctx, run, pickerUniqueJS(name))
	if err != nil {
		return err
	}
	if !unique {
		var n int
		if err := runResilient(ctx, run, evaluateInto(pickerMatchCountJS(name), &n)); err != nil {
			return fmt.Errorf("count Item Banks named %q in picker: %w", name, err)
		}
		return newAmbiguousBankErr(n, name)
	}
	ok, err := c.evaluatePollBool(ctx, run, pickerClickJS(name), pickerClickWait)
	if err != nil {
		return err
	}
	if !ok {
		return fmt.Errorf("item bank %q not found in picker", name)
	}
	return nil
}
