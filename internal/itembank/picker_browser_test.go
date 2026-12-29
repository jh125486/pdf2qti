package itembank

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/chromedp/chromedp"
)

// pickerPageHTML mimics the observed picker (see picker.go): one labelled
// dialog with a search box, title buttons with sibling row buttons, numbered
// pagination, a 0.5s debounce, rows that vanish for "Loading..." while a search
// is pending, "No Results Found", and every search fetched from /api/banks on
// the same origin. Every button click is recorded in window.log as
// "<data-automation>|<bank name>".
const pickerBoxHTML = `<input type="search" data-automation="sdk-search-bank-textinput" placeholder="Search Banks" oninput="typed(this.value)">`

const pickerPageHTML = `<!doctype html><html><body><div role="dialog" aria-label="Browse item banks">` + pickerBoxHTML + `<button data-automation="sdk-create-new-bank-button">Create new bank</button><div id="list"></div><div id="nav"></div><button>Return to quiz</button></div>
<script>
var debounce = 500, perKey = %t, keepRows = %t, renderDelay = %s, tm;
function esc(s) { return s.replace(/&/g, '&amp;').replace(/</g, '&lt;'); }
function btn(auto, name, label) {
  return '<button data-automation="' + auto + '" data-name="' + esc(name) + '">' + label + '</button>';
}
document.querySelector('[role=dialog]').addEventListener('click', function (e) {
  var b = e.target.closest('button');
  if (!b) { return; }
  (window.log = window.log || []).push((b.getAttribute('data-automation') || b.textContent) + '|' + (b.getAttribute('data-name') || ''));
});
function show(d) {
  var list = document.getElementById('list'), nav = document.getElementById('nav');
  if (d.banks.length === 0) { list.innerHTML = '<p>No Results Found</p>'; nav.innerHTML = ''; return; }
  list.innerHTML = d.banks.map(function (n) {
    return '<div class="row">' + btn('sdk-banks-list-bank-title-link', n, '<h2>\n  ' + esc(n) + '\n</h2>') +
      btn('sdk-duplicate-bank-button', n, 'Duplicate') + btn('sdk-shared-bank-share-link', n, 'Share') +
      btn('sdk-edit-bank-button', n, 'Edit') + btn('sdk-delete-bank-button', n, 'Delete') + '</div>';
  }).join('');
  var lis = '';
  for (var p = 1; p <= d.pages && d.pages > 1; p++) {
    lis += '<li><button' + (p === 1 ? ' aria-current="page"' : '') + ' data-name="page">' + p + '</button></li>';
  }
  nav.innerHTML = lis ? '<nav role="navigation" data-cid="Pagination"><ul>' + lis + '</ul></nav>' : '';
}
function request(term) {
  if (!keepRows) {
    document.getElementById('list').innerHTML = '<p>Loading...</p>';
    document.getElementById('nav').innerHTML = '';
  }
  fetch('/api/banks?page=1&course_id=1&search=' + encodeURIComponent(term))
    .then(function (r) { if (!r.ok) { throw new Error('HTTP ' + r.status); } return r.json(); })
    .then(function (d) { setTimeout(function () { show(d); }, renderDelay[term] || 0); })
    .catch(function () { document.getElementById('list').innerHTML = '<p>No Results Found</p>'; });
}
function typed(v) { if (perKey) { request(v); return; } clearTimeout(tm); tm = setTimeout(function () { request(v); }, debounce); }
setTimeout(function () { request(''); }, 0);
</script></body></html>`

// pickerAPI is the fixture's /api/banks backend: a substring filter over
// banks, 50 per page, with per-term delay, status and hang overrides.
type pickerAPI struct {
	banks  []string
	delays map[string]time.Duration
	status map[string]int
	hang   map[string]bool
	perKey bool
	// renderDelays postpones the page's rendering of a term's response (the
	// request itself has finished, so its resource entry exists).
	renderDelays map[string]time.Duration
	noBox        bool
	// transform, when set, rewrites the served page (other fixtures build on
	// the picker's).
	transform func(string) string
	// keepRows leaves the old rows in place while a search is pending (an app
	// with no spinner).
	keepRows bool
	// hangAfter makes every request for a term after its first one hang.
	hangAfter map[string]bool
	// primed terms are fetched to completion by the page before the search.
	primed []string
	seen   map[string]int
	mu     *sync.Mutex
	done   chan struct{}
}

