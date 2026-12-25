# Item Bank import flakiness

`internal/itembank/chromedp.go`'s `ChromedpImporter` drives Canvas's "New
Quizzes Item Bank" UI via chromedp. Live runs against a real Canvas tenant
surfaced several distinct flake classes over time; this doc tracks them so a
future investigation doesn't have to rediscover the same ground.

## Symptom 1: UI/autosave lags a completed backend action

Two timing races observed on live Canvas runs, both instances of the same
underlying problem — Canvas's UI (and, for the quiz-builder path, its
autosave) can lag behind a backend action that has already actually
succeeded:

- A `SetUploadFiles`/submit-import timeout on the plain bank-import path left
  a stray empty Item Bank behind with no way to detect it (the upload had
  often already succeeded server-side; only the "has imported successfully!"
  poll was still catching up).
- A tight 30s poll on the imported question count failed even though the
  import had already succeeded (a larger bank's rendered count can take
  longer to settle than 30s).
- On the random-quiz-group path, the in-page "verify random group" check
  could be satisfied by Canvas's *optimistic* UI before its backend autosave
  had actually persisted the group — producing a quiz that reported success,
  had a valid URL, and contained zero questions.

Fixed (PRs #72, #73, #75) by re-navigating fresh (never `Reload`, which can
be served from bfcache/client-side router state) and re-checking actual
content before failing or reporting success: `recoverStuckImport`,
`pollBankItemCount`, and `confirmQuizPersisted` all implement this pattern.
`isTimeoutLike` narrowly matches only genuine timeout-shaped errors (a plain
"context deadline exceeded" or a `chromedp.Poll` timeout, not a JS exception
inside the poll predicate) before treating a failure as this class of race
and attempting recovery — a selector/logic error still fails immediately.
`runResilient` separately retries a CDP "context torn down mid-evaluate by a
navigation" error, a related but distinct timing issue.

This class of bug is a UI/autosave lag: the backend action genuinely
happened, and re-checking is the correct fix. It is unrelated to, and not
fixed by, the root cause below.

## Symptom 2: a UI click that plain didn't happen

Confirmed live (against `unt.instructure.com/courses/106252/banks`, not
guessed) as the root cause of the hardest-to-diagnose instance of this
flake class: raw `chromedp.Click(...)` calls — synthetic mouse-event
hit-testing — against Canvas's Instructure UI (InstUI) React components can
**silently fail to deliver the click at all**. chromedp reports no error;
the target element's state (a checkbox's `checked` property, a button's
click handler) simply never changes.

Specifically:

1. The create-bank dialog's "Share with course" checkbox
   (`[role=dialog] input[type=checkbox]`) could be hit-test-clicked without
   its `checked` property ever flipping.
2. Because the checkbox was never actually checked, Canvas's `POST /api/banks`
   call still succeeded (201 Created, confirmed via live network trace) but
   created the bank **unshared/private to the course** — it then never
   appeared in that course's `/courses/{id}/banks` listing.
