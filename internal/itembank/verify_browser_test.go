// Whitebox browser tests: readBankEntries against local HTML that makes the same
// requests Canvas's bank page makes.
package itembank

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/chromedp/chromedp"
)

// bankPageFixture serves a bank page that, like Canvas's, fetches
// /api/banks/55/bank_entries/search?page=N itself, on load and when a numbered
// pagination button is clicked.
type bankPageFixture struct {
	total     int // questions the API reports
	served    int // questions it actually has (defaults to total)
	noButtons bool
	failPage  int // answers this page with HTTP 500
	// crossOrigin serves the API from another origin and requires an
	// Authorization header, so the browser sends a CORS preflight first.
	crossOrigin bool
	// stalePage makes the FIRST entries request wait, like the bank page left
	// open by the name search that is still fetching. It is answered only once
	// the verification's own navigation has started (its page request arrives),
	// and that navigation is slow to commit, so the old document is alive when
	// the answer comes.
	stalePage bool
}

const entriesFixturePage = `<!doctype html><html><body><div id="cards"></div>
<button>2</button>
<nav role="navigation" id="nav"></nav>
<script>
function load(n) {
  return fetch('%[2]s/api/banks/55/bank_entries/search?page=' + n + '&decoy=1', %[3]s).then(r => r.json()).then(d => {
    document.getElementById('cards').textContent = d.entries.length + ' cards on page ' + n;
    return d;
  });
}
load(1).then(d => {
  var pages = Math.ceil(d.total / 50), nav = document.getElementById('nav');
  if (%[1]t) { return; }
  for (var p = 1; p <= pages; p++) {
    var b = document.createElement('button');
    b.innerHTML = '<span style="display:block">Go to page</span><span style="display:block">' + p + '</span>';
    b.onclick = (function (n) { return function () { load(n); }; })(p);
    nav.appendChild(b);
  }
});
</script></body></html>`

func (f bankPageFixture) entries(page int) []map[string]any {
	served := f.served
	if served == 0 {
		served = f.total
	}
	var entries []map[string]any
	for i := (page - 1) * 50; i < min(page*50, served); i++ {
		entries = append(entries, map[string]any{
			"id": strconv.Itoa(i + 1), "entry_type": "Item",
			"entry": map[string]any{
				"item_body":          fmt.Sprintf("<p>Question %d about <code>read()</code></p>", i+1),
				"title":              fmt.Sprintf("Question %d", i+1),
				"user_response_type": "Uuid",
				"interaction_data": map[string]any{"choices": []map[string]any{
					{"id": "a", "position": 1, "item_body": "<p>first</p>"},
					{"id": "b", "position": 2, "item_body": "<p>second</p>"},
				}},
				"scoring_data": map[string]any{"value": "b"},
			},
		})
	}
	return entries
}

func (f bankPageFixture) server(t *testing.T) *httptest.Server { //nolint:gocyclo // one fixture server with several switchable behaviours
	t.Helper()
	var requests, pageLoads atomic.Int32
	release := make(chan struct{})
	api := http.NewServeMux()
	api.HandleFunc("/api/banks/55/bank_entries/search", func(w http.ResponseWriter, r *http.Request) {
		if f.crossOrigin {
			w.Header().Set("Access-Control-Allow-Origin", "*")
			w.Header().Set("Access-Control-Allow-Headers", "Authorization")
			if r.Method == http.MethodOptions {
				w.WriteHeader(http.StatusOK)
				return
			}
			if r.Header.Get("Authorization") == "" {
				http.Error(w, "unauthorized", http.StatusUnauthorized)
				return
			}
		}
		page, _ := strconv.Atoi(r.URL.Query().Get("page"))
		n := requests.Add(1)
		if n == 2 && f.stalePage {
			// The verification's own request is slower than the stale one, so
			// the stale answer is what the capture sees first.
			select {
			case <-time.After(1500 * time.Millisecond):
			case <-r.Context().Done():
				return
			}
		}
		if n == 1 && f.stalePage {
			select {
			case <-release:
				time.Sleep(100 * time.Millisecond)
			case <-r.Context().Done():
				return
			case <-time.After(20 * time.Second):
			}
		}
		if page == f.failPage {
			http.Error(w, "boom", http.StatusInternalServerError)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"total": f.total, "entries": f.entries(page)})
	})
	apiBase, fetchInit := "", "{}"
	if f.crossOrigin {
		apiSrv := httptest.NewServer(api)
		t.Cleanup(apiSrv.Close)
		apiBase, fetchInit = apiSrv.URL, "{headers: {Authorization: 'Bearer test'}}"
	}
	mux := http.NewServeMux()
	mux.HandleFunc("/courses/7/banks/55", func(w http.ResponseWriter, r *http.Request) {
		// The verification's own navigation is slow to commit (the second load),
		// so the first page stays alive while its entries response arrives.
		if f.stalePage && pageLoads.Add(1) == 2 {
			close(release)
			select {
			case <-time.After(800 * time.Millisecond):
			case <-r.Context().Done():
				return
			}
		}
		w.Header().Set("Content-Type", "text/html")
		_, _ = fmt.Fprintf(w, entriesFixturePage, f.noButtons, apiBase, fetchInit)
	})
	if !f.crossOrigin {
		mux.Handle("/api/", api)
	}
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return srv
}

