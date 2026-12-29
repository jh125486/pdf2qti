// Whitebox browser tests for the quiz builder's page logic, against a local
// fixture that behaves like the observed builder: an "Add from item bank"
// button opens the picker dialog, choosing a bank enables "Add this bank to
// quiz", "Return to quiz" closes the dialog, every added bank is a group with
// an edit control, and the group editor has a "Randomly select questions"
// option, a "Source bank" input, a "Number of questions" field, Cancel and Done.
package itembank

import (
	"fmt"
	"strings"
	"testing"

	"github.com/chromedp/chromedp"
)

// builderTransform turns the picker fixture into a builder page.
func builderTransform(page string) string {
	page = strings.Replace(page, `aria-label="Browse item banks">`, `aria-label="Browse item banks" style="display:none">`, 1)
	page = strings.Replace(page, `<button>Return to quiz</button>`,
		`<button data-automation="sdk-add-bank-to-quiz-button" disabled>Add this bank to quiz</button><button id="return">Return to quiz</button>`, 1)
	builder := `<div id="builder"><button data-automation="sdk-item-banks-button">Add from item bank</button><div id="groups"></div><div id="editor"></div></div>
<script>
var pending = '', groups = [], dialog = document.querySelector('[role=dialog]'), holder = dialog.parentNode;
dialog.remove();
document.querySelector('[data-automation=sdk-item-banks-button]').onclick = function () {
  dialog.style.display = 'block';
  dialog.querySelector('[data-automation=sdk-add-bank-to-quiz-button]').disabled = true;
  holder.appendChild(dialog);
};
dialog.addEventListener('click', function (e) {
  var b = e.target.closest('button');
  if (!b) { return; }
  if (b.getAttribute('data-automation') === 'sdk-banks-list-bank-title-link') {
    pending = b.getAttribute('data-name');
    dialog.querySelector('[data-automation=sdk-add-bank-to-quiz-button]').disabled = false;
  } else if (b.getAttribute('data-automation') === 'sdk-add-bank-to-quiz-button') {
    groups.push({bank: pending, size: 24, random: 0});
    render();
  } else if (b.id === 'return') {
    dialog.remove();
  }
});
function render() {
  document.getElementById('groups').innerHTML = groups.map(function (g, i) {
    var text = g.random ? 'Random ' + g.random + ' from ' + g.bank : 'questions ' + (i * 24 + 1) + ' through ' + (i * 24 + g.size);
    return '<div><button data-automation="sdk-edit-question-button" data-i="' + i + '">' + text + '</button></div>';
  }).join('');
}
document.getElementById('groups').addEventListener('click', function (e) {
  var b = e.target.closest('[data-automation=sdk-edit-question-button]');
  if (b) { edit(+b.getAttribute('data-i')); }
});
function countField(n) { return '<div><label for="cnt">Number of questions</label><input id="cnt" type="text" value="' + n + '"></div>'; }
window.fillDelay = 0; window.saveDelay = 0; window.opened = [];
function edit(i) {
  var g = groups[i], ed = document.getElementById('editor'), delay = window.fillDelay;
  window.opened.push(i);
  var src = delay ? '' : g.bank;
  ed.innerHTML = '<div><label for="src">Select the source bank</label><input id="src" value="' + src + '" readonly></div>' +
    '<label id="rnd"><input type="radio" name="mode" value="rand"' + (g.random && !delay ? ' checked' : '') + '>Randomly select questions</label>' +
    (g.random && !delay ? countField(g.random) : '') +
    '<button id="cancel">Cancel</button><button id="done" data-automation="sdk-done-button">Done</button>';
  if (delay) {
    setTimeout(function () {
      if (!ed.querySelector('#src')) { return; }
      ed.querySelector('#src').value = g.bank;
      if (g.random) { ed.querySelector('input[type=radio]').checked = true; ed.insertAdjacentHTML('beforeend', countField(g.random)); }
    }, delay);
  }
  ed.querySelector('#rnd').onclick = function () {
    if (!ed.querySelector('input[type=text]')) { ed.insertAdjacentHTML('beforeend', countField('')); }
  };
  ed.querySelector('#cancel').onclick = function () {
    (window.cancelled = window.cancelled || []).push(i);
    if (g.pending) { clearTimeout(g.pending); g.pending = null; window.dropped = (window.dropped || 0) + 1; }
    ed.innerHTML = '';
  };
  ed.querySelector('#done').onclick = function () {
    var n = ed.querySelector('input[type=text]'), v = n ? +n.value : 0;
    var save = function () { g.random = v; g.pending = null; ed.innerHTML = ''; render(); };
    if (window.saveDelay) { g.pending = setTimeout(save, window.saveDelay); } else { save(); }
  };
}
</script>`
	return strings.Replace(page, `</body>`, builder+`</body>`, 1)
}