3. Every downstream step (`findBank`/`bankExistsJS`, opening the bank,
   `stableBankItemCount`, "Add from item bank" in the quiz builder) then
   searched for a bank invisible to the course-scoped UI and hung/timed out
   — exactly the shape of flake Symptom 1's recovery machinery was built to
   paper over, which is why prior PRs (#72, #73, #75) never actually fixed
   this: a timeout-and-retry loop cannot recover from a click that never
   happened in the first place.
4. The top-level "Create Bank" button was also observed, in one live run, to
   silently fail to open the create-bank dialog at all.

This exact failure class — a hit-test click landing on the wrong pixel, or
being swallowed by an InstUI icon/facade wrapper — was already diagnosed and
fixed once before this investigation, for the quiz-builder's per-group
"Edit Bank containing questions N through M" control (`clickEditBankGroupJS`):
a direct JS `.click()` dispatched on the matched DOM element reliably
reaches its handler where a hit-test-based synthetic click does not.

### Fix

Generalized the `clickEditBankGroupJS` pattern into shared helpers
(`clickJS`, `clickSelectorJS`, `clickTextJS`, `clickTextInsensitiveJS`) and
converted every InstUI icon/text button and checkbox click in
`chromedp.go` to JS `.click()` dispatch instead of `chromedp.Click`'s
hit-test. Genuine plain-HTML form interactions (the Canvas/SSO login form's
username/password/submit, and the two places this file clicks a plain
`<input>` only to focus it before typing) were left as real chromedp clicks
— they are not InstUI facade components and have no evidence of the same
failure mode.

Where Canvas exposes a stable `data-automation="..."` attribute on a
control (confirmed live: the create-bank submit button carries
`data-automation="sdk-create-bank-button"`), the click matches on that
attribute rather than text content — more robust to Canvas UI copy changes,
and sidesteps a real ambiguity already recorded live: the top "Create Bank"
button's own `textContent` renders as `"Create BankBank"` (a nested icon
label duplicates the visible text), which broke exact-text matching.

Because this is a "click didn't happen" bug rather than a timing race, the
fix does **not** add another timeout/retry loop. Instead, `Import()` now
re-checks — via the same `findBank`/`bankExistsJS` check used elsewhere —
that a freshly created bank is actually visible in the course's bank list
immediately after the create-bank sequence, and fails fast with a specific,
readable error if not, rather than silently proceeding into the 240s+
timeout/retry cascade that made this bug so hard to diagnose in the first
place.

## Symptom 3: click-before-render races, live-confirmed via headless E2E

A prior investigation session's "how to resume" notes flagged an unexplained
gap: a live *headless* `import-bank --create-random-quiz` run hit the same
"dialog never opens" shape of failure that a *headed*, manually-attached
diagnosis session never reproduced. Root cause was confirmed by actually
running the fixed binary headless against `unt.instructure.com/courses/106252`
repeatedly (not guessed, not diagnosed via a manually-driven browser) and
capturing the page's live state on failure with a temporary in-process
screenshot/DOM-dump helper (removed again once each bug was root-caused —
not shipped). Four distinct failures were found: three click-before-render
races (items 1, 3 and 4 below), which have the same shape as Symptom 2 but
with the target element simply not existing yet rather than being swallowed
by an InstUI hit-test miss, plus one selector logic bug (item 2):

1. **The top-level "Create Bank" button.** `Import()`'s click on it was a
   one-shot `evaluateBool` right after `Navigate` + a 1s `Sleep` — on a cold
   profile that just had to log in via `ensureSession`, the Banks page's
   React content (including this button) can still be hydrating at that
   point, with no prior render on the page to warm anything up. Fixed by
   polling (`evaluatePollBool`, 15s) instead of a single attempt.
