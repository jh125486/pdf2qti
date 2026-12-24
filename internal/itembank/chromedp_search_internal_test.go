// Whitebox tests cover the Banks-page search: pure name selection, the Import
// decision logic around a bank on a later list page, and the real search
// action plus the callers that depend on it (pollBankItemCount,
// recoverStuckImport) against a paginated fixture in a real headless browser
// (skipped when no Chrome-family binary is installed). renameBankUI's search
// calls are covered with a recording runner, since its dialog flow has no
// fixture.
package itembank

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/chromedp/chromedp"
)

func TestBankSearchTerms_Table(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct {
		name  string
		names []string
		want  []string
	}{
		{name: "none", names: nil, want: nil},
		{name: "single", names: []string{"Bank"}, want: []string{"Bank"}},
		{name: "trimmed", names: []string{"  Bank \n"}, want: []string{"Bank"}},
		{name: "blank dropped", names: []string{"", "  ", "Bank"}, want: []string{"Bank"}},
		{name: "order kept", names: []string{"Bank", "Renamed"}, want: []string{"Bank", "Renamed"}},
		{name: "duplicates dropped", names: []string{"Bank", "Renamed", " Bank"}, want: []string{"Bank", "Renamed"}},
		{name: "prefix names stay distinct", names: []string{"ABS Chapter 1", "ABS Chapter 12"}, want: []string{"ABS Chapter 1", "ABS Chapter 12"}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			if got := bankSearchTerms(tt.names...); !reflect.DeepEqual(got, tt.want) {
				t.Fatalf("bankSearchTerms(%q) = %q, want %q", tt.names, got, tt.want)
			}
		})
	}
}

func TestBankSearchName_Table(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct {
		name           string
		bank, expected string
		visit          int
		want           string
	}{
		{name: "first visit searches the requested name", bank: "Bank", expected: "Renamed", visit: 0, want: "Bank"},
		{name: "second visit alternates to the other name", bank: "Bank", expected: "Renamed", visit: 1, want: "Renamed"},
		{name: "third visit wraps around", bank: "Bank", expected: "Renamed", visit: 2, want: "Bank"},
		{name: "single name never alternates", bank: "Bank", visit: 3, want: "Bank"},
		{name: "same names collapse", bank: "Bank", expected: "Bank", visit: 1, want: "Bank"},
		{name: "no names", visit: 0, want: ""},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			if got := bankSearchName(tt.bank, tt.expected, tt.visit); got != tt.want {
				t.Fatalf("bankSearchName(%q, %q, %d) = %q, want %q", tt.bank, tt.expected, tt.visit, got, tt.want)
			}
		})
	}
}

// searchActionCode identifies bankSearchTasks' func literal, so a recording
// runner can tell the search action apart from the other actions in a run call.
var searchActionCode = reflect.ValueOf(bankSearchTasks("x")).Pointer()

func isSearchAction(a chromedp.Action[chromedp.Void]) bool {
	return reflect.ValueOf(a).Pointer() == searchActionCode
}

// TestChromedpImporterImport_BankSearch pins the decision logic around the
// search (findBank is mocked, so the page-2 behaviour itself is covered by the
// Chrome fixtures below): an existing bank is not re-created, the default fail
// policy reports it as existing, identically named banks are refused rather
// than guessed between, and every fresh navigation to the Banks list carries a
// search in the same run call (the post-create visibility check searches
// again, since navigating discards the filter).
func TestChromedpImporterImport_BankSearch(t *testing.T) {
	t.Parallel()
	wantCreateDialogJS := clickTextJS(buttonOrLinkTags, "Create Bank", false)
	for _, tt := range []struct {
		name         string
		found        bool
		nameCount    int
		onExisting   Existing
		wantErr      string
		wantSearches int // navigations that carried a search action
		wantCreate   bool
	}{
		{name: "existing bank, append: one searched navigation, no create", found: true, nameCount: 1, onExisting: ExistingAppend, wantSearches: 1},
		{name: "existing bank, fail policy: reports it exists", found: true, nameCount: 1, onExisting: ExistingFail, wantErr: `item bank "Bank" already exists`, wantSearches: 1},
		{name: "two identically named banks: ambiguous, nothing imported", found: true, nameCount: 2, onExisting: ExistingAppend, wantErr: `ambiguous: 2 banks named "Bank"`, wantSearches: 1},
		{name: "absent bank: created, then searched for again", found: false, onExisting: ExistingFail, wantSearches: 2, wantCreate: true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			searches := 0
			created := false
			importer := ChromedpImporter{
				run: func(_ context.Context, actions ...chromedp.Action[chromedp.Void]) error {
					if len(actions) == 3 && isSearchAction(actions[2]) {
						searches++
					}
					return nil
				},
				findBank:      func(_ context.Context, name string) (bool, error) { return tt.found, nil },
				bankNameCount: func(context.Context, string) (int, error) { return tt.nameCount, nil },
				evalBool: func(_ context.Context, js string) (bool, error) {
					if js == wantCreateDialogJS {
						created = true
					}
					return true, nil
				},
				location:      func(context.Context) (string, error) { return "https://canvas.example.edu/courses/7/banks/42", nil },
				bankItemCount: func(context.Context) (int, error) { return 0, nil },
			}
			_, err := importer.Import(t.Context(), &Request{
				BaseURL: "https://canvas.example.edu", BrowserURL: "http://127.0.0.1:9222", CourseID: "7",
				BankName: "Bank", Package: "quiz.zip", OnExisting: tt.onExisting,
			})
			if tt.wantErr == "" && err != nil {
				t.Fatalf("Import() error = %v", err)
			}
			if tt.wantErr != "" && (err == nil || !strings.Contains(err.Error(), tt.wantErr)) {
				t.Fatalf("Import() error = %v, want %q", err, tt.wantErr)
			}
			if searches != tt.wantSearches {
				t.Errorf("navigations with a search = %d, want %d", searches, tt.wantSearches)
			}
			if created != tt.wantCreate {
				t.Errorf("create-bank dialog opened = %v, want %v", created, tt.wantCreate)
			}
		})
	}
}

// TestRenameBankUI_SearchesBothTitles checks renameBankUI's two list visits
// (looking up the old title, then reopening the new one) each carry a search.
func TestRenameBankUI_SearchesBothTitles(t *testing.T) {
	t.Parallel()
	searches := 0
	run := func(_ context.Context, actions ...chromedp.Action[chromedp.Void]) error {
		if len(actions) == 3 && isSearchAction(actions[2]) {
			searches++
		}
		return nil
	}
	evalBool := func(context.Context, string) (bool, error) { return true, nil }
	if err := renameBankUI(t.Context(), run, evalBool, "https://canvas.example.edu/courses/7/banks", "Old Name", "New Name", ""); err != nil {
		t.Fatalf("renameBankUI() error = %v", err)
	}
	if searches != 2 {
		t.Fatalf("renameBankUI() list visits with a search = %d, want 2", searches)
	}
}

type fixtureBank struct {
	Name  string `json:"name"`
	Count string `json:"count"`
}

// bankFixtureOpts shapes the Canvas-like Banks page the fixture serves.
type bankFixtureOpts struct {
	noSearchBox bool // zero-bank course: no search input rendered
	renderDelay int  // ms before a search re-renders the list (the old list stays meanwhile)
	stagedMS    int  // when > 0, a search first renders only the first match, and the rest this many ms later
	lateBox     int  // ms before the search box is added to the page (0: present from the start)
}