func TestReadBankEntries_Chrome(t *testing.T) {
	t.Parallel()
	browserCtx := startBankChrome(t)
	for _, tt := range []struct {
		name      string
		fixture   bankPageFixture
		wantCount int
		wantErr   string
	}{
		{name: "one page", fixture: bankPageFixture{total: 24}, wantCount: 24},
		{name: "exactly one full page", fixture: bankPageFixture{total: 50, noButtons: true}, wantCount: 50},
		{name: "three pages by pagination clicks", fixture: bankPageFixture{total: 120}, wantCount: 120},
		{name: "empty bank", fixture: bankPageFixture{total: 0, noButtons: true}, wantCount: 0},
		{name: "second page fails", fixture: bankPageFixture{total: 120, failPage: 2}, wantErr: "HTTP 500"},
		{name: "no pagination buttons", fixture: bankPageFixture{total: 120, noButtons: true}, wantErr: "no single numbered pagination button"},
		// The browser sends an OPTIONS preflight (resource type "Preflight",
		// HTTP 200, no body) before each authorized cross-origin request; the
		// capture must ignore it and read the real response.
		{name: "cross-origin API with a CORS preflight", fixture: bankPageFixture{total: 120, crossOrigin: true}, wantCount: 120},
		{name: "cross-origin API, one page", fixture: bankPageFixture{total: 24, crossOrigin: true}, wantCount: 24},
		// The page left open by the name search is still fetching when the
		// verification navigates; its response arrives after the capture is
		// attached but its body is gone with the old document.
		{name: "bank page still loading when the verification starts", fixture: bankPageFixture{total: 24, stalePage: true}, wantCount: 24},
		{name: "fewer entries than the total", fixture: bankPageFixture{total: 120, served: 100}, wantErr: "were read"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			srv := tt.fixture.server(t)
			tab, cancel := chromedp.NewContext(browserCtx)
			t.Cleanup(cancel)
			if tt.fixture.stalePage {
				// The bank page opened by the name search, still waiting for its
				// (slow) entries response when the verification starts.
				if err := chromedp.Do(tab, chromedp.Navigate(srv.URL+"/courses/7/banks/55")); err != nil {
					t.Fatal(err)
				}
			}
			// Sized for a small package, as in append mode.
			tab, stop := withGrowingBudget(tab, verifyBudget(1))
			t.Cleanup(stop)
			got, err := readBankEntries(tab, chromedp.Do, srv.URL+"/courses/7/banks/55")
			if tt.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
					t.Fatalf("readBankEntries() error = %v, want %q", err, tt.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatalf("readBankEntries() error = %v", err)
			}
			if len(got) != tt.wantCount {
				t.Fatalf("readBankEntries() = %d questions, want %d", len(got), tt.wantCount)
			}
			if b := tab.Value(growingBudgetKey{}).(*growingBudget); b.total != verifyBudget(tt.wantCount) {
				t.Fatalf("budget = %v, want %v for the live bank's %d questions", b.total, verifyBudget(tt.wantCount), tt.wantCount)
			}
			for i, q := range got {
				want := fmt.Sprintf("Question %d about `read()`", i+1)
				if q.Stem != want || q.Kind != KindSingle || len(q.Correct) != 1 || q.Correct[0] != "second" {
					t.Fatalf("question %d = %+v, want stem %q keyed on \"second\"", i+1, q, want)
				}
			}
		})
	}
}