func TestBankGroupSteps_Chrome(t *testing.T) {
	t.Parallel()
	browserCtx := startBankChrome(t)
	api := pickerAPI{banks: []string{"Alpha Bank", "Alpha Bank 2", "Beta Bank", "Gamma Bank"}, transform: builderTransform}
	base := newPickerServer(t, &api)
	ctx := newTab(t, browserCtx)
	if err := chromedp.Do(ctx, chromedp.Navigate(base+"/"), chromedp.WaitReady(chromedp.CSS("body"))); err != nil {
		t.Fatal(err)
	}
	c := ChromedpImporter{run: chromedp.Do}
	draws := []QuizDraw{{"Alpha Bank", 5}, {"Beta Bank", 2}, {"Gamma Bank", 7}}
	for i, d := range draws {
		if err := runQuizSteps(ctx, c.bankGroupSteps(c.run, i, d), nil); err != nil {
			t.Fatalf("bank %d (%s): %v", i, d.BankName, err)
		}
	}
	var groups string
	if err := chromedp.Do(ctx, evaluateInto(`groups.map(g => g.bank + '=' + g.random).join(',')`, &groups)); err != nil {
		t.Fatal(err)
	}
	if want := "Alpha Bank=5,Beta Bank=2,Gamma Bank=7"; groups != want {
		t.Fatalf("groups = %q, want %q", groups, want)
	}
	if err := chromedp.Do(ctx, chromedp.Poll[chromedp.Void](groupCountIsJS(3), chromedp.WithPollingTimeout(shortPoll))); err != nil {
		t.Fatalf("groupCountIsJS(3): %v", err)
	}
}

func TestEditBankGroup_Chrome(t *testing.T) {
	t.Parallel()
	browserCtx := startBankChrome(t)
	for _, tt := range []struct {
		name          string
		groups        []string // the bank of each group, in page order
		idx           int
		bank          string
		wantCancelled string // groups whose editor was cancelled, in order
		wantEdited    string // source bank of the editor left open
		wantErr       string
	}{
		{name: "newest group is the one", groups: []string{"Alpha", "Beta"}, idx: 1, bank: "Beta", wantEdited: "Beta"},
		{name: "same question count in every group: the Source bank decides", groups: []string{"Beta", "Alpha"}, idx: 1, bank: "Beta", wantCancelled: "1", wantEdited: "Beta"},
		{name: "found after several cancels", groups: []string{"Alpha", "Gamma", "Beta", "Delta"}, idx: 3, bank: "Gamma", wantCancelled: "3,0", wantEdited: "Gamma"},
		{name: "no group draws from the bank", groups: []string{"Alpha", "Beta"}, idx: 1, bank: "Delta", wantCancelled: "1,0", wantErr: `"Delta" as its Source bank`},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			api := pickerAPI{banks: []string{"x"}, transform: builderTransform}
			base := newPickerServer(t, &api)
			ctx := newTab(t, browserCtx)
			quoted := make([]string, len(tt.groups))
			for i, g := range tt.groups {
				quoted[i] = fmt.Sprintf("{bank: %q, size: 24, random: 0}", g)
			}
			if err := chromedp.Do(ctx, chromedp.Navigate(base+"/"), chromedp.WaitReady(chromedp.CSS("body")),
				evaluateInto(`groups = [`+strings.Join(quoted, ",")+`]; render(); true`, new(bool))); err != nil {
				t.Fatal(err)
			}
			c := ChromedpImporter{run: chromedp.Do}
			err := c.editBankGroup(ctx, c.run, tt.idx, tt.bank)
			if tt.wantErr == "" && err != nil {
				t.Fatalf("editBankGroup() error = %v", err)
			}
			if tt.wantErr != "" && (err == nil || !strings.Contains(err.Error(), tt.wantErr)) {
				t.Fatalf("editBankGroup() error = %v, want %q", err, tt.wantErr)
			}
			var cancelled, edited string
			if err := chromedp.Do(ctx,
				evaluateInto(`(window.cancelled || []).join(',')`, &cancelled),
				evaluateInto(`(document.querySelector('#editor input') || {value: ''}).value`, &edited),
			); err != nil {
				t.Fatal(err)
			}
			if cancelled != tt.wantCancelled || edited != tt.wantEdited {
				t.Fatalf("cancelled groups = %q (want %q), editor left open for %q (want %q)", cancelled, tt.wantCancelled, edited, tt.wantEdited)
			}
		})
	}
}