// bankFixturePage models the Canvas Banks page: banks sorted ascending, only
// the first 50 rendered unfiltered ("page 1"), and a "Search Banks" box that
// re-renders asynchronously with every substring match, or "No search results
// found". Clicking a bank's name routes to /banks/42 and shows an Actions
// button, like the real list.
func bankFixturePage(banks []fixtureBank, o bankFixtureOpts) string {
	data, _ := json.Marshal(banks)
	search := `<label for="s">Bank</label><input id="s" type="text" placeholder="Search Banks">`
	if o.noSearchBox || o.lateBox > 0 {
		search = ""
	}
	return `<!doctype html><html><body>` + search + `
<div id="none" hidden><h2>No Results Found</h2><p>Your filter is set to "Courses" which will narrow what you can search for. Try adjusting the filter to "Shared with Me"</p></div>
<table><thead><tr><th>Name</th><th>Updated</th><th>Questions</th></tr></thead><tbody id="rows"></tbody></table>` + `
<script>
const all = ` + string(data) + `;
const rows = document.getElementById('rows');
function open() {
  history.pushState({}, '', '/courses/7/banks/42');
  const b = document.createElement('button'); b.setAttribute('aria-haspopup', 'true'); b.textContent = 'Actions'; document.body.appendChild(b);
}
function render(list) {
  rows.innerHTML = '';
  list.forEach(n => {
    const tr = document.createElement('tr');
    tr.innerHTML = '<td><button>' + n.name + '</button></td><td>Jan 1</td><td>' + n.count + '</td>';
    tr.querySelector('button').onclick = open;
    rows.appendChild(tr);
  });
  document.getElementById('none').hidden = list.length > 0;
  document.getElementById('none').style.display = list.length > 0 ? 'none' : 'block';
}
render(all.slice(0, 50));
document.getElementById('none').hidden = true;
function wire(box) {
  box.addEventListener('input', e => {
    const q = e.target.value.toLowerCase();
    const hits = all.filter(n => n.name.toLowerCase().includes(q)).slice(0, 50);
    if (` + fmt.Sprint(o.stagedMS) + ` > 0) {
      setTimeout(() => render(hits.slice(0, 1)), ` + fmt.Sprint(o.renderDelay) + `);
      setTimeout(() => render(hits), ` + fmt.Sprint(o.renderDelay+o.stagedMS) + `);
    } else {
      setTimeout(() => render(hits), ` + fmt.Sprint(o.renderDelay) + `);
    }
  });
}
const box = document.getElementById('s');
if (box) wire(box);
if (` + fmt.Sprint(o.lateBox) + ` > 0) setTimeout(() => {
  document.body.insertAdjacentHTML('afterbegin', '<label for="s">Bank</label><input id="s" type="text" placeholder="Search Banks">');
  wire(document.getElementById('s'));
}, ` + fmt.Sprint(o.lateBox) + `);
</script></body></html>`
}

// laterPageBanks is 55 filler banks sorted before the given extra banks, so
// the extras land on page 2 of the unfiltered list.
func laterPageBanks(extra ...fixtureBank) []fixtureBank {
	banks := make([]fixtureBank, 0, 55+len(extra))
	for i := range 55 {
		banks = append(banks, fixtureBank{Name: fmt.Sprintf("AA Filler %02d", i), Count: "1"})
	}
	return append(banks, extra...)
}

// TestBankSearchTasks_Chrome runs the real search action against the
// paginated fixture, asserting the result with ONE evaluation right after the
// action returns (no polling), which proves the action waited for the
// filtered list rather than returning on the stale first page. The "full first
// page, no search box" case takes about 40s: the 10s box wait plus the 30s
// single-page-evidence wait are the action's real timeouts.
func TestBankSearchTasks_Chrome(t *testing.T) {
	t.Parallel()
	browserCtx := startBankChrome(t)
	srv := fixtureServer(t)
	banks := laterPageBanks(fixtureBank{"ABS Chapter 12", "4"}, fixtureBank{"ZZ TEST Bank", "3"})
	delayed := bankFixtureOpts{renderDelay: 400}
	for _, tt := range []struct {
		name       string
		opts       bankFixtureOpts
		banks      []fixtureBank
		search     string // "" means no search action
		lookup     string
		wantExists bool
		wantErr    string // substring; "" means the action must succeed
	}{
		{name: "unfiltered page 1 hides a page-2 bank", opts: delayed, banks: banks, lookup: "ZZ TEST Bank", wantExists: false},
		{name: "search finds the page-2 bank", opts: delayed, banks: banks, search: "ZZ TEST Bank", lookup: "ZZ TEST Bank", wantExists: true},
		{name: "exact match only: Chapter 1 is not Chapter 12", opts: delayed, banks: banks, search: "ABS Chapter 1", lookup: "ABS Chapter 1", wantExists: false},
		{name: "exact match: Chapter 12 found", opts: delayed, banks: banks, search: "ABS Chapter 12", lookup: "ABS Chapter 12", wantExists: true},
		{name: "no results shows the no-results state", opts: delayed, banks: banks, search: "No Such Bank", lookup: "No Such Bank", wantExists: false},
		{name: "search box appears late (after the locate wait) on a full page", opts: bankFixtureOpts{lateBox: 12000, renderDelay: 200}, banks: banks, search: "ZZ TEST Bank", lookup: "ZZ TEST Bank", wantExists: true},
		{name: "no search box, one short page: unfiltered list is used", opts: bankFixtureOpts{noSearchBox: true}, banks: []fixtureBank{{"Only Bank", "2"}}, search: "Only Bank", lookup: "Only Bank", wantExists: true},
		{name: "no search box, full first page: error rather than guess", opts: bankFixtureOpts{noSearchBox: true}, banks: banks, search: "ZZ TEST Bank", lookup: "ZZ TEST Bank", wantErr: "not confirmed to be a single page"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			ctx := newTab(t, browserCtx)
			actions := []chromedp.Action[chromedp.Void]{
				chromedp.Navigate(fixtureURL(srv, "/courses/7/banks", bankFixturePage(tt.banks, tt.opts))),
				chromedp.WaitReady(chromedp.CSS("body")),
			}
			if tt.search != "" {
				actions = append(actions, bankSearchTasks(tt.search))
			}
			err := chromedp.Do(ctx, actions...)
			if tt.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
					t.Fatalf("search action error = %v, want it to contain %q", err, tt.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatalf("search action error = %v", err)
			}
			var exists bool
			if err := chromedp.Do(ctx, evaluateInto(bankExistsJS(jsString(tt.lookup)), &exists)); err != nil {
				t.Fatalf("evaluate bankExistsJS: %v", err)
			}
			if exists != tt.wantExists {
				t.Fatalf("bank %q visible right after the search = %v, want %v", tt.lookup, exists, tt.wantExists)
			}
		})
	}
}