func (a *pickerAPI) serveBanks(w http.ResponseWriter, r *http.Request) {
	term := r.URL.Query().Get("search")
	a.mu.Lock()
	n := a.seen[term]
	a.seen[term]++
	a.mu.Unlock()
	if a.hang[term] || (a.hangAfter[term] && n > 0) {
		select {
		case <-r.Context().Done():
		case <-a.done:
		}
		return
	}
	select {
	case <-time.After(a.delays[term]):
	case <-r.Context().Done():
		return
	case <-a.done:
		return
	}
	if code := a.status[term]; code != 0 {
		http.Error(w, "boom", code)
		return
	}
	all := []string{}
	for _, b := range a.banks {
		if strings.Contains(strings.ToLower(b), strings.ToLower(term)) {
			all = append(all, b)
		}
	}
	page := all[:min(len(all), 50)]
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{"banks": page, "pages": (len(all) + 49) / 50})
}

func (a *pickerAPI) renderDelayJSON() string {
	ms := map[string]int64{}
	for term, d := range a.renderDelays {
		ms[term] = d.Milliseconds()
	}
	b, _ := json.Marshal(ms)
	return string(b)
}

// newPickerServer serves the fixture page and /api/banks on one origin.
func newPickerServer(t *testing.T, a *pickerAPI) string {
	t.Helper()
	mux := http.NewServeMux()
	mux.HandleFunc("/api/banks", a.serveBanks)
	mux.HandleFunc("/", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		page := pickerPageHTML
		if a.noBox {
			page = strings.Replace(page, pickerBoxHTML, "", 1)
		}
		out := fmt.Sprintf(page, a.perKey, a.keepRows, a.renderDelayJSON())
		if a.transform != nil {
			out = a.transform(out)
		}
		_, _ = fmt.Fprint(w, out)
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	a.done = make(chan struct{})
	a.seen = map[string]int{}
	a.mu = &sync.Mutex{}
	// Runs before srv.Close (cleanups are LIFO) so hung requests are released.
	t.Cleanup(func() { close(a.done) })
	return srv.URL
}

func pickerFillers(n int, extra ...string) []string {
	banks := make([]string, 0, n+len(extra))
	for i := range n {
		banks = append(banks, fmt.Sprintf("AA Filler %03d", i))
	}
	return append(banks, extra...)
}

// slowPrefixes adds a 5s render delay to every prefix of "ZZ Target" except "Z" and
// the full term, so only "Z" competes with the final response (the prefix
// requests finish at once, because a browser runs only 6 requests per host).
func slowPrefixes(d map[string]time.Duration) map[string]time.Duration {
	for _, p := range []string{"ZZ", "ZZ ", "ZZ T", "ZZ Ta", "ZZ Tar", "ZZ Targ", "ZZ Targe"} {
		d[p] = 5 * time.Second
	}
	return d
}

// zBanks has 60 banks matching "Z" (two pages), none matching "ZZ Target".
func zBanks() []string {
	banks := make([]string, 0, 61)
	for i := range 60 {
		banks = append(banks, fmt.Sprintf("Z Filler %03d", i))
	}
	return banks
}

func TestSelectPickerBank_Chrome(t *testing.T) { //nolint:gocyclo // table covers browser state-machine cases
	t.Parallel()
	browserCtx := startBankChrome(t)
	const title = "sdk-banks-list-bank-title-link|"
	long := pickerFillers(120, "ZZ Target")
	dupPage2 := make([]string, 0, 62)
	dupPage2 = append(dupPage2, "Dup", "Dup")
	for i := range 60 {
		dupPage2 = append(dupPage2, fmt.Sprintf("Dup Filler %03d", i))
	}
	for _, tt := range []struct {
		name        string
		api         pickerAPI
		search      string
		boxWait     time.Duration
		filterWait  time.Duration
		wantClicked string // the title button expected to be the ONLY click ("" = none)
		wantErr     string
		wantIs      error
	}{
		{name: "target beyond the first unfiltered page", api: pickerAPI{banks: long}, search: "ZZ Target", wantClicked: "ZZ Target"},
		{name: "substring siblings", api: pickerAPI{banks: []string{"My Chapter 1", "Chapter 12", "Chapter 1", "Chapter 10"}}, search: "Chapter 1", wantClicked: "Chapter 1"},
		{name: "whitespace folded in the typed term and the title", api: pickerAPI{banks: []string{"Chapter 3", "Chapter 30"}}, search: "  Chapter   3 ", wantClicked: "Chapter 3"},
		{name: "bank named like the loading text", api: pickerAPI{banks: []string{"Loading... docks", "Loading... docks 2"}}, search: "Loading... docks", wantClicked: "Loading... docks"},
		{name: "bank named like the empty state", api: pickerAPI{banks: []string{"No Results Found", "No Results Found 2"}}, search: "No Results Found", wantClicked: "No Results Found"},
		{name: "empty state text searched for, no such bank", api: pickerAPI{banks: long}, search: "No Results Found", wantErr: "not found in picker"},
		{
			// Without the cleared timings the earlier finished request for the
			// same term would count and the stale row would be clicked.
			name:   "an earlier finished search for the same term does not count",
			api:    pickerAPI{banks: []string{"ZZ Target"}, keepRows: true, hangAfter: map[string]bool{"ZZ Target": true}, primed: []string{"ZZ Target"}},
			search: "ZZ Target", filterWait: 3 * time.Second, wantIs: errListNotConfirmed,
		},
		{name: "no results", api: pickerAPI{banks: long}, search: "Nope", wantErr: "not found in picker"},
		{name: "near match only (case differs, suffix)", api: pickerAPI{banks: []string{"chapter 1", "Chapter 1b"}}, search: "Chapter 1", wantErr: "not found in picker"},
		{name: "ambiguous duplicates", api: pickerAPI{banks: []string{"Dup", "Dup", "Dup 2"}}, search: "Dup", wantErr: "ambiguous: 2 banks"},
		{
			name:   "slow search (5s): stale rows with a lone duplicate are not clicked early",
			api:    pickerAPI{banks: append(append([]string{"Dup"}, pickerFillers(60)...), "Dup"), delays: map[string]time.Duration{"Dup": 5 * time.Second}},
			search: "Dup", wantErr: "ambiguous: 2 banks",
		},
		{
			name:   "intermediate-term responses arrive before the final one",
			api:    pickerAPI{banks: long, perKey: true, delays: map[string]time.Duration{"ZZ Target": 1500 * time.Millisecond}},
			search: "ZZ Target", wantClicked: "ZZ Target",
		},
		{
			// The stale response for the previous prefix arrives 2s after the
			// final one and re-renders the shorter term's list. The choice is
			// made as soon as the final response is rendered, so the target is
			// clicked first; a later stale render is a superset (prefix) list
			// and is harmless.
			name:   "intermediate-term response arrives after the final one",
			api:    pickerAPI{banks: long, perKey: true, delays: map[string]time.Duration{"ZZ Target": 300 * time.Millisecond, "ZZ Targe": 2500 * time.Millisecond}},
			search: "ZZ Target", wantClicked: "ZZ Target",
		},
		{
			// The final response has finished (its entry exists) but is rendered
			// late; meanwhile the response for the shorter term "Z" (60 banks,
			// two pages, no target on page 1) finishes after it and renders.
			// That stale list must not be judged; the correct list follows.
			name: "stale prefix list replaces the rows, then the correct list returns",
			api: pickerAPI{
				banks: append(zBanks(), "ZZ Target"), perKey: true,
				delays:       map[string]time.Duration{"ZZ Target": 300 * time.Millisecond, "Z": 1500 * time.Millisecond},
				renderDelays: slowPrefixes(map[string]time.Duration{"ZZ Target": 3 * time.Second}),
			},
			search: "ZZ Target", wantClicked: "ZZ Target",
		},
		{
			// Same, but the correct list never gets rendered: the stale list is
			// never accepted (not "not found", not "more than one page").
			name: "stale prefix list stays",
			api: pickerAPI{
				banks: append(zBanks(), "ZZ Target"), perKey: true,
				delays:       map[string]time.Duration{"ZZ Target": 300 * time.Millisecond, "Z": 1500 * time.Millisecond},
				renderDelays: slowPrefixes(map[string]time.Duration{"ZZ Target": time.Minute}),
			},
			search: "ZZ Target", filterWait: 3 * time.Second, wantIs: errListNotConfirmed, wantErr: "did not finish",
		},
		{name: "search never completes", api: pickerAPI{banks: long, hang: map[string]bool{"ZZ Target": true}}, search: "ZZ Target", filterWait: 3 * time.Second, wantIs: errListNotConfirmed},
		{name: "search fails with HTTP 500 (shown as an empty list)", api: pickerAPI{banks: long, status: map[string]int{"ZZ Target": 500}}, search: "ZZ Target", filterWait: 3 * time.Second, wantIs: errListNotConfirmed},
		{name: "more than one filtered page", api: pickerAPI{banks: dupPage2}, search: "Dup", wantIs: errListNotConfirmed, wantErr: "more than one page"},
		{name: "bank literally named Load more", api: pickerAPI{banks: pickerFillers(60, "Load more", "Load more banks")}, search: "Load more", wantClicked: "Load more"},
		{name: "name with an ampersand", api: pickerAPI{banks: []string{"R&D", "R&D 2"}}, search: "R&D", wantClicked: "R&D"},
		{name: "name with a plus", api: pickerAPI{banks: []string{"C+D", "C D"}}, search: "C+D", wantClicked: "C+D"},
		{name: "name with a percent sign", api: pickerAPI{banks: []string{"100%", "100% Sure"}}, search: "100%", wantClicked: "100%"},
		{name: "name with non-ASCII characters", api: pickerAPI{banks: []string{"Caf\u00e9", "Caf\u00e9 Menu"}}, search: "Caf\u00e9", wantClicked: "Caf\u00e9"},
		{name: "name with every special character", api: pickerAPI{banks: []string{"A&B+C%D \u00e9", "A&B+C%D \u00e9 2"}}, search: "A&B+C%D \u00e9", wantClicked: "A&B+C%D \u00e9"},
		{name: "no search box", api: pickerAPI{banks: long, noBox: true}, search: "ZZ Target", boxWait: time.Second, wantIs: errPickerNoSearchBox},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			api := tt.api
			base := newPickerServer(t, &api)
			ctx := newTab(t, browserCtx)
			if err := chromedp.Do(ctx, chromedp.Navigate(base+"/"), chromedp.WaitReady(chromedp.CSS("body"))); err != nil {
				t.Fatal(err)
			}
			for _, term := range api.primed {
				js := `window.__primed = false; fetch('/api/banks?page=1&course_id=1&search=' + encodeURIComponent(` + jsString(term) + `)).then(() => { window.__primed = true; }); true`
				if err := chromedp.Do(ctx, evaluateInto(js, new(bool)), chromedp.Poll[chromedp.Void](`window.__primed === true && performance.getEntriesByType('resource').some(e => decodeURIComponent(e.name).endsWith('search=' + `+jsString(term)+`))`)); err != nil {
					t.Fatal(err)
				}
			}
			c := ChromedpImporter{run: chromedp.Do, pickerBoxWait: tt.boxWait, pickerFilterWait: tt.filterWait}
			err := c.selectPickerBank(ctx, c.run, tt.search)
			var log string
			if logErr := chromedp.Do(ctx, evaluateInto(`(window.log || []).join(',')`, &log)); logErr != nil {
				t.Fatal(logErr)
			}
			wantLog := ""
			if tt.wantClicked != "" {
				wantLog = title + tt.wantClicked
			}
			if log != wantLog {
				t.Fatalf("buttons clicked = %q, want %q", log, wantLog)
			}
			switch {
			case tt.wantIs != nil && !errors.Is(err, tt.wantIs):
				t.Fatalf("selectPickerBank(%q) error = %v, want %v", tt.search, err, tt.wantIs)
			case tt.wantErr != "" && (err == nil || !strings.Contains(err.Error(), tt.wantErr)):
				t.Fatalf("selectPickerBank(%q) error = %v, want %q", tt.search, err, tt.wantErr)
			case tt.wantIs == nil && tt.wantErr == "" && err != nil:
				t.Fatalf("selectPickerBank(%q) error = %v", tt.search, err)
			}
		})
	}
}