func TestEntriesPage_Table(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct {
		name     string
		url      string
		wantPage int
		wantOK   bool
	}{
		{name: "first page", url: "https://quiz-api.example.com/api/banks/9/bank_entries/search?page=1", wantPage: 1, wantOK: true},
		{name: "later page, any host", url: "http://127.0.0.1:1234/x/api/banks/9/bank_entries/search?page=12&q=1", wantPage: 12, wantOK: true},
		{name: "no page parameter is page 1", url: "https://h/api/banks/9/bank_entries/search", wantPage: 1, wantOK: true},
		{name: "another bank's entries", url: "https://h/api/banks/10/bank_entries/search?page=1"},
		{name: "bank id is a path segment, not a suffix", url: "https://h/api/banks/19/bank_entries/search?page=1"},
		{name: "another endpoint", url: "https://h/api/banks/9/other?page=1"},
		{name: "path only in the query", url: "https://h/api/x?next=/bank_entries/search"},
		{name: "not a URL", url: "://bad"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			page, ok := entriesPage(tt.url, "9")
			if page != tt.wantPage || ok != tt.wantOK {
				t.Fatalf("entriesPage(%q) = %d, %v; want %d, %v", tt.url, page, ok, tt.wantPage, tt.wantOK)
			}
		})
	}
}

func TestClickPageButtonJS_Chrome(t *testing.T) {
	t.Parallel()
	browserCtx := startBankChrome(t)
	for _, tt := range []struct {
		name string
		html string
		page int
		want bool
		hit  string
	}{
		{name: "number on the last line", html: `<nav role="navigation"><button onclick="window.hit='nav'"><span style="display:block">Page</span><span style="display:block">2</span></button></nav>`, page: 2, want: true, hit: "nav"},
		{name: "navigation wins over a decoy", html: `<button onclick="window.hit='decoy'">2</button><nav><button onclick="window.hit='nav'">2</button></nav>`, page: 2, want: true, hit: "nav"},
		{name: "no landmark: a plain numbered button is a page button", html: `<button onclick="window.hit='plain'">2</button>`, page: 2, want: true, hit: "plain"},
		{name: "a landmark without the page hides outside decoys", html: `<button onclick="window.hit='decoy'">2</button><nav><button>1</button></nav>`, page: 2},
		{name: "ambiguous buttons are not clicked", html: `<button onclick="window.hit='a'">2</button><button onclick="window.hit='b'">2</button>`, page: 2},
		{name: "number in the middle of the text is not a page", html: `<button onclick="window.hit='x'"><span style="display:block">2</span><span style="display:block">items</span></button>`, page: 2},
		{name: "missing page", html: `<nav><button>1</button></nav>`, page: 3},
		{name: "disabled button", html: `<nav><button disabled>2</button></nav>`, page: 2},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			tab, cancel := chromedp.NewContext(browserCtx)
			t.Cleanup(cancel)
			var got bool
			var hit string
			err := chromedp.Do(tab,
				chromedp.Navigate("data:text/html,"+urlEscapeHTML(tt.html)),
				evaluateInto(clickPageButtonJS(tt.page), &got),
				evaluateInto(`window.hit || ''`, &hit),
			)
			if err != nil {
				t.Fatal(err)
			}
			if got != tt.want || hit != tt.hit {
				t.Fatalf("clickPageButtonJS(%d) = %v, hit %q; want %v, %q", tt.page, got, hit, tt.want, tt.hit)
			}
		})
	}
}

func urlEscapeHTML(s string) string {
	return strings.NewReplacer("%", "%25", "#", "%23", "\n", "%0A", " ", "%20", "<", "%3C", ">", "%3E", "\"", "%22").Replace(s)
}