// TestPollBankItemCount_Chrome_BankOnLaterPage drives the real
// pollBankItemCount: a bank on page 2 is only readable because the attempt
// searches, and a different bank still listed under the pre-rename title (with
// a matching count) must never be reported as the bank's count. The count poll
// timeout is shortened, since a never-matching count burns it three times.
func TestPollBankItemCount_Chrome_BankOnLaterPage(t *testing.T) {
	t.Parallel()
	browserCtx := startBankChrome(t)
	srv := fixtureServer(t)
	for _, tt := range []struct {
		name    string
		banks   []fixtureBank
		primary string
		want    int
		wantErr string // substring; "" means success
	}{
		{name: "bank on page 2", banks: laterPageBanks(fixtureBank{"ZZ Target", "76"}), primary: "ZZ Target", want: 76},
		{name: "stray bank under the pre-rename name with a matching count, real bank lagging", banks: laterPageBanks(fixtureBank{"ZZ Renamed", "76"}, fixtureBank{"ZZ Target", "70"}), primary: "ZZ Target", want: 76, wantErr: "waiting for function failed: timeout"},
		{name: "identically named banks are ambiguous", banks: laterPageBanks(fixtureBank{"ZZ Target", "76"}, fixtureBank{"ZZ Target", "76"}), primary: "ZZ Target", want: 76, wantErr: `ambiguous: 2 banks named "ZZ Target"`},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			ctx := newTab(t, browserCtx)
			banksURL := fixtureURL(srv, "/courses/7/banks", bankFixturePage(tt.banks, bankFixtureOpts{renderDelay: 300}))
			// Start the tab (as Import() has by this point): a derived
			// per-attempt context that first starts the target would close it
			// when cancelled.
			if err := chromedp.Do(ctx, chromedp.Navigate(banksURL), chromedp.WaitReady(chromedp.CSS("body"))); err != nil {
				t.Fatalf("navigate fixture: %v", err)
			}
			got, err := ChromedpImporter{countPollTimeout: 2 * time.Second}.pollBankItemCount(ctx, chromedp.Do, banksURL, tt.primary, tt.want)
			if tt.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
					t.Fatalf("pollBankItemCount() = %d, %v; want an error containing %q", got, err, tt.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatalf("pollBankItemCount() error = %v", err)
			}
			if got != tt.want {
				t.Fatalf("pollBankItemCount() = %d, want %d", got, tt.want)
			}
		})
	}
}

// TestEnsureUniqueBankViaRun_Chrome counts exact-name matches in the real
// list: a name used twice is refused, and a name that merely prefixes another
// bank's title is not a duplicate.
func TestEnsureUniqueBankViaRun_Chrome(t *testing.T) {
	t.Parallel()
	browserCtx := startBankChrome(t)
	srv := fixtureServer(t)
	banks := []fixtureBank{{"Dup", "1"}, {"Dup", "2"}, {"Solo", "3"}, {"Solo 2", "4"}}
	for _, tt := range []struct {
		name    string
		bank    string
		wantErr string
	}{
		{name: "duplicate names", bank: "Dup", wantErr: `ambiguous: 2 banks named "Dup"`},
		{name: "unique name that prefixes another", bank: "Solo"},
		{name: "absent name", bank: "Nope"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			ctx := newTab(t, browserCtx)
			if err := chromedp.Do(ctx, chromedp.Navigate(fixtureURL(srv, "/courses/7/banks", bankFixturePage(banks, bankFixtureOpts{}))), chromedp.WaitReady(chromedp.CSS("body"))); err != nil {
				t.Fatalf("navigate fixture: %v", err)
			}
			err := ensureUniqueBankViaRun(ctx, chromedp.Do, tt.bank)
			if tt.wantErr == "" && err != nil {
				t.Fatalf("ensureUniqueBankViaRun(%q) error = %v", tt.bank, err)
			}
			if tt.wantErr != "" && (err == nil || !strings.Contains(err.Error(), tt.wantErr)) {
				t.Fatalf("ensureUniqueBankViaRun(%q) error = %v, want %q", tt.bank, err, tt.wantErr)
			}
		})
	}
}

// TestRenameBankUI_Chrome_DuplicateTitles: renaming a bank whose old title is
// shared by two banks is refused before any dialog opens.
func TestRenameBankUI_Chrome_DuplicateTitles(t *testing.T) {
	t.Parallel()
	browserCtx := startBankChrome(t)
	srv := fixtureServer(t)
	ctx := newTab(t, browserCtx)
	banksURL := fixtureURL(srv, "/courses/7/banks", bankFixturePage([]fixtureBank{{"Old Name", "1"}, {"Old Name", "2"}}, bankFixtureOpts{}))
	if err := chromedp.Do(ctx, chromedp.Navigate(banksURL), chromedp.WaitReady(chromedp.CSS("body"))); err != nil {
		t.Fatalf("navigate fixture: %v", err)
	}
	err := renameBankUI(ctx, chromedp.Do, nil, banksURL, "Old Name", "New Name", "")
	if err == nil || !errors.Is(err, errAmbiguousBank) || !strings.Contains(err.Error(), `ambiguous: 2 banks named "Old Name"`) {
		t.Fatalf("renameBankUI() error = %v, want an ambiguity error", err)
	}
}

// TestRecoverStuckImport_BankOnLaterPage_Chrome drives the real
// recoverStuckImport against a bank on page 2, including one listed under the
// pre-rename name (the recovery re-navigates and searches the other name when
// the row is missing).
func TestRecoverStuckImport_BankOnLaterPage_Chrome(t *testing.T) {
	t.Parallel()
	browserCtx := startBankChrome(t)
	srv := fixtureServer(t)
	for _, tt := range []struct {
		name              string
		banks             []fixtureBank
		primary, fallback string
		baseline          int
		want              bool
	}{
		{name: "count grew past baseline", banks: laterPageBanks(fixtureBank{"ZZ Target", "76"}), primary: "ZZ Target", baseline: 3, want: true},
		{name: "count did not grow", banks: laterPageBanks(fixtureBank{"ZZ Target", "3"}), primary: "ZZ Target", baseline: 3, want: false},
		{name: "listed under the pre-rename name", banks: laterPageBanks(fixtureBank{"ZZ Renamed", "76"}), primary: "ZZ Target", fallback: "ZZ Renamed", baseline: 3, want: true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			ctx := newTab(t, browserCtx)
			banksURL := fixtureURL(srv, "/courses/7/banks", bankFixturePage(tt.banks, bankFixtureOpts{renderDelay: 300}))
			if err := chromedp.Do(ctx, chromedp.Navigate(banksURL), chromedp.WaitReady(chromedp.CSS("body"))); err != nil {
				t.Fatalf("navigate fixture: %v", err)
			}
			if got := (ChromedpImporter{}).recoverStuckImport(ctx, chromedp.Do, banksURL, tt.primary, tt.fallback, tt.baseline, ""); got != tt.want {
				t.Fatalf("recoverStuckImport() = %v, want %v", got, tt.want)
			}
		})
	}
}

// renameFixturePage models the Banks list with working rename: rows carry an
// id, clicking a name routes to /courses/7/banks/<id>, "Edit bank <name>" opens
// a dialog with the name in an input and a "Save Changes" button, and the
// names persist in localStorage (under key) across the fresh navigations the
// importer makes. window.banksState() returns the saved list.
func renameFixturePage(key string, banks []renameFixtureBank) string {
	data, _ := json.Marshal(banks)
	return `<!doctype html><html><body>
<label for="s">Bank</label><input id="s" type="text" placeholder="Search Banks">
<table><thead><tr><th>Name</th><th>Updated</th><th>Questions</th><th></th></tr></thead><tbody id="rows"></tbody></table>
<script>
const KEY = ` + jsString(key) + `;
if (!localStorage.getItem(KEY)) localStorage.setItem(KEY, JSON.stringify(` + string(data) + `));
const state = () => JSON.parse(localStorage.getItem(KEY));
window.banksState = state;
const rows = document.getElementById('rows');
let filter = '';
function openBank(id) {
  history.pushState({}, '', '/courses/7/banks/' + id);
  const b = document.createElement('button'); b.setAttribute('aria-haspopup', 'true'); b.textContent = 'Actions'; document.body.appendChild(b);
}
function edit(bank) {
  const d = document.createElement('div'); d.setAttribute('role', 'dialog');
  d.innerHTML = '<input type="text"><button>Save Changes</button>';
  d.querySelector('input').value = bank.name;
  d.querySelector('button').onclick = () => {
    const name = d.querySelector('input').value;
    localStorage.setItem(KEY, JSON.stringify(state().map(x => x.id === bank.id ? Object.assign({}, x, {name}) : x)));
    d.remove(); render();
  };
  document.body.appendChild(d);
}
function render() {
  rows.innerHTML = '';
  state().filter(b => b.name.replace(/\u00a0/g, ' ').toLowerCase().includes(filter.replace(/\u00a0/g, ' '))).forEach(b => {
    const tr = document.createElement('tr');
    tr.innerHTML = '<td><button class="n"></button></td><td>Jan 1</td><td>3</td><td><button class="e"></button></td>';
    tr.querySelector('.n').textContent = b.name;
    tr.querySelector('.e').textContent = 'Edit bank ' + b.name;
    tr.querySelector('.n').onclick = () => openBank(b.id);
    tr.querySelector('.e').onclick = () => edit(b);
    rows.appendChild(tr);
  });
}
render();
document.getElementById('s').addEventListener('input', e => { filter = e.target.value.toLowerCase(); setTimeout(render, 150); });
</script></body></html>`
}

