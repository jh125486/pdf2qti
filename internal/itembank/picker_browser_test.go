package itembank

import (
	"fmt"
	"strings"
	"testing"

	"github.com/chromedp/chromedp"
)

// pickerFixture builds a picker dialog fixture. The bank names are rendered
// 50 at a time. With a search box the list is filtered as you type; without
// one, scrolling the list (or pressing "Load more" when loadMore is set)
// appends the next 50. Clicking an entry records it in window.clicked. These
// markup choices are assumptions (the real picker DOM is unverified, see
// picker.go).
func pickerFixture(banks []string, withBox, loadMore bool) string {
	quoted := make([]string, 0, len(banks))
	for _, b := range banks {
		quoted = append(quoted, fmt.Sprintf("%q", b))
	}
	box := ""
	if withBox {
		box = `<input type="text" placeholder="Search banks" oninput="filter=this.value;shown=50;render()">`
	}
	more := ""
	if loadMore {
		more = `<button onclick="shown+=50;render()">Load more</button>`
	}
	return `<!doctype html><html><body><div role="dialog">` + box + `
<div id="list" style="height:120px;overflow:auto"></div>` + more + `</div><script>
var banks=[` + strings.Join(quoted, ",") + `], filter='', shown=50;
function render(){
  var list=document.getElementById('list'); list.innerHTML='';
  banks.filter(function(b){return b.toLowerCase().indexOf(filter.toLowerCase())>=0}).slice(0,shown).forEach(function(b){
    var d=document.createElement('div'); var x=document.createElement('button'); x.textContent=b;
    x.onclick=function(){window.clicked=b;(window.log=window.log||[]).push(b)}; d.appendChild(x); list.appendChild(d);});
}
render();
if(!` + fmt.Sprint(withBox || loadMore) + `){document.getElementById('list').onscroll=function(){
  var l=this; if(l.scrollTop+l.clientHeight>=l.scrollHeight-2 && shown<banks.length){setTimeout(function(){shown+=50;render()},150)}}}
</script></body></html>`
}

func pickerBanks(extra ...string) []string {
	var banks []string
	for i := range 120 {
		banks = append(banks, fmt.Sprintf("AA Filler %03d", i))
	}
	return append(banks, extra...)
}

func TestSelectPickerBank_Chrome(t *testing.T) {
	t.Parallel()
	browserCtx := startBankChrome(t)
	srv := fixtureServer(t)
	for _, tt := range []struct {
		name              string
		banks             []string
		withBox, loadMore bool
		search            string
		wantClicked       string
		wantErr           string
	}{
		{name: "search box: bank beyond the first 50 rows", banks: pickerBanks("ZZ Target"), withBox: true, search: "ZZ Target", wantClicked: "ZZ Target"},
		{name: "search box: exact match among substring matches", banks: pickerBanks("Chapter 1", "Chapter 12"), withBox: true, search: "Chapter 1", wantClicked: "Chapter 1"},
		{name: "search box: whitespace folded", banks: pickerBanks("Chapter 3"), withBox: true, search: "Chapter   3", wantClicked: "Chapter 3"},
		{name: "search box: not found", banks: pickerBanks("Chapter 12"), withBox: true, search: "Chapter 1", wantErr: "not found in picker"},
		{name: "search box: ambiguous duplicates", banks: pickerBanks("Dup", "Dup"), withBox: true, search: "Dup", wantErr: "ambiguous: 2 banks"},
		{name: "no box: scroll loads later rows", banks: pickerBanks("ZZ Target"), search: "ZZ Target", wantClicked: "ZZ Target"},
		{name: "no box: load more button", banks: pickerBanks("ZZ Target"), loadMore: true, search: "ZZ Target", wantClicked: "ZZ Target"},
		{name: "box: bank named Load more is selected by name", banks: pickerBanks("Load more"), withBox: true, search: "Load more", wantClicked: "Load more"},
		{name: "no box: bank named Load more is selected, not paginated", banks: pickerBanks("Load more"), search: "Load more", wantClicked: "Load more"},
		{name: "load-more button: a bank named Load more is not pressed as pagination", banks: append([]string{"Load more"}, pickerBanks("ZZ Target")...), loadMore: true, search: "ZZ Target", wantClicked: "ZZ Target"},
		{name: "no box: not found after all rows loaded", banks: pickerBanks(), search: "ZZ Target", wantErr: "not found in picker"},
		{name: "no box: ambiguous across pages", banks: pickerBanks("Dup", "Dup"), search: "Dup", wantErr: "ambiguous: 2 banks"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			ctx := newTab(t, browserCtx)
			if err := chromedp.Do(ctx, chromedp.Navigate(fixtureURL(srv, "/builder", pickerFixture(tt.banks, tt.withBox, tt.loadMore))), chromedp.WaitReady(chromedp.CSS("body"))); err != nil {
				t.Fatal(err)
			}
			c := ChromedpImporter{run: chromedp.Do}
			err := c.selectPickerBank(ctx, c.run, tt.search)
			if tt.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
					t.Fatalf("selectPickerBank(%q) error = %v, want %q", tt.search, err, tt.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatalf("selectPickerBank(%q) error = %v", tt.search, err)
			}
			var clicked string
			if err := chromedp.Do(ctx, evaluateInto(`window.clicked || ''`, &clicked)); err != nil {
				t.Fatal(err)
			}
			if clicked != tt.wantClicked {
				t.Fatalf("clicked = %q, want %q", clicked, tt.wantClicked)
			}
			var log string
			if err := chromedp.Do(ctx, evaluateInto(`(window.log || []).join('|')`, &log)); err != nil {
				t.Fatal(err)
			}
			if log != tt.wantClicked {
				t.Fatalf("bank entries clicked = %q, want only %q (a bank was pressed as pagination)", log, tt.wantClicked)
			}
		})
	}
}