func TestQuizGroupJS_Chrome(t *testing.T) {
	t.Parallel()
	const group = `<button data-automation="sdk-edit-question-button">questions 1 through 24</button>`
	runPredicateCases(t, groupCountIsJS(2), []predicateCase{
		{name: "exactly two", html: `<body>` + group + group + `</body>`, wantPass: true},
		{name: "one", html: `<body>` + group + `</body>`},
		{name: "three", html: `<body>` + group + group + group + `</body>`},
		{name: "other buttons do not count", html: `<body>` + group + `<button>Edit</button><button data-automation="other">x</button></body>`},
		{name: "second group arrives after a delay", html: `<body><div id="g">` + group + `</div>` + afterPolls(`document.getElementById('g').innerHTML+='`+group+`'`) + `</body>`, wantPass: true, wantFlip: true},
	})
	runPredicateCases(t, groupCountAtLeastJS(2), []predicateCase{
		{name: "two", html: `<body>` + group + group + `</body>`, wantPass: true},
		{name: "three", html: `<body>` + group + group + group + `</body>`, wantPass: true},
		{name: "one", html: `<body>` + group + `</body>`},
	})
	runPredicateCases(t, radioLabelAbsentJS("Randomly select questions"), []predicateCase{
		{name: "editor closed", html: `<body></body>`, wantPass: true},
		{name: "editor open", html: `<body><label>Randomly select questions</label></body>`},
	})
}

func TestSourceBankIsJS_Chrome(t *testing.T) {
	t.Parallel()
	runPredicateCases(t, sourceBankIsJS("Alpha Bank"), []predicateCase{
		{name: "the label Canvas shows", html: `<body><label for="s">Select the source bank</label><input id="s" value="Alpha Bank"></body>`, wantPass: true},
		{name: "input labelled by a label element", html: `<body><label for="s">Source bank</label><input id="s" value="Alpha Bank"></body>`, wantPass: true},
		{name: "label wrapping the input", html: `<body><label>Source bank <input value="Alpha Bank"></label></body>`, wantPass: true},
		{name: "aria-label", html: `<body><input aria-label="Source bank" value="Alpha Bank"></body>`, wantPass: true},
		{name: "span label in the same container", html: `<body><div><span>Source bank</span><input value="Alpha Bank"></div></body>`, wantPass: true},
		{name: "whitespace folded", html: `<body><label>Source bank <input value="  Alpha   Bank "></label></body>`, wantPass: true},
		{name: "another bank", html: `<body><label>Source bank <input value="Beta Bank"></label></body>`},
		{name: "a longer name is not a match", html: `<body><label>Source bank <input value="Alpha Bank 2"></label></body>`},
		{name: "the name sits in an unrelated input", html: `<body><input value="Alpha Bank"><label>Source bank <input value="Beta Bank"></label></body>`},
		{name: "no Source bank input", html: `<body><input value="Alpha Bank"></body>`},
		{name: "input appears after a delay", html: `<body><div id="p"></div>` + afterPolls(`document.getElementById('p').innerHTML='<label>Source bank <input value="Alpha Bank"></label>'`) + `</body>`, wantPass: true, wantFlip: true},
	})
}