type renameFixtureBank struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

// TestRenameBankUI_Chrome_DuplicateTitleBySavedID covers the normal first-run
// case: another bank already carries the package's title T, so after the
// import two banks are named T. The importer knows its own bank by id, so it
// must rename exactly that one (whichever row it is), and fail with the
// ambiguity error only when its bank cannot be identified.
func TestRenameBankUI_Chrome_DuplicateTitleBySavedID(t *testing.T) {
	t.Parallel()
	browserCtx := startBankChrome(t)
	srv := fixtureServer(t)
	for _, tt := range []struct {
		name    string
		banks   []renameFixtureBank
		bankID  string
		wantErr string // substring; "" means success
		want    map[string]string
	}{
		{name: "imported bank is the second duplicate", banks: []renameFixtureBank{{"1", "T"}, {"2", "T"}}, bankID: "2", want: map[string]string{"1": "T", "2": "X"}},
		{name: "imported bank is the first duplicate", banks: []renameFixtureBank{{"2", "T"}, {"1", "T"}}, bankID: "2", want: map[string]string{"1": "T", "2": "X"}},
		{name: "three duplicates, imported bank in the middle", banks: []renameFixtureBank{{"1", "T"}, {"5", "T"}, {"9", "T"}}, bankID: "5", want: map[string]string{"1": "T", "5": "X", "9": "T"}},
		{name: "unique title renames without identifying by id", banks: []renameFixtureBank{{"2", "T"}, {"1", "Other"}}, bankID: "2", want: map[string]string{"1": "Other", "2": "X"}},
		{name: "unknown bank id: ambiguous, nothing renamed", banks: []renameFixtureBank{{"1", "T"}, {"2", "T"}}, bankID: "99", wantErr: `ambiguous: 2 banks named "T"`, want: map[string]string{"1": "T", "2": "T"}},
		{name: "no bank id: ambiguous, nothing renamed", banks: []renameFixtureBank{{"1", "T"}, {"2", "T"}}, bankID: "", wantErr: `ambiguous: 2 banks named "T"`, want: map[string]string{"1": "T", "2": "T"}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			ctx := newTab(t, browserCtx)
			banksURL := fixtureURL(srv, "/courses/7/banks", renameFixturePage(t.Name(), tt.banks))
			if err := chromedp.Do(ctx, chromedp.Navigate(banksURL), chromedp.WaitReady(chromedp.CSS("body"))); err != nil {
				t.Fatalf("navigate fixture: %v", err)
			}
			err := renameBankUI(ctx, chromedp.Do, nil, banksURL, "T", "X", tt.bankID)
			if tt.wantErr == "" && err != nil {
				t.Fatalf("renameBankUI() error = %v", err)
			}
			if tt.wantErr != "" && (err == nil || !errors.Is(err, errAmbiguousBank) || !strings.Contains(err.Error(), tt.wantErr)) {
				t.Fatalf("renameBankUI() error = %v, want an ambiguity error containing %q", err, tt.wantErr)
			}
			var saved []renameFixtureBank
			if err := chromedp.Do(ctx, evaluateInto(`window.banksState()`, &saved)); err != nil {
				t.Fatalf("read saved banks: %v", err)
			}
			got := map[string]string{}
			for _, b := range saved {
				got[b.ID] = b.Name
			}
			if !reflect.DeepEqual(got, tt.want) {
				t.Fatalf("saved bank names = %v, want %v", got, tt.want)
			}
		})
	}
}

// TestChromedpImporterImport_RenameAmbiguousSaysImportSucceeded: when the
// imported bank cannot be told apart from another bank with the package's
// title, the error must say the import succeeded and name the bank to fix by
// hand, without suggesting deleting anything.
func TestChromedpImporterImport_RenameAmbiguousSaysImportSucceeded(t *testing.T) {
	t.Parallel()
	importer := ChromedpImporter{
		run:           func(context.Context, ...chromedp.Action[chromedp.Void]) error { return nil },
		findBank:      func(context.Context, string) (bool, error) { return true, nil },
		bankNameCount: oneBankNamed,
		evalBool:      func(context.Context, string) (bool, error) { return true, nil },
		bankItemCount: func(context.Context) (int, error) { return 0, nil },
		bankTitle:     func(context.Context) (string, error) { return "T", nil },
		location:      func(context.Context) (string, error) { return "https://canvas.example.edu/courses/7/banks/42", nil },
		renameBank: func(context.Context, string, string) error {
			return newAmbiguousBankErr(2, "T")
		},
	}
	_, err := importer.Import(t.Context(), &Request{
		BaseURL: "https://canvas.example.edu", BrowserURL: "http://127.0.0.1:9222", CourseID: "7",
		BankName: "X", ExpectedBankName: "T", Package: "quiz.zip", OnExisting: ExistingAppend,
	})
	if err == nil {
		t.Fatal("Import() error = nil, want the rename failure")
	}
	for _, want := range []string{"the import succeeded", `Item Bank "42"`, "banks/42", `titled "T"`, `ambiguous: 2 banks named "T"`} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("Import() error = %q, want it to contain %q", err, want)
		}
	}
	if strings.Contains(err.Error(), "delete") {
		t.Errorf("Import() error = %q, must not suggest deleting banks", err)
	}
}