2. **The engine-choice dialog's "New Quizzes/Surveys" radio.** Not a timing
   bug — `selectNewQuizEngineJS` matched a radio/label/button whose trimmed,
   lowercased `innerText` was *exactly* `"new quizzes"`, but Canvas's actual
   live label reads **"New Quizzes/Surveys"**, so the exact-equality check
   never matched anything. The radio was never selected, the dialog was
   never submitted, and every subsequent step (starting with "wait for quiz
   title") hung until the outer timeout — this is what the "wait for quiz
   title: context deadline exceeded" symptom actually was, confirmed via a
   captured DOM dump showing the still-open engine-choice dialog with that
   exact label text. Fixed by matching `startsWith('new quizzes')` instead
   of exact equality.
3. **The quiz builder's "Add from item bank" picker.** The picker dialog's
   shell (`[role="dialog"]`) can render before its bank list has finished
   loading — most visibly for a bank created moments earlier in the same
   run, which the picker's own list fetch may not have caught up to. Fixed
   by polling the bank-name click (`evaluatePollBool`, 15s) instead of a
   one-shot attempt right after the dialog shell appears.
4. **The rename dialog's post-rename reopen.** Even after being converted to
   a poll in an earlier pass (`evaluatePollBoolViaRun`, 5s), live E2E runs
   still hit intermittent "not found in bank list" failures re-opening a
   bank immediately after renaming it — the same Banks list Symptom 2's
   post-create check reads. 5s and then 15s both proved occasionally too
   tight; bumped to 30s to match this file's other bank-list-reading polls
   (`addFromBankReadyJS`, `bankItemCountMatchesJS`), which already use that
   budget for the same class of Canvas-side latency. This one may also be
   inflated by test debris: repeated E2E runs against the same sandbox
   course leave many stray banks behind (see cleanup note below), and a
   longer bank list plausibly renders more slowly.

Verified via 8 live headless `import-bank --create-random-quiz=2` runs
against course 106252 after all of the above: 7 succeeded end-to-end (bank
created, imported, quiz built with the requested question count); the one
failure was symptom 4 before its timeout was bumped from 15s to 30s, and
every run after that fix succeeded.

A later 20-run reliability sweep (after a separate customer-reliability
audit's fixes) hit 19/20, with the one failure environmental (severe
self-inflicted memory pressure from the test harness itself). A follow-up
10-run sweep then hit this same class of failure a fourth time — this time
at symptom 1's post-create-bank visibility check (30s), with the machine
otherwise healthy (722MB free, no resource contention) — confirming via
`evaluatePollBoolViaRun`'s outer-context disambiguation (added by the
reliability audit's F1 fix) that this was a genuine "polled 30s and never
found it," not an outer-budget expiry misattributed as one. Bumped to 60s.
The underlying render-latency variance is not fully understood — the
growing stray-bank list (below) is the leading hypothesis, but this has only
ever been tested against one course on one Canvas tenant. Verifying against
a different, unrelated course/tenant is the top recommended follow-up before
broad customer rollout.

A code-review pass on the resulting PR (#77) found and fixed a real,
separate bug this same live-testing surfaced: after `pollBankItemCount`
(which deliberately runs against `sessionCtx`, with no deadline of its own,
so its own up-to-3-attempt/180s-worst-case retry budget isn't bound by the
rest of `Import()`'s outer deadline), the fix rebound `browser` to a fresh
child of `sessionCtx` for the steps that follow — but did so by first
explicitly calling the *old* `workCancel()`. That explicit cancel, even
though it only ever targeted a Go-level child context (not `sessionCtx`
itself), tore down the live chromedp session outright rather than just
letting its deadline lapse — surfacing as "context canceled" on the very
next action (the final location read), reproducing on 3 of 3 live attempts.
Removing the explicit cancel — just rebinding to a fresh child and letting
the old one expire on its own via its already-deferred cancel — fixed it;
confirmed via 8 further live runs with no repeat of that failure mode.
Distinguishing this from the pre-existing render-latency flake mattered:
a naive read of "still failing after a fix" here would have wrongly pointed
back at the same old symptom instead of this new, different bug the fix
itself introduced.

Separately, this round of live-testing weakened the "growing stray-bank
list slows the whole page" hypothesis somewhat: appending to a bank that
had existed since earlier in the same session found it in ~7.5s (fast), so
the list itself isn't uniformly slow to read — the latency appears specific
to *freshly created* banks not yet being indexed/visible, which reads more
like Canvas-side propagation lag on new writes than a rendering-cost problem
tied to list length. Also ruled out: Canvas does not redirect to a newly
created bank's own page after the create-bank dialog's submit — the browser
stays on the plain `/banks` list URL, so there's no discarded redirect to
exploit as a faster confirmation path.

### Stray test banks

Repeated live verification against course 106252 during this investigation
left behind a number of "Fix Verify \<timestamp\>" and "Fix Verify
\<timestamp\> Quiz" Item Banks/quizzes with no cleanup mechanism in this
codebase (there is no delete-bank UI flow implemented) — same situation as
the pre-existing "Audit Probe Bank X1" artifact noted in an earlier session's
notes. Harmless (private test course), but worth a manual sweep before the
course is used for anything else.

## Symptom 4: detail page paginates at 50 questions

(Numbered 4 because "Symptom 3" above is already the click-before-render
race.) `import-bank` failed with `read imported Item Bank question count:
context deadline exceeded` AFTER the bank had been fully created and
populated, but only for banks with more than 50 questions.

Root cause, live-confirmed: Canvas New Quizzes now paginates the Item Bank
detail page at 50 questions per page. On a 76-question bank the page rendered
50 question cards (numbered 27 through 76), with page controls "1" and "2"
shown; the old count expression
`(document.body.innerText.match(/Question Question \d+/g) || []).length`
returned 50. The expected total (76) could therefore never match, so
`pollBankItemCount` always ran out its retries.

The list page shows each bank's true question total (it is paginated by bank,
not by question; see Symptom 5): each bank is a `<tr>` whose first cell holds a
`<button>` with the bank name
and whose "Questions" column (third cell: Name, Updated, Questions, Last Used,
Created, actions) shows the true total as plain text, e.g. `76`.

Fix: every total is now read from the bank's list row via
`bankListQuestionCountJS` (exact bank-name match, never substring), not from
the detail page's rendered cards: the ExistingAppend baseline (read before the
bank is opened), `stableBankItemCount`, `recoverStuckImport`'s growth check,
and `pollBankItemCount` (which re-navigates fresh to the list on each attempt
and, once the count matches, opens the bank so the rest of `Import()` still
reads the detail page's URL). The detail-page card count (`bankItemCountJS`)
was removed.

Every bank-row finder (`bankListQuestionCountJS`, `clickBankRowJS`, `bankExistsJS`, and the open and
reopen clicks, which use `clickBankRowJS`) shares one `bankRowButtonFinderJS` definition scoped to
body-row name buttons, so a bank named "Questions" never matches the sortable header button and
count and open always resolve the same element. Matches are also restricted to the row's name
control (the first button in the row), so row action buttons such as "Edit bank <title>" can never
be mistaken for a bank-name button. The rename path's "Edit bank <title>" lookup (`editBankActionJS`)
does the inverse and skips each row's name button.

## Symptom 5: the Banks list is paginated (bank on page 2 reported missing)

The Banks list (`/courses/<id>/banks`) shows 50 banks per page, sorted by
name ascending, and the code read only the rendered first page. Any bank that
sorts onto page 2 or later (for example "ZZ TEST ...", or any bank once the
course holds more than one page of them) was reported missing. With the default
`--on-existing=fail` the importer then tried to CREATE the bank again (a
duplicate), failed with `created Item Bank "X" was not found in the course bank
list afterward`, and never imported the questions; `--on-existing=append` had
the same flaw. The post-create visibility check had the same page-1 limit.

Search box, verified live on the real Banks page (a course with 59 banks): it
is a textbox whose accessible name is "Search Banks" (visible label "Bank").
The list filters as you type, with no Enter key or button; results appear
within a few seconds; an exact-name search lists the matching banks on one
page; and when nothing matches the page shows the heading "No Results Found"
followed by "Your filter is set to "Courses" which will narrow what you can
search for. Try adjusting the filter to "Shared with Me"". The whole flow was
also verified live: a bank on page 2 is found through the search, and a
fresh-bank import of a 45-question ZIP succeeded with question types
preserved. Not verified: the zero-bank empty state (a course with zero banks
may render no search box).

Fix: every fresh navigation to the Banks list that is followed by a bank lookup
now also searches (a navigation discards the filter). `bankSearchTasks`:

1. locates the input (`markBankSearchInputJS`: placeholder, aria-label or label
   text containing "search banks", else an `input[type=search]`);
2. focuses it, backspaces whatever it already holds, and types the bank name
   with real key events (so React state updates; setting `.value` would not);
3. waits for the typed value to land, then for the filtered results
   (`bankSearchAppliedJS`: either the "No Results Found" empty state (matched case-insensitively, as is "no search results found"), or every body-row
   name contains the term). This stops a following one-shot read or click
   landing on the still-unfiltered first page. A timeout of this last wait is
   not fatal, since Canvas's matching rules are not documented; the existing
   polled exact-match checks (`bankExistsJS`, `clickBankRowJS`,
   `bankListQuestionCountJS`) remain the anti-race mechanism and decide.

Those checks still match the name exactly, so a search for "ABS Chapter 1" that
also lists "ABS Chapter 12" never matches the latter. The searching call sites
are the initial existence check, the post-create visibility check,
`recoverStuckImport`, `pollBankItemCount` and both list visits in
`renameBankUI`. The search runs in the same `run` call as the navigation, so
Import()'s run-call sequence is unchanged. The open-bank clicks in `Import()`
and `renameBankUI` are polled rather than one-shot, for the same re-render
reason.

Which name is searched: one name per visit, never a short wait deciding the
first name is missing.

- `pollBankItemCount` runs after the rename-back was confirmed, so it always
  searches and matches the final bank name only. A row under the pre-rename
  (QTI assessment) title belongs to some other bank, and matching it could
  report that bank's question count.
- `recoverStuckImport` can run before the rename, so it searches the requested
  name first and, when the row is missing and a second name exists,
  re-navigates and alternates to the pre-rename name (`bankSearchName`).

Identical bank names: the course can hold several banks with the same name,
and the name-based row helpers would use the first in the DOM.

- Before importing into an existing bank, when reopening after a rename, and in
  `pollBankItemCount` (as soon as the bank's row is listed, before the 30s
  count poll), the exact-name matches are counted and a count above one fails
  with `ambiguous: N banks named "X"` instead of guessing.
- The rename-back is different: the normal first run can find another bank
  already titled like the package (T), for example a stranded earlier run or a
  hand-made bank, so after a successful import two banks are named T. The
  importer knows its own bank (it is on that bank's detail page, `/banks/<id>`,
  just before `renameBankUI`), so `renameBankUI` takes the id, opens each
  duplicate in turn until the route carries that id (`bankIndexByID`), and
  clicks that row's "Edit bank" control (`editBankActionNthJS`). After the
  rename it reopens the bank under its new title and checks the id again
  (`verifyOpenedBankID`), so a wrong-bank rename is reported, not silent.
- The imported bank is always verified by id, even when a single row carries
  the title: the searched list can omit the imported bank while holding another
  bank with the package title, and that other bank must not be edited. Each
  matching row is opened and its route compared before anything is edited; if
  none is the imported bank, or when the bank's row is never listed (poll
  timeout; row 0 is never assumed), the rename fails without editing anything
  (`errImportedBankNotListed`, or the ambiguity error for several rows), and
  `Import()` says the import succeeded and gives the bank id and URL.
- Only when the importer's own bank cannot be identified does the rename fail
  with the ambiguity error, and what `Import()` may claim depends on the stage:
  - Before the new title was saved (selecting the bank to edit, the dialog):
    the import succeeded, the bank (id and URL) is still titled T and was not
    renamed. Nothing is deleted or guessed.
  - Save Changes clicked but the edit dialog never closed (the save may or
    may not have committed): the error wraps `errRenameOutcomeUnknown` and
    says the import succeeded (bank id and URL) and the rename was attempted
    with an unknown outcome, so check the title in Canvas. It claims neither
    "renamed" nor "not renamed".
  - (Stage note: because the edit control carries no bank id, tied rows are
    re-checked for the same count on the fresh visit, and the final
    reopen-by-new-title step is what detects the wrong bank being edited; the
    message therefore never claims that this bank was renamed.)
  - After the dialog closed and the new title was therefore saved (reloading the list and reopening the bank
    under it, e.g. because another bank already carries that name): the error
    wraps `errRenameUnverified` and says the import succeeded and the rename
    could not be verified, giving the bank id and URL and asking the user to
    check its title in Canvas. It never says the bank is still titled T.
- Follow-up hardening (review round): the imported bank's id is captured right
  after the open-bank click and used for the rename and for timeout recovery,
  which now accepts the reopened bank only if its route id matches (or, with
  no id, only if the searched name is unique); a freshly created bank is
  refused as ambiguous before any row is clicked; typing into the search box
  re-marks the input and runs under a short deadline (3 attempts) so a React
  remount cannot hang it; a whitespace-only `--bank-name` is rejected.
- Lookups are only trusted from a searched list that looks settled
  (`awaitSearchSettled`). A stale or full first page cannot show a duplicate
  that sits on page 2, so the "applied" predicate (`bankSearchAppliedJS`)
  accepts only the no-results state (with zero bank rows, so a bank titled "No
  Results Found" cannot pass for it) or a result list of fewer than a page (50)
  of rows that all contain the term; a full page of matches never settles. With
  no search box at all, only confirmed single-page evidence
  (`bankSingleListPageJS`) counts, in these checks too. The gate guards both
  "found" (uniqueness) and "not found": a missing exact match is permission to
  create the bank only if the searched list has settled, so 50+ matches cannot
  hide the exact-name bank on a later page and cause a duplicate. If the list
  never settles the import fails with "could not confirm the searched Banks
  list has settled".
- Residual risk, stated plainly: no Canvas completion signal for the filtered
  list is known, so settling is judged by stability only (`bankSearchStableJS`:
  the same row names, or the same empty state, for 3s with the input still
  equal to the term; any change restarts the window). This is best-effort, not
  proof of completeness. A duplicate that renders later than the window can
  still be missed; the consequence is that the first matching row is used.
  Ambiguity detection is best-effort.

Names with odd whitespace: the list's rendered text collapses runs of
whitespace, so a requested name containing them could never match its own row.
`--bank-name` (and `Import`) are trimmed and rejected if they contain runs of
whitespace or non-space whitespace (`NormalizeBankName`). Titles that come from
the package or the page (`ExpectedBankName`, the heading read back) are NOT
rewritten: the title is kept exactly as Canvas renders it (trimmed only), and
that raw title is what the search box, row lookups and edit controls address.
Folding is used for comparison only, on both sides: `collapseSpace` in Go and
`foldSpaceJS` in the page (runs of whitespace, including non-breaking spaces,
become one space) in the heading check and in the row/edit matchers, so a
package titled "Chapter\u00a01" is found whether it is spelled with the
non-breaking space or a plain one. The one exception is typing into the search
box: key events cannot type a non-breaking space (chromedp drops it), so the
term is typed folded, with plain spaces, and the typed-value and results checks
fold both sides. Whether Canvas's own search matches a plain-space term against
a title containing a non-breaking space has not been verified live; if it does
not, such a bank is not found through the search.

Existence is judged after settling: the initial existence poll can give up
before an exact-name row arrives, so `Import()` waits for the searched list to
settle and then re-reads existence once (`bankExistsNowJS`); the existing-bank
policy (fail/append) and the uniqueness check use that current result, and a
bank is created only when the settled re-read still shows no exact-name row.

No search box yet (a course with zero banks may render none, or it can appear
late): after the 10s locate wait the search keeps waiting, up to 30s more, for
EITHER the box (then it continues with typing, even though a full page of rows
is already rendered) OR positive evidence that the unfiltered list is a single
page: the Banks table (the table whose header has the Name and Questions
columns, not skeleton rows or other tables) has rendered with fewer than 50
rows (the page size), or the page shows an explicit empty state
(`bankSingleListPageJS`; the empty-state wording, including the typographic
apostrophe, is a guess, since the real one has not been seen). If neither is
established it fails.

Timing: the search adds typically a few seconds per list visit. The worst
case of one visit is 90s: the box only located at the very end of the fallback
wait (10s locate + 30s wait for the box or single-page evidence), then typing
(10s) and the filtered results (20s), then, on the uniqueness-checking visits,
the stable-list check (20s). `importTimeout` adds four worst-case visits (the
normal create-and-rename path: the initial check, the post-create check, and
the two `renameBankUI` visits). `pollBankItemCount`'s per-attempt budget is
200s and `recoverStuckImport`'s is 240s.

### The quiz builder's "Add from item bank" picker

`CreateRandomQuiz` selects the bank with `selectPickerBank`
(`internal/itembank/picker.go`). Observed on the live New Quizzes builder
(2026-12-24; same document as the page, no iframe; not re-checked since):

- The "Browse item banks" dialog renders its shell first and the rows about
  0.5s later. Its search box is `input[type=search]` (placeholder "Search
  Banks"). Typing filters by substring, server side, after about a 0.5s
  debounce: the old rows stay, then vanish and the dialog text shows
  "Loading...", then (0.7-1.0s in total) the filtered rows plus pagination, or
  "No Results Found".
- Each bank is a title button whose h2 text is the exact bank name. Its row also
  has duplicate, share, edit and delete buttons (never clicked); the dialog also
  has "create new bank" and "Return to quiz" buttons.
- 50 banks per page with numbered pagination (`nav[data-cid="Pagination"]`,
  `aria-current="page"` on the current page). No infinite scroll, no load-more
  control.
- Each search is `GET /api/banks?page=1&course_id=...&search=<term>`, visible in
  `performance.getEntriesByType('resource')` once it has finished.

Behaviour (selectors are named constants in `picker.go`):

1. Wait (10s) for the dialog's search box; its absence is `errPickerNoSearchBox`.
   There is no fallback without a box.
2. `performance.clearResourceTimings()`, then type the exact trimmed name.
3. The filter is complete only when, in one evaluation: the box holds the term;
   a finished 2xx `/api/banks` entry whose decoded `search` parameter equals the
   term exists (a failed or hung request never does); the dialog shows no
   "Loading"; and every title button contains the term (or there is "No Results Found"). Polled for up
   to 30s, else `errListNotConfirmed`.
4. In the same evaluation: one title button whose whitespace-folded text equals
   the name (case-sensitive) on a single-page result is clicked; several is
   ambiguous; none or "No Results Found" is "not found in picker"; more than
   one page of results is "not confirmed" and never clicked (a match could be
   on another page).

Unverified: whether Canvas folds whitespace when filtering (the fixture does
not; the typed term is whitespace-folded and compared folded). The "Loading..."
check is belt and braces (a spinner over stale rows); no test needs it, because
a pending search has no finished request entry.

A response for a shorter term (or the empty search) finishing after ours can
replace the rows with a superset list that lacks the target or is paginated, so
every rendered title must contain the term (case-insensitively, as the server
filters); otherwise the list is stale and polling continues (not confirmed at
the timeout). Residual: a stale list whose rows all contain the term, with no
"Loading...", is accepted; nothing observable exposes it. `responseStatus`
needs a current Chrome.

The worst case is about 83s (10s box, 3 typing attempts of 11s, 10s for the
typed value, 30s filter), so `CreateRandomQuiz`'s 360s budget holds (~295s).
`picker_browser_test.go` runs headless Chrome against a fixture that mimics the
markup above, with a real local `/api/banks`, and asserts exactly which button
was clicked in every case.

## Prior "suggested fix direction" (historical, superseded)

Earlier revisions of this doc (before the root cause above was known)
suggested treating all Item Bank import flakiness as a single UI/autosave
timing race and leaning further on retry/backoff. That direction was
correct for Symptom 1 but was never going to fix Symptom 2 — no amount of
retrying re-delivers a click event that chromedp's hit-test never actually
dispatched. Keep both symptom sections above distinct: Symptom 1 remains a
real, separate, still-relevant class of Canvas UI/autosave lag that the
existing `runResilient`/`isTimeoutLike`/recovery machinery correctly
handles; Symptom 2 required a different, non-timing fix.