func TestClickGroupEditJS_Chrome(t *testing.T) {
	t.Parallel()
	browserCtx := startBankChrome(t)
	const page = `<body><button data-automation="sdk-edit-question-button" onclick="window.hit='a'">questions 1 through 24</button>` +
		`<button data-automation="sdk-edit-question-button" onclick="window.hit='b'">questions 25 through 48</button></body>`
	for _, tt := range []struct {
		n       int
		want    bool
		wantHit string
	}{{0, true, "a"}, {1, true, "b"}, {2, false, ""}} {
		t.Run(fmt.Sprint(tt.n), func(t *testing.T) {
			t.Parallel()
			ctx := newTab(t, browserCtx)
			var got bool
			var hit string
			if err := chromedp.Do(ctx, chromedp.Navigate("data:text/html,"+urlEscapeHTML(page)), evaluateInto(clickGroupEditJS(tt.n), &got), evaluateInto(`window.hit || ''`, &hit)); err != nil {
				t.Fatal(err)
			}
			if got != tt.want || hit != tt.wantHit {
				t.Fatalf("clickGroupEditJS(%d) = %v, hit %q; want %v, %q", tt.n, got, hit, tt.want, tt.wantHit)
			}
		})
	}
}

func TestMarkQuestionCountInputJS_ClearsStaleMarker(t *testing.T) {
	t.Parallel()
	ctx := startBankChrome(t)
	var marked string
	err := chromedp.Do(ctx,
		chromedp.Navigate("data:text/html,"+urlEscapeHTML(`<body><div id="old"><span>Points</span><input id="stale" `+questionCountMarkerAttr+`="1"></div><div><span>Number of questions</span><input id="fresh"></div></body>`)),
		evaluateInto(markQuestionCountInputJS(), new(bool)),
		evaluateInto(`Array.from(document.querySelectorAll('input[`+questionCountMarkerAttr+`]')).map(i => i.id).join(',')`, &marked),
	)
	if err != nil {
		t.Fatal(err)
	}
	if marked != "fresh" {
		t.Fatalf("marked inputs = %q, want only the current field", marked)
	}
}