// TestChromedpImporterEnsureUniqueBank_Chrome_StalePage: an exact-name bank on
// page 1 whose first page is entirely made of matches of the term, plus an
// identically named bank on page 2, with search results that arrive late. A
// uniqueness count taken from the stale (or any full) first page would see one
// bank and open it silently, so the check must fail safely instead of
// reporting the bank unique. A search that does settle on fewer than a page of
// rows still finds the duplicate.
func TestChromedpImporterEnsureUniqueBank_Chrome_StalePage(t *testing.T) {
	t.Parallel()
	browserCtx := startBankChrome(t)
	srv := fixtureServer(t)
	full := make([]fixtureBank, 0, 51)
	full = append(full, fixtureBank{"ZZ Dup", "1"})
	for i := range 49 {
		full = append(full, fixtureBank{fmt.Sprintf("ZZ Dup %02d", i), "1"})
	}
	full = append(full, fixtureBank{"ZZ Dup", "2"}) // page 2
	short := []fixtureBank{{"ZZ Dup", "1"}, {"ZZ Dup 1", "1"}, {"ZZ Dup", "2"}}
	for _, tt := range []struct {
		name    string
		banks   []fixtureBank
		opts    bankFixtureOpts
		wantErr string
	}{
		{name: "full page of matches hides the duplicate: refused", banks: full, opts: bankFixtureOpts{renderDelay: 1500}, wantErr: "could not confirm the searched Banks list"},
		{name: "settled short result list shows the duplicate", banks: short, opts: bankFixtureOpts{renderDelay: 1500}, wantErr: `ambiguous: 2 banks named "ZZ Dup"`},
		{name: "staged render: first match alone, duplicate 2s later", banks: short, opts: bankFixtureOpts{renderDelay: 300, stagedMS: 2000}, wantErr: `ambiguous: 2 banks named "ZZ Dup"`},
		{name: "staged render: first match alone, duplicate 1s later", banks: short, opts: bankFixtureOpts{renderDelay: 300, stagedMS: 1000}, wantErr: `ambiguous: 2 banks named "ZZ Dup"`},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			ctx := newTab(t, browserCtx)
			banksURL := fixtureURL(srv, "/courses/7/banks", bankFixturePage(tt.banks, tt.opts))
			if err := chromedp.Do(ctx, chromedp.Navigate(banksURL), chromedp.WaitReady(chromedp.CSS("body")), bankSearchTasks("ZZ Dup")); err != nil {
				t.Fatalf("search: %v", err)
			}
			err := ChromedpImporter{}.ensureUniqueBank(ctx, chromedp.Do, "ZZ Dup")
			if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
				t.Fatalf("ensureUniqueBank() error = %v, want it to contain %q", err, tt.wantErr)
			}
		})
	}
}

// TestRenameBankUI_Chrome_FailureAfterSaveIsUnverified: a failure after the
// new title was saved (here another bank already carries it, so reopening is
// ambiguous) is reported as an unverified rename, never as "not renamed".
func TestRenameBankUI_Chrome_FailureAfterSaveIsUnverified(t *testing.T) {
	t.Parallel()
	browserCtx := startBankChrome(t)
	srv := fixtureServer(t)
	ctx := newTab(t, browserCtx)
	banksURL := fixtureURL(srv, "/courses/7/banks", renameFixturePage(t.Name(), []renameFixtureBank{{"1", "X"}, {"2", "T"}}))
	if err := chromedp.Do(ctx, chromedp.Navigate(banksURL), chromedp.WaitReady(chromedp.CSS("body"))); err != nil {
		t.Fatalf("navigate fixture: %v", err)
	}
	err := renameBankUI(ctx, chromedp.Do, nil, banksURL, "T", "X", "2")
	if err == nil || !errors.Is(err, errRenameUnverified) || !errors.Is(err, errAmbiguousBank) {
		t.Fatalf("renameBankUI() error = %v, want errRenameUnverified wrapping the ambiguity", err)
	}
	var saved []renameFixtureBank
	if err := chromedp.Do(ctx, evaluateInto(`window.banksState()`, &saved)); err != nil {
		t.Fatalf("read saved banks: %v", err)
	}
	if len(saved) != 2 || saved[1].Name != "X" {
		t.Fatalf("saved banks = %v, want bank 2 already titled X (the rename was saved)", saved)
	}
}

// TestChromedpImporterImport_RenameUnverifiedDoesNotClaimOldTitle: the import
// error after a saved-but-unverified rename must not say the bank is still
// titled with the old name or was not renamed.
func TestChromedpImporterImport_RenameUnverifiedDoesNotClaimOldTitle(t *testing.T) {
	t.Parallel()
	importer := ChromedpImporter{
		run:           func(context.Context, ...chromedp.Action[chromedp.Void]) error { return nil },
		findBank:      func(context.Context, string) (bool, error) { return true, nil },
		bankNameCount: oneBankNamed,
		evalBool:      func(context.Context, string) (bool, error) { return true, nil },
		bankItemCount: func(context.Context) (int, error) { return 0, nil },
		bankTitle:     func(context.Context) (string, error) { return "T", nil },
		location:      func(context.Context) (string, error) { return "https://canvas.example.edu/courses/7/banks/42", nil },
		renameBank: func(context.Context, string, string) error {
			return fmt.Errorf("%w: %w", errRenameUnverified, newAmbiguousBankErr(2, "X"))
		},
	}
	_, err := importer.Import(t.Context(), &Request{
		BaseURL: "https://canvas.example.edu", BrowserURL: "http://127.0.0.1:9222", CourseID: "7",
		BankName: "X", ExpectedBankName: "T", Package: "quiz.zip", OnExisting: ExistingAppend,
	})
	if err == nil {
		t.Fatal("Import() error = nil, want the rename failure")
	}
	for _, want := range []string{"the import succeeded", "banks/42", "could not be verified"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("Import() error = %q, want it to contain %q", err, want)
		}
	}
	for _, bad := range []string{"still titled", "was not renamed", "not renamed"} {
		if strings.Contains(err.Error(), bad) {
			t.Errorf("Import() error = %q, must not contain %q", err, bad)
		}
	}
}

func TestCollapseSpace_Table(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct{ name, in, want string }{
		{name: "plain", in: "Chapter 1", want: "Chapter 1"},
		{name: "non-breaking space", in: "Chapter\u00a01", want: "Chapter 1"},
		{name: "run of mixed spaces", in: " Chapter \u00a0\t 1 ", want: "Chapter 1"},
		{name: "next line char", in: "Chapter\u00851", want: "Chapter 1"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			if got := collapseSpace(tt.in); got != tt.want {
				t.Fatalf("collapseSpace(%q) = %q, want %q", tt.in, got, tt.want)
			}
		})
	}
}

// TestBankTitleMatchesJS_Chrome: the page-side title fold matches the Go-side
// one, so a package title containing non-breaking spaces matches its heading.
func TestBankTitleMatchesJS_Chrome(t *testing.T) {
	t.Parallel()
	browserCtx := startBankChrome(t)
	srv := fixtureServer(t)
	for _, tt := range []struct {
		name, heading, title string
		want                 bool
	}{
		{name: "raw nbsp title, nbsp heading", heading: "Chapter&nbsp;1", title: "Chapter\u00a01", want: true},
		{name: "folded title, nbsp heading", heading: "Chapter&nbsp;1", title: "Chapter 1", want: true},
		{name: "nbsp run in heading", heading: "  Chapter&nbsp;&nbsp; 1 ", title: "Chapter 1", want: true},
		{name: "plain", heading: "Chapter 1", title: "Chapter 1", want: true},
		{name: "different title", heading: "Chapter&nbsp;2", title: "Chapter 1", want: false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			ctx := newTab(t, browserCtx)
			var got bool
			url := fixtureURL(srv, "/courses/7/banks/42", "<!doctype html><body><h1>"+tt.heading+"</h1></body>")
			if err := chromedp.Do(ctx, chromedp.Navigate(url), chromedp.WaitReady(chromedp.CSS("body")), evaluateInto(bankTitleMatchesJS(tt.title), &got)); err != nil {
				t.Fatalf("evaluate: %v", err)
			}
			if got != tt.want {
				t.Fatalf("bankTitleMatchesJS(%q) = %v, want %v", tt.title, got, tt.want)
			}
		})
	}
}

// TestRenameBankUI_Chrome_NBSPTitle runs the whole rename path (search, find
// the row, edit, save, reopen) for a title containing a non-breaking space,
// addressed with the raw title as the page renders it; the row and edit
// matchers also accept the folded spelling.
func TestRenameBankUI_Chrome_NBSPTitle(t *testing.T) {
	t.Parallel()
	browserCtx := startBankChrome(t)
	srv := fixtureServer(t)
	ctx := newTab(t, browserCtx)
	banksURL := fixtureURL(srv, "/courses/7/banks", renameFixturePage(t.Name(), []renameFixtureBank{{"1", "Chapter\u00a01"}, {"2", "Other"}}))
	if err := chromedp.Do(ctx, chromedp.Navigate(banksURL), chromedp.WaitReady(chromedp.CSS("body"))); err != nil {
		t.Fatalf("navigate fixture: %v", err)
	}
	if err := renameBankUI(ctx, chromedp.Do, nil, banksURL, "Chapter\u00a01", "Chapter 1", "1"); err != nil {
		t.Fatalf("renameBankUI() error = %v", err)
	}
	var saved []renameFixtureBank
	if err := chromedp.Do(ctx, evaluateInto(`window.banksState()`, &saved)); err != nil {
		t.Fatalf("read saved banks: %v", err)
	}
	if len(saved) != 2 || saved[0].Name != "Chapter 1" || saved[1].Name != "Other" {
		t.Fatalf("saved banks = %q, want bank 1 renamed to the plain-space title", saved)
	}
	// The folded spelling finds the NBSP row too.
	var exists bool
	if err := chromedp.Do(ctx, chromedp.Navigate(fixtureURL(srv, "/courses/7/banks", renameFixturePage(t.Name()+"b", []renameFixtureBank{{"1", "Chapter\u00a01"}}))), chromedp.WaitReady(chromedp.CSS("body")), evaluateInto(bankExistsJS(jsString("Chapter 1")), &exists)); err != nil {
		t.Fatalf("evaluate: %v", err)
	}
	if !exists {
		t.Fatal("bankExistsJS(\"Chapter 1\") = false against a row titled with a non-breaking space")
	}
}

// TestChromedpImporterImport_ExistsAfterSettling: the exact-name row only
// shows up in the re-read after the list settled (after the initial existence
// poll gave up). The existing-bank policy must use that result: nothing is
// created, and the fail policy reports the bank as existing.
func TestChromedpImporterImport_ExistsAfterSettling(t *testing.T) {
	t.Parallel()
	wantCreateDialogJS := clickTextJS(buttonOrLinkTags, "Create Bank", false)
	importer := ChromedpImporter{
		run:           func(context.Context, ...chromedp.Action[chromedp.Void]) error { return nil },
		bankNameCount: oneBankNamed,
		evalBool: func(_ context.Context, js string) (bool, error) {
			switch js {
			case bankExistsJS(jsString("Bank")):
				return false, nil // initial poll: not there yet
			case bankSearchStableJS("Bank"):
				return true, nil
			case bankExistsNowJS(jsString("Bank")):
				return true, nil // arrived while settling
			case wantCreateDialogJS:
				return true, errors.New("must not create: the bank exists")
			}
			return true, nil
		},
	}
	_, err := importer.Import(t.Context(), &Request{
		BaseURL: "https://canvas.example.edu", BrowserURL: "http://127.0.0.1:9222", CourseID: "7",
		BankName: "Bank", Package: "quiz.zip", OnExisting: ExistingFail,
	})
	if err == nil || !strings.Contains(err.Error(), `item bank "Bank" already exists`) {
		t.Fatalf("Import() error = %v, want the already-exists error", err)
	}
}

// TestChromedpImporterImport_UnsettledSearchDoesNotCreate: a missing exact
// match is only permission to create when the searched list has settled.
func TestChromedpImporterImport_UnsettledSearchDoesNotCreate(t *testing.T) {
	t.Parallel()
	wantCreateDialogJS := clickTextJS(buttonOrLinkTags, "Create Bank", false)
	for _, tt := range []struct {
		name       string
		settled    bool
		wantErr    string
		wantCreate bool
	}{
		{name: "list never settles: refused, nothing created", settled: false, wantErr: "could not confirm the searched Banks list"},
		{name: "settled list without the bank: created", settled: true, wantCreate: true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			created := false
			existsCalls := 0
			importer := ChromedpImporter{
				run:           func(context.Context, ...chromedp.Action[chromedp.Void]) error { return nil },
				bankNameCount: oneBankNamed,
				evalBool: func(_ context.Context, js string) (bool, error) {
					switch js {
					case bankExistsNowJS(jsString("Bank")):
						return false, nil
					case bankExistsJS(jsString("Bank")):
						// Absent on the initial check, visible after creation.
						existsCalls++
						return existsCalls > 1, nil
					case bankSearchStableJS("Bank"):
						return tt.settled, nil
					case wantCreateDialogJS:
						created = true
					}
					return true, nil
				},
				location:      func(context.Context) (string, error) { return "https://canvas.example.edu/courses/7/banks/42", nil },
				bankItemCount: func(context.Context) (int, error) { return 0, nil },
			}
			_, err := importer.Import(t.Context(), &Request{
				BaseURL: "https://canvas.example.edu", BrowserURL: "http://127.0.0.1:9222", CourseID: "7",
				BankName: "Bank", Package: "quiz.zip", OnExisting: ExistingAppend,
			})
			if tt.wantErr == "" && err != nil {
				t.Fatalf("Import() error = %v", err)
			}
			if tt.wantErr != "" && (err == nil || !strings.Contains(err.Error(), tt.wantErr)) {
				t.Fatalf("Import() error = %v, want %q", err, tt.wantErr)
			}
			if created != tt.wantCreate {
				t.Fatalf("create-bank dialog opened = %v, want %v", created, tt.wantCreate)
			}
		})
	}
}

// TestEnsureUniqueBank_Chrome_NoSearchBox: on the supported no-search-box
// fallback (a short unfiltered list) the settled check accepts the confirmed
// single page instead of timing out, so duplicates are still detected.
func TestEnsureUniqueBank_Chrome_NoSearchBox(t *testing.T) {
	t.Parallel()
	browserCtx := startBankChrome(t)
	srv := fixtureServer(t)
	banks := []fixtureBank{{"Dup", "1"}, {"Dup", "2"}, {"Solo", "3"}}
	for _, tt := range []struct {
		name, bank, wantErr string
	}{
		{name: "duplicate found on the single page", bank: "Dup", wantErr: `ambiguous: 2 banks named "Dup"`},
		{name: "unique bank accepted", bank: "Solo"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			ctx := newTab(t, browserCtx)
			banksURL := fixtureURL(srv, "/courses/7/banks", bankFixturePage(banks, bankFixtureOpts{noSearchBox: true}))
			if err := chromedp.Do(ctx, chromedp.Navigate(banksURL), chromedp.WaitReady(chromedp.CSS("body")), bankSearchTasks(tt.bank)); err != nil {
				t.Fatalf("search: %v", err)
			}
			err := ChromedpImporter{}.ensureUniqueBank(ctx, chromedp.Do, tt.bank)
			if tt.wantErr == "" && err != nil {
				t.Fatalf("ensureUniqueBank() error = %v", err)
			}
			if tt.wantErr != "" && (err == nil || !strings.Contains(err.Error(), tt.wantErr)) {
				t.Fatalf("ensureUniqueBank() error = %v, want %q", err, tt.wantErr)
			}
		})
	}
}