// TestReadGroupStates_Chrome checks the persisted-groups check against what the
// editors really show: a wrong count, a group that draws all of its bank's
// questions, a bank whose name is a prefix of another, and a missing group are
// each told apart.
func TestReadGroupStates_Chrome(t *testing.T) {
	t.Parallel()
	browserCtx := startBankChrome(t)
	for _, tt := range []struct {
		name    string
		groups  string // JS array literal of {bank, size, random}
		draws   []QuizDraw
		wantErr string
	}{
		{name: "every group as requested", groups: `[{bank:'Chapter 1',size:24,random:5},{bank:'Chapter 11',size:24,random:2}]`, draws: []QuizDraw{{"Chapter 1", 5}, {"Chapter 11", 2}}},
		{name: "wrong count", groups: `[{bank:'Chapter 1',size:24,random:4}]`, draws: []QuizDraw{{"Chapter 1", 5}}, wantErr: `count "4"`},
		{name: "count is a prefix of the wanted one", groups: `[{bank:'Chapter 1',size:24,random:5}]`, draws: []QuizDraw{{"Chapter 1", 50}}, wantErr: `count "5"`},
		{name: "group draws all questions", groups: `[{bank:'Chapter 1',size:24,random:0}]`, draws: []QuizDraw{{"Chapter 1", 24}}, wantErr: "all questions"},
		{name: "Chapter 1 is not Chapter 11", groups: `[{bank:'Chapter 11',size:24,random:5}]`, draws: []QuizDraw{{"Chapter 1", 5}}, wantErr: `no group draws from "Chapter 1"`},
		{name: "missing group", groups: `[{bank:'Chapter 1',size:24,random:5}]`, draws: []QuizDraw{{"Chapter 1", 5}, {"Chapter 2", 3}}, wantErr: "has 1 group(s), want 2"},
		{name: "extra group", groups: `[{bank:'Chapter 1',size:24,random:5},{bank:'Chapter 2',size:24,random:3}]`, draws: []QuizDraw{{"Chapter 1", 5}}, wantErr: "has 2 group(s), want 1"},
		{name: "the same bank twice", groups: `[{bank:'Chapter 1',size:24,random:5},{bank:'Chapter 1',size:24,random:5}]`, draws: []QuizDraw{{"Chapter 1", 5}, {"Chapter 2", 5}}, wantErr: `2 groups draw from "Chapter 1"`},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			api := pickerAPI{banks: []string{"x"}, transform: builderTransform}
			base := newPickerServer(t, &api)
			ctx := newTab(t, browserCtx)
			if err := chromedp.Do(ctx, chromedp.Navigate(base+"/"), chromedp.WaitReady(chromedp.CSS("body")),
				evaluateInto(`groups = `+tt.groups+`; render(); true`, new(bool))); err != nil {
				t.Fatal(err)
			}
			c := ChromedpImporter{run: chromedp.Do}
			var n int
			if err := chromedp.Do(ctx, evaluateInto(`groups.length`, &n)); err != nil {
				t.Fatal(err)
			}
			states, err := c.readGroupStates(ctx, c.run, n)
			if err == nil {
				err = checkDraws(states, tt.draws)
			}
			if tt.wantErr == "" && err != nil {
				t.Fatalf("check error = %v", err)
			}
			if tt.wantErr != "" && (err == nil || !strings.Contains(err.Error(), tt.wantErr)) {
				t.Fatalf("check error = %v, want %q", err, tt.wantErr)
			}
			var cancelled string
			var open bool
			if err := chromedp.Do(ctx, evaluateInto(`(window.cancelled || []).length + ''`, &cancelled), evaluateInto(`document.getElementById('editor').children.length > 0`, &open)); err != nil {
				t.Fatal(err)
			}
			if open || cancelled != fmt.Sprint(n) {
				t.Fatalf("every editor must be closed with Cancel (cancelled %s of %d, an editor open: %v)", cancelled, n, open)
			}
		})
	}
}

// TestBankGroupSteps_SlowSave_Chrome: Canvas applies Done up to ~4s later and the
// editor stays open meanwhile; a Cancel in that time drops the save. The group
// must be configured, and nothing may cancel the pending save.
func TestBankGroupSteps_SlowSave_Chrome(t *testing.T) {
	t.Parallel()
	browserCtx := startBankChrome(t)
	api := pickerAPI{banks: []string{"Alpha Bank", "Beta Bank"}, transform: builderTransform}
	base := newPickerServer(t, &api)
	ctx := newTab(t, browserCtx)
	if err := chromedp.Do(ctx, chromedp.Navigate(base+"/"), chromedp.WaitReady(chromedp.CSS("body")), evaluateInto(`window.saveDelay = 400; true`, new(bool))); err != nil {
		t.Fatal(err)
	}
	c := ChromedpImporter{run: chromedp.Do}
	for i, d := range []QuizDraw{{"Alpha Bank", 5}, {"Beta Bank", 2}} {
		if err := runQuizSteps(ctx, c.bankGroupSteps(c.run, i, d), nil); err != nil {
			t.Fatalf("bank %d (%s): %v", i, d.BankName, err)
		}
	}
	var groups string
	var dropped float64
	if err := chromedp.Do(ctx,
		evaluateInto(`groups.map(g => g.bank + '=' + g.random).join(',')`, &groups),
		evaluateInto(`window.dropped || 0`, &dropped),
	); err != nil {
		t.Fatal(err)
	}
	if want := "Alpha Bank=5,Beta Bank=2"; groups != want || dropped != 0 {
		t.Fatalf("groups = %q (want %q), saves dropped by a Cancel = %v (want 0)", groups, want, dropped)
	}
}