// TestBankSearchAppliedJS_Chrome_EmptyStateNeedsZeroRows: a bank whose title
// contains "No Results Found" must not pass for the empty state on a full page.
func TestBankSearchAppliedJS_Chrome_EmptyStateNeedsZeroRows(t *testing.T) {
	t.Parallel()
	browserCtx := startBankChrome(t)
	srv := fixtureServer(t)
	full := make([]fixtureBank, 0, 51)
	for i := range 49 {
		full = append(full, fixtureBank{fmt.Sprintf("Zed %02d", i), "1"})
	}
	full = append(full, fixtureBank{"Zed No Results Found", "1"}, fixtureBank{"Zed Later", "1"})
	ctx := newTab(t, browserCtx)
	url := fixtureURL(srv, "/courses/7/banks", bankFixturePage(full, bankFixtureOpts{renderDelay: 100}))
	if err := chromedp.Do(ctx, chromedp.Navigate(url), chromedp.WaitReady(chromedp.CSS("body")), bankSearchTasks("Zed")); err != nil {
		t.Fatalf("search: %v", err)
	}
	var applied bool
	if err := chromedp.Do(ctx, evaluateInto(bankSearchAppliedJS("Zed"), &applied)); err != nil {
		t.Fatalf("evaluate: %v", err)
	}
	if applied {
		t.Fatal("bankSearchAppliedJS() = true on a full page holding a bank titled \"No Results Found\", want false")
	}
}

// TestRenameBankUI_Chrome_ImportedBankNotListed: the searched list omits the
// imported bank but holds ANOTHER bank with the package title. Nothing may be
// edited: the other bank keeps its title and the error says so.
func TestRenameBankUI_Chrome_ImportedBankNotListed(t *testing.T) {
	t.Parallel()
	browserCtx := startBankChrome(t)
	srv := fixtureServer(t)
	ctx := newTab(t, browserCtx)
	banksURL := fixtureURL(srv, "/courses/7/banks", renameFixturePage(t.Name(), []renameFixtureBank{{"1", "T"}}))
	if err := chromedp.Do(ctx, chromedp.Navigate(banksURL), chromedp.WaitReady(chromedp.CSS("body"))); err != nil {
		t.Fatalf("navigate fixture: %v", err)
	}
	err := renameBankUI(ctx, chromedp.Do, nil, banksURL, "T", "X", "2")
	if err == nil || !errors.Is(err, errImportedBankNotListed) || errors.Is(err, errRenameUnverified) {
		t.Fatalf("renameBankUI() error = %v, want errImportedBankNotListed (and no rename attempted)", err)
	}
	var saved []renameFixtureBank
	if err := chromedp.Do(ctx, evaluateInto(`window.banksState()`, &saved)); err != nil {
		t.Fatalf("read saved banks: %v", err)
	}
	if len(saved) != 1 || saved[0].Name != "T" {
		t.Fatalf("saved banks = %v, want the other bank still titled T", saved)
	}
}

// TestChromedpImporterImport_RenameNotListedSaysImportSucceeded: the import
// error names the bank and says nothing was edited.
func TestChromedpImporterImport_RenameNotListedSaysImportSucceeded(t *testing.T) {
	t.Parallel()
	importer := ChromedpImporter{
		run:           func(context.Context, ...chromedp.Action[chromedp.Void]) error { return nil },
		findBank:      func(context.Context, string) (bool, error) { return true, nil },
		bankNameCount: oneBankNamed,
		evalBool:      func(context.Context, string) (bool, error) { return true, nil },
		bankItemCount: func(context.Context) (int, error) { return 0, nil },
		bankTitle:     func(context.Context) (string, error) { return "T", nil },
		location:      func(context.Context) (string, error) { return "https://canvas.example.edu/courses/7/banks/42", nil },
		renameBank: func(context.Context, string, string) error {
			return fmt.Errorf("%w: the only listed bank titled \"T\" is not Item Bank \"42\"", errImportedBankNotListed)
		},
	}
	_, err := importer.Import(t.Context(), &Request{
		BaseURL: "https://canvas.example.edu", BrowserURL: "http://127.0.0.1:9222", CourseID: "7",
		BankName: "X", ExpectedBankName: "T", Package: "quiz.zip", OnExisting: ExistingAppend,
	})
	if err == nil {
		t.Fatal("Import() error = nil, want the rename failure")
	}
	for _, want := range []string{"the import succeeded", `Item Bank "42"`, "banks/42", "nothing was edited"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("Import() error = %q, want it to contain %q", err, want)
		}
	}
}

// TestRenameBankUI_NotListedNeverEdits: when the poll for the bank's row times
// out (listed == false), the rename stops with errImportedBankNotListed and
// never polls for an edit control, so a same-titled bank that renders later
// cannot be edited without identity verification.
func TestRenameBankUI_NotListedNeverEdits(t *testing.T) {
	t.Parallel()
	var mu sync.Mutex
	var calls []string
	run := func(context.Context, ...chromedp.Action[chromedp.Void]) error { return nil }
	evalBool := func(_ context.Context, js string) (bool, error) {
		mu.Lock()
		defer mu.Unlock()
		calls = append(calls, js)
		return false, nil
	}
	err := renameBankUI(t.Context(), run, evalBool, "https://canvas.example.edu/courses/7/banks", "T", "X", "42")
	if !errors.Is(err, errImportedBankNotListed) {
		t.Fatalf("renameBankUI() error = %v, want errImportedBankNotListed", err)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(calls) != 1 {
		t.Fatalf("evalBool calls = %d, want 1 (only the row-listed poll; no edit-control poll)", len(calls))
	}
	if strings.Contains(calls[0], "Edit bank") {
		t.Fatalf("the only poll was for an edit control: %s", calls[0])
	}
}

// TestRenameBankUI_Chrome_DialogNeverCloses: after Save Changes the dialog
// never closes, so the outcome is unknown: errRenameOutcomeUnknown, not
// errRenameUnverified (which means the save was confirmed).
func TestRenameBankUI_Chrome_DialogNeverCloses(t *testing.T) {
	t.Parallel()
	browserCtx := startBankChrome(t)
	srv := fixtureServer(t)
	ctx := newTab(t, browserCtx)
	page := strings.Replace(renameFixturePage(t.Name(), []renameFixtureBank{{"2", "T"}}), "d.remove(); render();", "render();", 1)
	banksURL := fixtureURL(srv, "/courses/7/banks", page)
	if err := chromedp.Do(ctx, chromedp.Navigate(banksURL), chromedp.WaitReady(chromedp.CSS("body"))); err != nil {
		t.Fatalf("navigate fixture: %v", err)
	}
	err := renameBankUI(ctx, chromedp.Do, nil, banksURL, "T", "X", "2")
	if err == nil || !errors.Is(err, errRenameOutcomeUnknown) || errors.Is(err, errRenameUnverified) {
		t.Fatalf("renameBankUI() error = %v, want errRenameOutcomeUnknown only", err)
	}
}

// TestChromedpImporterImport_RenameStageMessages: what Import() may claim for
// each rename stage.
func TestChromedpImporterImport_RenameStageMessages(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct {
		name    string
		err     error
		want    []string
		notWant []string
	}{
		{
			name:    "before save",
			err:     fmt.Errorf("open edit bank dialog: %w", errImportedBankNotListed),
			want:    []string{"the import succeeded", "banks/42", "still titled", "nothing was edited"},
			notWant: []string{"was renamed", "outcome is unknown"},
		},
		{
			name:    "outcome unknown",
			err:     fmt.Errorf("%w: dialog did not close", errRenameOutcomeUnknown),
			want:    []string{"the import succeeded", "banks/42", "attempted", "outcome is unknown", "check the bank's title"},
			notWant: []string{"still titled", "was renamed", "not renamed", "could not be verified"},
		},
		{
			name:    "after confirmed save",
			err:     fmt.Errorf("%w: reopen", errRenameUnverified),
			want:    []string{"the import succeeded", "banks/42", "rename from", "could not be verified"},
			notWant: []string{"still titled", "not renamed", "outcome is unknown"},
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			importer := ChromedpImporter{
				run:           func(context.Context, ...chromedp.Action[chromedp.Void]) error { return nil },
				findBank:      func(context.Context, string) (bool, error) { return true, nil },
				bankNameCount: oneBankNamed,
				evalBool:      func(context.Context, string) (bool, error) { return true, nil },
				bankItemCount: func(context.Context) (int, error) { return 0, nil },
				bankTitle:     func(context.Context) (string, error) { return "T", nil },
				location:      func(context.Context) (string, error) { return "https://canvas.example.edu/courses/7/banks/42", nil },
				renameBank:    func(context.Context, string, string) error { return tt.err },
			}
			_, err := importer.Import(t.Context(), &Request{
				BaseURL: "https://canvas.example.edu", BrowserURL: "http://127.0.0.1:9222", CourseID: "7",
				BankName: "X", ExpectedBankName: "T", Package: "quiz.zip", OnExisting: ExistingAppend,
			})
			if err == nil {
				t.Fatal("Import() error = nil")
			}
			for _, w := range tt.want {
				if !strings.Contains(err.Error(), w) {
					t.Errorf("error %q missing %q", err, w)
				}
			}
			for _, b := range tt.notWant {
				if strings.Contains(err.Error(), b) {
					t.Errorf("error %q must not contain %q", err, b)
				}
			}
		})
	}
}

// TestBankSearchTasks_Chrome_MarkerDroppedByRemount: a remount drops the
// search input's marker every time it is set. The first set is the initial
// locate poll, so n drops means n-1 typing attempts lose the marker: the click
// and typing run under a short deadline, time out on the missing selector, and
// the retry re-marks the input, so the search completes after one or two
// retries. With one drop more than the attempts allow
// (bankSearchTypeAttempts = 3), the search fails instead of hanging for the
// whole context.
func TestBankSearchTasks_Chrome_MarkerDroppedByRemount(t *testing.T) {
	t.Parallel()
	browserCtx := startBankChrome(t)
	srv := fixtureServer(t)
	for _, tt := range []struct {
		name    string
		drops   int
		wantErr bool
	}{
		{name: "locate poll only: no retry", drops: 1},
		{name: "one typing attempt loses the marker: one retry", drops: 2},
		{name: "two typing attempts lose the marker: two retries", drops: 3},
		{name: "every typing attempt loses the marker: fails", drops: 4, wantErr: true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			ctx, cancel := context.WithTimeout(newTab(t, browserCtx), 90*time.Second)
			t.Cleanup(cancel)
			page := strings.Replace(bankFixturePage([]fixtureBank{{"Zed", "1"}, {"Other", "2"}}, bankFixtureOpts{renderDelay: 50}), "</body>", `<script>
const input = document.getElementById('s');
let drops = `+strconv.Itoa(tt.drops)+`;
const obs = new MutationObserver(() => {
  if (drops > 0 && input.hasAttribute('data-pdf2qti-bank-search')) { drops--; input.removeAttribute('data-pdf2qti-bank-search'); }
});
obs.observe(input, {attributes: true});
</script></body>`, 1)
			url := fixtureURL(srv, "/courses/7/banks", page)
			err := chromedp.Do(ctx, chromedp.Navigate(url), chromedp.WaitReady(chromedp.CSS("body")), bankSearchTasks("Zed"))
			if tt.wantErr {
				if err == nil || ctx.Err() != nil {
					t.Fatalf("bankSearchTasks() error = %v (ctx %v), want a bounded failure after %d attempts", err, ctx.Err(), bankSearchTypeAttempts)
				}
				return
			}
			if err != nil {
				t.Fatalf("bankSearchTasks() error = %v, want the search to complete after re-marking", err)
			}
			var value string
			if err := chromedp.Do(ctx, evaluateInto(`document.getElementById('s').value`, &value)); err != nil || value != "Zed" {
				t.Fatalf("search value = %q, %v; want %q", value, err, "Zed")
			}
		})
	}
}

// TestRecoverStuckImport_BankID: recovery accepts the reopened bank only when
// it is the imported one (by id), and, with no id known, only when the
// searched name is unique, so a stranded bank carrying the same title is never
// opened and reported as the import.
func TestRecoverStuckImport_BankID(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct {
		name      string
		wantID    string
		openedURL string
		dupes     int
		want      bool
	}{
		{name: "opened bank is the imported one", wantID: "42", openedURL: "https://c.example.edu/courses/7/banks/42", dupes: 1, want: true},
		{name: "duplicates present, opened bank is the imported one", wantID: "42", openedURL: "https://c.example.edu/courses/7/banks/42", dupes: 2, want: true},
		{name: "opened bank is a stranded duplicate", wantID: "42", openedURL: "https://c.example.edu/courses/7/banks/99", dupes: 2, want: false},
		{name: "no id, unique name", wantID: "", openedURL: "https://c.example.edu/courses/7/banks/99", dupes: 1, want: true},
		{name: "no id, duplicate name under the searched title", wantID: "", openedURL: "https://c.example.edu/courses/7/banks/99", dupes: 2, want: false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			importer := ChromedpImporter{
				bankNameCount: func(context.Context, string) (int, error) { return tt.dupes, nil },
				run:           func(context.Context, ...chromedp.Action[chromedp.Void]) error { return nil },
				bankItemCount: func(context.Context) (int, error) { return 3, nil },
				location:      func(context.Context) (string, error) { return tt.openedURL, nil },
			}
			got := importer.recoverStuckImport(t.Context(), importer.run, "https://c.example.edu/courses/7/banks", "Bank", "", 0, tt.wantID)
			if got != tt.want {
				t.Fatalf("recoverStuckImport() = %v, want %v", got, tt.want)
			}
		})
	}
}

// TestChromedpImporterImport_CreatedBankDuplicateRefusedBeforeOpen: after a
// bank is created, a second bank under the same name is refused before any row
// is clicked (the open-bank click would take the first matching row).
func TestChromedpImporterImport_CreatedBankDuplicateRefusedBeforeOpen(t *testing.T) {
	t.Parallel()
	exists := bankExistsJS(`"Bank"`)
	open := clickBankRowJS("Bank", "")
	var mu sync.Mutex
	existsCalls, openClicks := 0, 0
	importer := ChromedpImporter{
		run:           func(context.Context, ...chromedp.Action[chromedp.Void]) error { return nil },
		bankNameCount: func(context.Context, string) (int, error) { return 2, nil },
		evalBool: func(_ context.Context, js string) (bool, error) {
			mu.Lock()
			defer mu.Unlock()
			switch js {
			case bankExistsNowJS(`"Bank"`):
				return false, nil
			case exists:
				existsCalls++
				return existsCalls > 1, nil
			case open:
				openClicks++
			}
			return true, nil
		},
	}
	_, err := importer.Import(t.Context(), &Request{
		BaseURL: "https://canvas.example.edu", BrowserURL: "http://127.0.0.1:9222", CourseID: "7",
		BankName: "Bank", Package: "quiz.zip", OnExisting: ExistingAppend,
	})
	if err == nil || !errors.Is(err, errAmbiguousBank) {
		t.Fatalf("Import() error = %v, want errAmbiguousBank", err)
	}
	mu.Lock()
	defer mu.Unlock()
	if openClicks != 0 {
		t.Fatalf("open-bank clicks = %d, want 0", openClicks)
	}
}