// TestBankGroupSteps_SaveNeverFinishes_Chrome: an editor that stays open after
// Done is reported, not worked around.
func TestBankGroupSteps_SaveNeverFinishes_Chrome(t *testing.T) {
	t.Parallel()
	browserCtx := startBankChrome(t)
	api := pickerAPI{banks: []string{"Alpha Bank"}, transform: builderTransform}
	base := newPickerServer(t, &api)
	ctx := newTab(t, browserCtx)
	if err := chromedp.Do(ctx, chromedp.Navigate(base+"/"), chromedp.WaitReady(chromedp.CSS("body")), evaluateInto(`window.saveDelay = 600000; true`, new(bool))); err != nil {
		t.Fatal(err)
	}
	c := ChromedpImporter{run: chromedp.Do}
	err := runQuizSteps(ctx, c.bankGroupSteps(c.run, 0, QuizDraw{"Alpha Bank", 5}), nil)
	if err == nil || !strings.Contains(err.Error(), "Canvas did not accept the group settings") {
		t.Fatalf("error = %v, want %q", err, "Canvas did not accept the group settings")
	}
	var cancelled float64
	if err := chromedp.Do(ctx, evaluateInto(`(window.cancelled || []).length`, &cancelled)); err != nil {
		t.Fatal(err)
	}
	if cancelled != 0 {
		t.Fatalf("an editor with a pending save was cancelled %v time(s)", cancelled)
	}
}

// TestReadGroupStates_SlowFill_Chrome: the editor's inputs fill 150ms after it
// opens; the state must be read once they have.
func TestReadGroupStates_SlowFill_Chrome(t *testing.T) {
	t.Parallel()
	browserCtx := startBankChrome(t)
	api := pickerAPI{banks: []string{"x"}, transform: builderTransform}
	base := newPickerServer(t, &api)
	ctx := newTab(t, browserCtx)
	if err := chromedp.Do(ctx, chromedp.Navigate(base+"/"), chromedp.WaitReady(chromedp.CSS("body")),
		evaluateInto(`groups = [{bank:'Chapter 1',size:24,random:5}]; window.fillDelay = 150; render(); true`, new(bool))); err != nil {
		t.Fatal(err)
	}
	c := ChromedpImporter{run: chromedp.Do}
	got, err := c.readGroupState(ctx, c.run, 0)
	if err != nil {
		t.Fatalf("readGroupState() error = %v", err)
	}
	if want := (groupState{Source: "Chapter 1", Random: true, Count: "5"}); got != want {
		t.Fatalf("readGroupState() = %+v, want %+v", got, want)
	}
}

func TestEditorButtonsJS_Chrome(t *testing.T) {
	t.Parallel()
	browserCtx := startBankChrome(t)
	for _, tt := range []struct {
		name    string
		js      string
		html    string
		wantHit string
	}{
		{name: "Done by its automation attribute", js: clickDoneJS, html: `<button onclick="window.hit='text'">Done reading</button><button data-automation="sdk-done-button" onclick="window.hit='attr'">Save</button>`, wantHit: "attr"},
		{name: "Done by text as a fallback", js: clickDoneJS, html: `<button onclick="window.hit='text'">Done</button>`, wantHit: "text"},
		{name: "no Done", js: clickDoneJS, html: `<button>Cancel</button>`},
		{name: "random option by its radio value", js: clickRandomOptionJS, html: `<input type="radio" value="all" onclick="window.hit='all'"><input type="radio" value="rand" onclick="window.hit='rand'">`, wantHit: "rand"},
		{name: "random option by label text as a fallback", js: clickRandomOptionJS, html: `<label onclick="window.hit='label'">Randomly select questions</label>`, wantHit: "label"},
		{name: "no random option", js: clickRandomOptionJS, html: `<label>Select all</label>`},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			ctx := newTab(t, browserCtx)
			var got bool
			var hit string
			if err := chromedp.Do(ctx, chromedp.Navigate("data:text/html,"+urlEscapeHTML("<body>"+tt.html+"</body>")), evaluateInto(tt.js, &got), evaluateInto(`window.hit || ''`, &hit)); err != nil {
				t.Fatal(err)
			}
			if got != (tt.wantHit != "") || hit != tt.wantHit {
				t.Fatalf("clicked = %v, hit %q; want hit %q", got, hit, tt.wantHit)
			}
		})
	}
}
