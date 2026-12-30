package itembank_test

import (
	"archive/zip"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/jh125486/pdf2qti/internal/itembank"
)

func TestNormalizeHTML_Table(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct {
		name, in, want string
	}{
		{name: "plain", in: "What is a pipe?", want: "What is a pipe?"},
		{name: "paragraph wrapper", in: "<p>What is a pipe?</p>", want: "What is a pipe?"},
		{name: "block tags separate text", in: "<p>one</p><p>two</p>", want: "one two"},
		{name: "span dropped without a gap", in: "wo<span>rd</span>", want: "word"},
		{name: "code boundaries become backticks", in: "Call <code>read()</code> now", want: "Call `read()` now"},
		{name: "br is a line break collapsed to space", in: "a<br>b<br/>c", want: "a b c"},
		{name: "pre dropped", in: "<pre>x = 1;</pre>", want: "x = 1;"},
		{name: "entities decode after stripping", in: "a &lt; b &amp;&amp; c &gt; d", want: "a < b && c > d"},
		{name: "escaped header kept", in: "Include &lt;stdio.h&gt; first", want: "Include <stdio.h> first"},
		{name: "raw header kept as text", in: "Include <stdio.h> first", want: "Include <stdio.h> first"},
		{name: "C++ header kept as text", in: "Include <string> and <vector>", want: "Include <string> and <vector>"},
		{name: "escaped tag text is not stripped", in: "Use &lt;p&gt;paragraph&lt;/p&gt; markup", want: "Use <p>paragraph</p> markup"},
		{name: "escaped header inside code", in: "<code>#include &lt;stdio.h&gt;</code>", want: "`#include <stdio.h>`"},
		{name: "non-breaking space and newlines", in: "a&nbsp;b\n\n  c", want: "a b c"},
		{name: "comment dropped", in: "a<!-- note -->b", want: "ab"},
		{name: "attributes dropped", in: `<p class="x" style="y">hi</p>`, want: "hi"},
		{name: "less-than sign in prose", in: "if a < b then", want: "if a < b then"},
		{name: "superscript is kept so 2<sup>10</sup> differs from 210", in: "2<sup>10</sup>", want: "2⟦sup⟧10⟦/sup⟧"},
		{name: "subscript is kept", in: "H<sub>2</sub>O", want: "H⟦sub⟧2⟦/sub⟧O"},
		{name: "sup and sub markup is canonical: case and attributes ignored", in: `x<SUP class="a">2</Sup> y<SUB id=b>i</SUB>`, want: "x⟦sup⟧2⟦/sup⟧ y⟦sub⟧i⟦/sub⟧"},
		{name: "image with src becomes a placeholder with its alt", in: `<img src="https://a.example/1.png" alt="A pipe">`, want: "⟦image: A pipe⟧"},
		{name: "rewritten src and attribute order do not matter", in: `<img alt='A pipe' class=x src=/files/2.png />`, want: "⟦image: A pipe⟧"},
		{name: "unquoted alt and entities in alt", in: `<img src=x alt=pipe>|<img src="y" alt="a &amp; b">`, want: "⟦image: pipe⟧|⟦image: a & b⟧"},
		{name: "image without alt", in: `<img src="x"><img src="y" alt="">`, want: "⟦image⟧⟦image⟧"},
		{name: "image without src stays text", in: `<img alt="x">`, want: `<img alt="x">`},
		{name: "src named inside the alt value is not a src", in: `<img alt="see src='x'">`, want: `<img alt="see src='x'">`},
		{name: "escaped sup text is not markup", in: "2&lt;sup&gt;10&lt;/sup&gt;", want: "2<sup>10</sup>"},
		{name: "literal brackets are escaped so the marker cannot be forged", in: "a ⟦sup⟧ b", want: "a ⟦⟦sup⟦⟧ b"},
		{name: "a closing bracket inside the alt differs from one after the image", in: `<img src=a alt="a⟧">`, want: "⟦image: a⟦⟧⟧"},
		{name: "a closing bracket after the image", in: `<img src=a alt="a">⟧`, want: "⟦image: a⟧⟦⟧"},
		{name: "a raw private-use character is not a marker", in: "x\ue003y", want: "x[U+E003]y"},
		{name: "raw marker characters are not markers", in: "a\ue000b\ue001c\ue002d", want: "a[U+E000]b[U+E001]c[U+E002]d"},
		{name: "upper-case attribute names", in: `<IMG SRC="x" ALT="Pipe">`, want: "⟦image: Pipe⟧"},
		{name: "entities decode inside a tag kept as text", in: `<string a="&lt;"> <img alt="&lt;">`, want: `<string a="<"> <img alt="<">`},
		{name: "private-use references are not markers, in any spelling", in: "&#57347; &#xe003; &#X00E003 &#0000057347;z &#57344;", want: "[U+E003] [U+E003] [U+E003] [U+E003]z [U+E000]"},
		{name: "other numeric references still decode", in: "&#65;&#x42;&#57354;&#xFFFFFFFFFF;", want: "AB\ue00a\ufffd"},
		{name: "alt entity for a non-breaking space equals the literal one", in: "<img src=a alt=\"a&nbsp;b\">|<img src=b alt=\"a\u00a0b\">", want: "⟦image: a b⟧|⟦image: a b⟧"},
		{name: "a blank alt of non-breaking spaces is no alt", in: `<img src=a alt="&nbsp;">`, want: "⟦image⟧"},
		{name: "alt is not decoded twice", in: `<img src=a alt="&amp;lt;">`, want: "⟦image: &lt;⟧"},
		{name: "a less-than sign in a quoted value", in: `<img src="a.png" alt="i < n">`, want: "⟦image: i < n⟧"},
		{name: "less-than before the closing quote", in: `<img src="a.png" alt="n <">`, want: "⟦image: n <⟧"},
		{name: "pre with a greater-than in an attribute drops the first line break", in: "<pre title=\"a > b\">\nx</pre>", want: "x"},
		{name: "greater-than inside a double-quoted attribute value", in: `<img src="a" alt="x > y">`, want: "⟦image: x > y⟧"},
		{name: "greater-than inside a single-quoted attribute value", in: `<span title='a > b'>text</span>`, want: "text"},
		{name: "a stray quote makes it text, not a tag", in: `<b it's>x`, want: `<b it's>x`},
		{name: "a tag-like run in a quoted value", in: `<img src="a.png" alt="i<n and <b>">`, want: "⟦image: i<n and <b>⟧"},
		{name: "shift operators in a quoted value", in: `<img src="a.png" alt="1 << 2">|<img src='a.png' alt='<<'>`, want: "⟦image: 1 << 2⟧|⟦image: <<⟧"},
		{name: "spaces around the equals sign", in: `<img src = "a.png" alt = 'x < y'>`, want: "⟦image: x < y⟧"},
		{name: "no space between two attributes", in: `<img src="a.png"alt="pipe">`, want: "⟦image: pipe⟧"},
		{name: "the first of two alts counts", in: `<img src=x alt="one" ALT="two">|<img src=x alt="" alt="two">`, want: "⟦image: one⟧|⟦image⟧"},
		{name: "a slash belongs to an unquoted value", in: `<img src=x alt=docs/>|<img src=x alt=docs />|<img src=x alt="docs"/>`, want: "⟦image: docs/⟧|⟦image: docs⟧|⟦image: docs⟧"},
		{name: "overflowing references are not markers", in: "2&#x10000E003;10&#4295024644;", want: "2[U+E003]10[U+E004]"},
		{name: "a reference split by a removed tag is no reference to a marker", in: "&#57<!-- -->347;10&#57<b></b>348;", want: "9347;109348;"},
		{name: "a marker reference in an alt", in: `<img src=a alt="x&#57352;y">`, want: "⟦image: x[U+E008]y⟧"},
		{name: "data-src is not src", in: `<img data-src="x" alt="a">`, want: `<img data-src="x" alt="a">`},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			if got := itembank.NormalizeHTML(tt.in); got != tt.want {
				t.Fatalf("NormalizeHTML(%q) = %q, want %q", tt.in, got, tt.want)
			}
		})
	}
}

// TestNormalize_Preformatted: code keeps its line breaks and indentation on both
// sides of the comparison, while ordinary text still folds.
func TestNormalize_Preformatted(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct {
		name, in, want string
	}{
		{name: "line break and indentation kept", in: "<p>What  does\n this print?</p><pre>if ready:\n    run()</pre>", want: "What does this print? if ready:\n    run()"},
		{name: "one line differs from two", in: "<pre>if ready: run()</pre>", want: "if ready: run()"},
		{name: "code inside pre, attribute spaces untouched", in: "<pre class=\"a b\"><code class=\"c d\">x\n\ty</code></pre>", want: "`x\n\ty`"},
		{name: "br, CRLF and non-breaking spaces", in: "<pre>a<br>b\r\n&nbsp;c</pre>", want: "a\nb\n c"},
		{name: "whitespace written as character references", in: "<pre>if ready:&#10;&#32;&#x20;run()&NewLine;&Tab;x&#xA;&nbsp;y &#60;b&#62;</pre>", want: "if ready:\n  run()\n\tx\n y <b>"},
		{name: "first line break and line-end spaces are not content", in: "<pre>\na  \nb</pre>", want: "a\nb"},
		{name: "blank lines at the end are not content", in: "<pre>a\n</pre>", want: "a"},
		{name: "blank lines at the end inside code", in: "<pre><code>a\n\n</code></pre>", want: "`a`"},
		{name: "leading br is content", in: "<pre><br>a</pre>", want: "\na"},
		{name: "escaped tag text survives", in: "<pre>#include &lt;stdio.h&gt;\nint x;</pre>", want: "#include <stdio.h>\nint x;"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			if got := itembank.NormalizeHTML(tt.in); got != tt.want {
				t.Errorf("NormalizeHTML(%q) = %q, want %q", tt.in, got, tt.want)
			}
			if got := itembank.NormalizePackageHTML(tt.in); got != tt.want {
				t.Errorf("NormalizePackageHTML(%q) = %q, want %q", tt.in, got, tt.want)
			}
		})
	}
}

func TestNormalizePackageHTML_Table(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct {
		name, in, want string
		// live, when set, is how Canvas serves the same text: it must normalize
		// to want as well.
		live string
	}{
		{name: "balanced markup is stripped as usual", in: "<p>Call <code>read()</code> now</p>", want: "Call `read()` now"},
		{name: "void tags are markup", in: "a<br>b<br/>c<hr>d<img src=x>e<img>", want: "a b c d⟦image⟧e<img>"},
		{name: "image src may be rewritten", in: `<img src="a.png" alt="Pipe">`, want: "⟦image: Pipe⟧", live: `<img alt="Pipe" src="https://canvas.example/x.png">`},
		{name: "a less-than sign in alt equals its escaped form with a rewritten src", in: `<img src="a.png" alt="i < n">`, want: "⟦image: i < n⟧", live: `<img alt="i &lt; n" src="https://canvas.example/x.png">`},
		{name: "sup and sub survive pairing", in: "2<SUP>10</SUP> H<sub class=a>2</sub>O", want: "2⟦sup⟧10⟦/sup⟧ H⟦sub⟧2⟦/sub⟧O", live: `2<sup>10</sup> H<sub>2</sub>O`},
		{name: "sup, written the same way live", in: "2<sup>10</sup>", want: "2⟦sup⟧10⟦/sup⟧", live: "2<sup>10</sup>"},
		{name: "an unclosed paragraph tag stays text, so its loss is reported (the closing tag pairs with the nearest open one)", in: "<p>Use the <p> tag</p>", want: "<p>Use the tag"},
		{name: "a bare paragraph choice is text", in: "<p>", want: "<p>"},
		{name: "a bare item choice is text", in: "<li>", want: "<li>"},
		{name: "a tag named inside a div is text", in: "<div>The <p> tag</div>", want: "The <p> tag"},
		{name: "text after a closed pair stays text", in: "<p>a</p> then the <p> tag is dropped", want: "a then the <p> tag is dropped"},
		{name: "unclosed list item is text", in: "<ul><li>a<li>b</ul>", want: "<li>a<li>b"},
		{name: "unclosed listed tag is prose", in: "Explain why goto <label> is discouraged", want: "Explain why goto <label> is discouraged"},
		{name: "unclosed paragraph is prose", in: "<p>one<p>two", want: "<p>one<p>two"},
		{name: "a stray closing tag is prose", in: "text </span> more", want: "text </span> more"},
		{name: "matched pair beside an unmatched one", in: "<b>bold</b> and <em>emphasis", want: "bold and <em>emphasis"},
		{name: "nested and matched", in: "<div><span>a</span><span>b</span></div>", want: "ab"},
		{name: "headers stay text", in: "Include <stdio.h> first", want: "Include <stdio.h> first"},
		{name: "comment dropped", in: "a<!-- note -->b", want: "ab"},
		{name: "an unquoted address ending in a slash does not close its tag", in: `<a href=http://x.example/>link</a>`, want: "link", live: `<a href="http://x.example/">link</a>`},
		{name: "a self-closed tag needs no closing tag", in: `a<span class="x"/>b`, want: "ab"},
		{name: "private-use characters and references are not markers", in: "x\ue003y &#57347;", want: "x[U+E003]y [U+E003]"},
		{name: "raw marker characters are not markers", in: "a\ue000b\ue001c\ue002d", want: "a[U+E000]b[U+E001]c[U+E002]d"},
		{name: "entities decode inside an unclosed tag kept as text", in: `Use <p title="&lt;"> here`, want: `Use <p title="<"> here`},
		{name: "a private-use reference in pre", in: "<pre>a &#57344;\n b</pre>", want: "a [U+E000]\n b", live: "<pre>a &#xE000;\n b</pre>"},
		{name: "case-insensitive pairing", in: "<B>x</b>", want: "x"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			if got := itembank.NormalizePackageHTML(tt.in); got != tt.want {
				t.Fatalf("NormalizePackageHTML(%q) = %q, want %q", tt.in, got, tt.want)
			}
			if tt.live != "" {
				if got := itembank.NormalizeHTML(tt.live); got != tt.want {
					t.Fatalf("NormalizeHTML(%q) = %q, want %q", tt.live, got, tt.want)
				}
			}
		})
	}
}

// qtiItem builds one QTI item the way internal/qti writes it.
func qtiItem(ident, stem, cardinality string, choices []string, correct ...int) string {
	var b strings.Builder
	b.WriteString(`<item ident="` + ident + `"><presentation><material><mattext texttype="text/html"><![CDATA[` + stem + `]]></mattext></material>`)
	b.WriteString(`<response_lid ident="` + ident + `_resp" rcardinality="` + cardinality + `"><render_choice>`)
	for i, c := range choices {
		b.WriteString(`<response_label ident="` + ident + `_c` + strconv.Itoa(i+1) + `"><material><mattext texttype="text/html"><![CDATA[` + c + `]]></mattext></material></response_label>`)
	}
	b.WriteString(`</render_choice></response_lid></presentation><resprocessing><respcondition continue="No"><conditionvar>`)
	wrap := len(correct) > 1
	if wrap {
		b.WriteString("<and>")
	}
	for _, c := range correct {
		b.WriteString(`<varequal respident="` + ident + `_resp">` + ident + `_c` + strconv.Itoa(c+1) + `</varequal>`)
	}
	if wrap {
		b.WriteString("</and>")
	}
	b.WriteString(`</conditionvar><setvar action="Set" varname="SCORE">100</setvar></respcondition></resprocessing></item>`)
	return b.String()
}

func writePackage(t *testing.T, items ...string) string {
	t.Helper()
	return writePackageBody(t, `<section>`+strings.Join(items, "")+`</section>`)
}

// writePackageBody writes a package whose assessment holds body (sections).
func writePackageBody(t *testing.T, body string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "bank.zip")
	f, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	zw := zip.NewWriter(f)
	for name, content := range map[string]string{
		"imsmanifest.xml": `<manifest><resources><resource type="imsqti_xmlv1p2"><file href="quiz.xml"/></resource></resources></manifest>`,
		"quiz.xml":        `<questestinterop xmlns="http://www.imsglobal.org/xsd/ims_qtiasiv1p2p1"><assessment title="Sample Bank">` + body + `</assessment></questestinterop>`,
	} {
		w, err := zw.Create(name)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := w.Write([]byte(content)); err != nil {
			t.Fatal(err)
		}
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestReadPackage_Table(t *testing.T) {
	t.Parallel()
	pkgPath := writePackage(t,
		qtiItem("q1", "Is <code>fork()</code> a system call?", "Single", []string{"True", "False"}, 0),
		qtiItem("q2", "Pick the pipe header: &lt;unistd.h&gt;", "Single", []string{"<code>pipe()</code>", "`wait()`", "alarm"}, 0),
		qtiItem("q3", "Select all signals.", "Multiple", []string{"SIGINT", "malloc", "SIGTERM"}, 0, 2),
	)
	got, err := itembank.ReadPackage(pkgPath)
	if err != nil {
		t.Fatalf("ReadPackage() error = %v", err)
	}
	if got.Title != "Sample Bank" {
		t.Errorf("Title = %q", got.Title)
	}
	want := []itembank.Question{
		{Number: 1, Kind: itembank.KindTrueFalse, Stem: "Is `fork()` a system call?", Correct: []string{"true"}},
		{Number: 2, Kind: itembank.KindSingle, Stem: "Pick the pipe header: <unistd.h>", Choices: []string{"`pipe()`", "`wait()`", "alarm"}, Correct: []string{"`pipe()`"}},
		{Number: 3, Kind: itembank.KindMultiple, Stem: "Select all signals.", Choices: []string{"SIGINT", "malloc", "SIGTERM"}, Correct: []string{"SIGINT", "SIGTERM"}},
	}
	if !reflect.DeepEqual(got.Questions, want) {
		t.Fatalf("Questions = %+v\nwant %+v", got.Questions, want)
	}
	for name, path := range map[string]string{"missing file": filepath.Join(t.TempDir(), "none.zip")} {
		if _, err := itembank.ReadPackage(path); err == nil {
			t.Errorf("%s: ReadPackage() error = nil", name)
		}
	}
}

// TestReadPackage_Scoring: only a condition that awards points marks a correct
// choice, and a rule that cannot be read is refused.
func TestReadPackage_Scoring(t *testing.T) {
	t.Parallel()
	base := qtiItem("q1", "Pick one", "Single", []string{"A", "B"}, 0)
	extra := func(setvar string) string {
		return strings.Replace(base, "<resprocessing>", `<resprocessing><respcondition><conditionvar><varequal respident="q1_resp">q1_c2</varequal></conditionvar>`+setvar+`</respcondition>`, 1)
	}
	for _, tt := range []struct {
		name, item, wantErr string
	}{
		{name: "wrong answer scored zero", item: extra(`<setvar action="Set">0</setvar>`)},
		{name: "feedback only", item: extra("")},
		{name: "unsupported action", item: extra(`<setvar action="Multiply">2</setvar>`), wantErr: "question 1: unsupported scoring rule"},
		{name: "unreadable value", item: extra(`<setvar action="Set">many</setvar>`), wantErr: "unsupported scoring rule"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			pkg, err := itembank.ReadPackage(writePackage(t, tt.item))
			if tt.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
					t.Fatalf("ReadPackage() error = %v, want %q", err, tt.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if got := pkg.Questions[0].Correct; !slices.Equal(got, []string{"A"}) {
				t.Fatalf("Correct = %q, want only A", got)
			}
		})
	}
}

// TestReadPackage_OnePairMatching: a matching question with a single pair has
// one response, like a choice question; its prompt tells them apart.
func TestReadPackage_OnePairMatching(t *testing.T) {
	t.Parallel()
	item := strings.Replace(qtiItem("q1", "Match", "Single", []string{"Right"}, 0), "<render_choice>", `<material><mattext>Left</mattext></material><render_choice>`, 1)
	pkg, err := itembank.ReadPackage(writePackage(t, item))
	if err != nil {
		t.Fatal(err)
	}
	if q := pkg.Questions[0]; q.Kind != itembank.KindOther || q.Other != "matching" {
		t.Fatalf("question = %+v, want a matching question", q)
	}
}

// TestReadPackage_Ordering: an ordering question is a type verify-bank cannot
// compare, so against the live one it gives a warning and no difference.
func TestReadPackage_Ordering(t *testing.T) {
	t.Parallel()
	pkg, err := itembank.ReadPackage(writePackage(t, qtiItem("q1", "Order these", "Ordered", []string{"first", "second"}, 0)))
	if err != nil {
		t.Fatal(err)
	}
	if q := pkg.Questions[0]; q.Kind != itembank.KindOther || q.Other != "ordering" {
		t.Fatalf("question = %+v, want an ordering question", q)
	}
	live := []itembank.Question{{Kind: itembank.KindOther, Other: "question type Ordering", Stem: "Order these"}}
	diffs, warnings := itembank.Compare(pkg.Questions, live, false)
	if want := []string{"question 1 (ordering): key/choices not verified"}; len(diffs) != 0 || !slices.Equal(warnings, want) {
		t.Fatalf("Compare() = %v, %q, want no difference and %q", diffs, warnings, want)
	}
}

func TestReadPackage_NestedSections(t *testing.T) {
	t.Parallel()
	one := qtiItem("q1", "First", "Single", []string{"a", "b"}, 0)
	two := qtiItem("q2", "Second", "Single", []string{"a", "b"}, 1)
	three := qtiItem("q3", "Third", "Single", []string{"a", "b"}, 0)
	four := qtiItem("q4", "Fourth", "Single", []string{"a", "b"}, 1)
	for _, tt := range []struct {
		name string
		body string
		want []string
	}{
		{name: "flat", body: `<section>` + one + two + `</section>`, want: []string{"First", "Second"}},
		{name: "nested section", body: `<section>` + one + `<section>` + two + `</section>` + three + `</section>`, want: []string{"First", "Second", "Third"}},
		{name: "several sections, deeply nested, in document order", body: `<section><section><section>` + one + `</section>` + two + `</section></section><section>` + three + `<section>` + four + `</section></section>`, want: []string{"First", "Second", "Third", "Fourth"}},
		{name: "items outside any section are counted too and rejected", body: `<section>` + one + `</section>` + two, want: nil},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			got, err := itembank.ReadPackage(writePackageBody(t, tt.body))
			if tt.want == nil {
				if err == nil || !strings.Contains(err.Error(), "question items") {
					t.Fatalf("ReadPackage() error = %v, want the item-count mismatch", err)
				}
				return
			}
			if err != nil {
				t.Fatalf("ReadPackage() error = %v", err)
			}
			var stems []string
			for i, q := range got.Questions {
				stems = append(stems, q.Stem)
				if q.Number != i+1 {
					t.Errorf("question %d numbered %d", i+1, q.Number)
				}
			}
			if !reflect.DeepEqual(stems, tt.want) {
				t.Fatalf("stems = %q, want %q", stems, tt.want)
			}
		})
	}
}

func TestParseBankEntries_Table(t *testing.T) {
	t.Parallel()
	body := `{"total":4,"entries":[
	 {"id":"1","entry_type":"Item","entry":{"item_body":"<p>Pick one</p>","user_response_type":"Uuid",
	   "interaction_data":{"choices":[{"id":"b","position":2,"item_body":"<p>two</p>"},{"id":"a","position":1,"item_body":"<p>one</p>"}]},
	   "scoring_data":{"value":"b"}}},
	 {"id":"2","entry_type":"Item","entry":{"item_body":"Pick many","user_response_type":"MultipleUuid",
	   "interaction_data":{"choices":[{"id":"x","position":1,"item_body":"X"},{"id":"y","position":2,"item_body":"Y"},{"id":"z","position":3,"item_body":"Z"}]},
	   "scoring_data":{"value":["z","x"]}}},
	 {"id":"3","entry_type":"Item","entry":{"item_body":"Is it so?","user_response_type":"Boolean","interaction_data":{},"scoring_data":{"value":false}}},
	 {"id":"4","entry_type":"Item","entry":{"item_body":"Is it so too?","user_response_type":"Uuid",
	   "interaction_data":{"choices":[{"id":"t","position":1,"item_body":"True"},{"id":"f","position":2,"item_body":"False"}]},"scoring_data":{"value":"t"}}},
	 {"id":"5","entry_type":"Item","entry":{"item_body":"Essay?","user_response_type":"Essay","interaction_data":{},"scoring_data":{}}}
	]}`
	total, got, err := itembank.ParseBankEntries([]byte(body))
	if err != nil {
		t.Fatalf("ParseBankEntries() error = %v", err)
	}
	if total != 4 {
		t.Errorf("total = %d, want 4", total)
	}
	want := []itembank.Question{
		{Kind: itembank.KindSingle, Stem: "Pick one", Choices: []string{"one", "two"}, Correct: []string{"two"}},
		{Kind: itembank.KindMultiple, Stem: "Pick many", Choices: []string{"X", "Y", "Z"}, Correct: []string{"X", "Z"}},
		{Kind: itembank.KindTrueFalse, Stem: "Is it so?", Correct: []string{"false"}},
		{Kind: itembank.KindTrueFalse, Stem: "Is it so too?", Correct: []string{"true"}},
		{Kind: itembank.KindOther, Other: "question type Essay", Stem: "Essay?"},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("questions = %+v\nwant %+v", got, want)
	}
	if _, _, err := itembank.ParseBankEntries([]byte("not json")); err == nil {
		t.Error("ParseBankEntries(not json) error = nil")
	}
}

// TestParseBankEntries_Shapes: an entry whose data has an unexpected shape never
// breaks the page; it is reported as a question that cannot be compared.
func TestParseBankEntries_Shapes(t *testing.T) {
	t.Parallel()
	normal := `{"id":"n","entry_type":"Item","entry":{"item_body":"Pick one","user_response_type":"Uuid","interaction_data":{"choices":[{"id":"a","position":1,"item_body":"one"}]},"scoring_data":{"value":"a"}}}`
	for _, tt := range []struct {
		name, entry string
		want        itembank.Question
	}{
		{name: "ordering keyed by id, whatever the response type says",
			entry: `{"id":"o","entry_type":"Item","entry":{"item_body":"Order these","interaction_type_slug":"ordering","user_response_type":"Uuid","interaction_data":{"choices":{"u1":{"id":"u1","item_body":"first"},"u2":{"id":"u2","item_body":"second"}}},"scoring_data":{"value":["u1","u2"]}}}`,
			want:  itembank.Question{Kind: itembank.KindOther, Other: "question type Ordering", Stem: "Order these"}},
		{name: "ordering without a slug but with an object of choices",
			entry: `{"id":"o","entry_type":"Item","entry":{"item_body":"Order these","user_response_type":"MultipleUuid","interaction_data":{"choices":{"u1":{"id":"u1","item_body":"first"}}},"scoring_data":{"value":["u1"]}}}`,
			want:  itembank.Question{Kind: itembank.KindOther, Other: "choice question whose choices could not be read", Unreadable: true, Stem: "Order these"}},
		{name: "interaction data that is a list",
			entry: `{"id":"x","entry_type":"Item","entry":{"item_body":"Odd","user_response_type":"Uuid","interaction_data":[1],"scoring_data":{"value":"a"}}}`,
			want:  itembank.Question{Kind: itembank.KindOther, Other: "choice question whose choices could not be read", Unreadable: true, Stem: "Odd"}},
		{name: "interaction data that is a string, on an essay",
			entry: `{"id":"x","entry_type":"Item","entry":{"item_body":"Essay?","user_response_type":"Essay","interaction_data":"none","scoring_data":{}}}`,
			want:  itembank.Question{Kind: itembank.KindOther, Other: "question type Essay", Stem: "Essay?"}},
		{name: "interaction data that is null, on true/false",
			entry: `{"id":"x","entry_type":"Item","entry":{"item_body":"So?","user_response_type":"Boolean","interaction_data":null,"scoring_data":{"value":true}}}`,
			want:  itembank.Question{Kind: itembank.KindTrueFalse, Stem: "So?", Correct: []string{"true"}}},
		{name: "null answer of a true/false question is not false",
			entry: `{"id":"x","entry_type":"Item","entry":{"item_body":"So?","user_response_type":"Boolean","scoring_data":{"value":null}}}`,
			want:  itembank.Question{Kind: itembank.KindOther, Other: "true/false question without a readable answer", Unreadable: true, Stem: "So?"}},
		{name: "missing answer of a true/false question",
			entry: `{"id":"x","entry_type":"Item","entry":{"item_body":"So?","user_response_type":"Boolean","scoring_data":{}}}`,
			want:  itembank.Question{Kind: itembank.KindOther, Other: "true/false question without a readable answer", Unreadable: true, Stem: "So?"}},
		{name: "answer of a true/false question that is not a bool",
			entry: `{"id":"x","entry_type":"Item","entry":{"item_body":"So?","user_response_type":"Boolean","scoring_data":{"value":"true"}}}`,
			want:  itembank.Question{Kind: itembank.KindOther, Other: "true/false question without a readable answer", Unreadable: true, Stem: "So?"}},
		{name: "null choices are no choices",
			entry: `{"id":"x","entry_type":"Item","entry":{"item_body":"None","user_response_type":"Uuid","interaction_data":{"choices":null},"scoring_data":{"value":"a"}}}`,
			want:  itembank.Question{Kind: itembank.KindSingle, Stem: "None", Correct: []string{"(unknown choice a)"}}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			total, got, err := itembank.ParseBankEntries([]byte(`{"total":2,"entries":[` + tt.entry + `,` + normal + `]}`))
			if err != nil {
				t.Fatalf("ParseBankEntries() error = %v: the page must still decode", err)
			}
			wantNormal := itembank.Question{Kind: itembank.KindSingle, Stem: "Pick one", Choices: []string{"one"}, Correct: []string{"one"}}
			if total != 2 || len(got) != 2 || !reflect.DeepEqual(got[0], tt.want) || !reflect.DeepEqual(got[1], wantNormal) {
				t.Fatalf("questions = %+v\nwant %+v and %+v", got, tt.want, wantNormal)
			}
		})
	}
}

func q(number int, kind itembank.QuestionKind, stem string, choices []string, correct ...string) itembank.Question {
	return itembank.Question{Number: number, Kind: kind, Stem: stem, Choices: choices, Correct: correct}
}

func TestCompare_Table(t *testing.T) {
	t.Parallel()
	abc := []string{"a", "b", "c"}
	mc := func(n int, stem string) itembank.Question { return q(n, itembank.KindSingle, stem, abc, "a") }
	for _, tt := range []struct {
		name         string
		pkg, live    []itembank.Question
		appendMode   bool
		want         []itembank.DifferenceKind
		wantText     []string
		wantWarnings []string
	}{
		{name: "identical", pkg: []itembank.Question{mc(1, "one"), mc(2, "two")}, live: []itembank.Question{mc(0, "two"), mc(0, "one")}},
		{name: "live order and choice order do not matter",
			pkg:  []itembank.Question{q(1, itembank.KindSingle, "s", []string{"a", "b"}, "a")},
			live: []itembank.Question{q(0, itembank.KindSingle, "s", []string{"b", "a"}, "a")}},
		{name: "missing question", pkg: []itembank.Question{mc(1, "one"), mc(2, "totally unrelated stem here")}, live: []itembank.Question{mc(0, "one")},
			want: []itembank.DifferenceKind{itembank.DiffMissing}, wantText: []string{"package question 2"}},
		{name: "extra live question is a difference", pkg: []itembank.Question{mc(1, "one")}, live: []itembank.Question{mc(0, "one"), mc(0, "stray")},
			want: []itembank.DifferenceKind{itembank.DiffExtra}, wantText: []string{"live-only question", "stray"}},
		{name: "extra live question is fine when appending", pkg: []itembank.Question{mc(1, "one")}, live: []itembank.Question{mc(0, "one"), mc(0, "stray")}, appendMode: true},
		{name: "append still requires every package question", pkg: []itembank.Question{mc(1, "one"), mc(2, "totally unrelated stem here")}, live: []itembank.Question{mc(0, "one"), mc(0, "stray")}, appendMode: true,
			want: []itembank.DifferenceKind{itembank.DiffMissing}},
		{name: "different type", pkg: []itembank.Question{mc(1, "one")}, live: []itembank.Question{q(0, itembank.KindMultiple, "one", abc, "a")},
			want: []itembank.DifferenceKind{itembank.DiffType}},
		{name: "lost choice", pkg: []itembank.Question{mc(1, "one")}, live: []itembank.Question{q(0, itembank.KindSingle, "one", []string{"a", "b"}, "a")},
			want: []itembank.DifferenceKind{itembank.DiffChoices}, wantText: []string{`only in the package ["c"]`}},
		{name: "changed choice text", pkg: []itembank.Question{mc(1, "one")}, live: []itembank.Question{q(0, itembank.KindSingle, "one", []string{"a", "b", "C"}, "a")},
			want: []itembank.DifferenceKind{itembank.DiffChoices}, wantText: []string{`only live ["C"]`}},
		{name: "wrong key", pkg: []itembank.Question{mc(1, "one")}, live: []itembank.Question{q(0, itembank.KindSingle, "one", abc, "b")},
			want: []itembank.DifferenceKind{itembank.DiffKey}},
		{name: "multiple answer key differs", pkg: []itembank.Question{q(1, itembank.KindMultiple, "m", abc, "a", "b")}, live: []itembank.Question{q(0, itembank.KindMultiple, "m", abc, "a")},
			want: []itembank.DifferenceKind{itembank.DiffKey}},
		{name: "true false key", pkg: []itembank.Question{q(1, itembank.KindTrueFalse, "tf", nil, "true")}, live: []itembank.Question{q(0, itembank.KindTrueFalse, "tf", nil, "false")},
			want: []itembank.DifferenceKind{itembank.DiffKey}},
		{name: "text lost on import is reported with both stems",
			pkg:  []itembank.Question{mc(1, "Which header declares printf? <stdio.h> or <unistd.h>")},
			live: []itembank.Question{mc(0, "Which header declares printf? or")},
			want: []itembank.DifferenceKind{itembank.DiffStem},
			wantText: []string{
				`package stem "Which header declares printf? <stdio.h> or <unistd.h>"`,
				`live stem "Which header declares printf? or"`,
			}},
		{name: "closest live stem is chosen",
			pkg: []itembank.Question{mc(1, "Which header declares printf? <stdio.h>")},
			live: []itembank.Question{
				mc(0, "Which call creates a pipe between processes?"),
				mc(0, "Which header declares printf?"),
			},
			appendMode: true,
			want:       []itembank.DifferenceKind{itembank.DiffStem},
			wantText:   []string{`live stem "Which header declares printf?"`}},
		{name: "duplicate stems match as a multiset",
			pkg:  []itembank.Question{q(1, itembank.KindSingle, "dup", abc, "a"), q(2, itembank.KindSingle, "dup", abc, "b")},
			live: []itembank.Question{q(0, itembank.KindSingle, "dup", abc, "b"), q(0, itembank.KindSingle, "dup", abc, "a")}},
		{name: "one duplicate stem missing live", pkg: []itembank.Question{q(1, itembank.KindSingle, "dup", abc, "a"), q(2, itembank.KindSingle, "dup", abc, "a")},
			live: []itembank.Question{q(0, itembank.KindSingle, "dup", abc, "a")}, want: []itembank.DifferenceKind{itembank.DiffMissing}, wantText: []string{"package question 2"}},
		{name: "duplicate stems with a wrong key on one", pkg: []itembank.Question{q(1, itembank.KindSingle, "dup", abc, "a"), q(2, itembank.KindSingle, "dup", abc, "b")},
			live: []itembank.Question{q(0, itembank.KindSingle, "dup", abc, "a"), q(0, itembank.KindSingle, "dup", abc, "c")},
			want: []itembank.DifferenceKind{itembank.DiffKey}, wantText: []string{"package question 2"}},
		{name: "matching question with the same stem: only a warning", pkg: []itembank.Question{{Number: 1, Kind: itembank.KindOther, Other: "matching", Stem: "match"}}, live: []itembank.Question{{Kind: itembank.KindOther, Other: "question type Matching", Stem: "match"}},
			wantWarnings: []string{"question 1 (matching): key/choices not verified"}},
		{name: "essay whose stem was damaged", pkg: []itembank.Question{{Number: 4, Kind: itembank.KindOther, Other: "short answer or essay", Stem: "Explain why `goto <label>` is discouraged in detail."}}, live: []itembank.Question{{Kind: itembank.KindOther, Other: "question type RichText", Stem: "Explain why `goto ` is discouraged in detail."}},
			want: []itembank.DifferenceKind{itembank.DiffStem}, wantText: []string{"goto <label>"}, wantWarnings: []string{"question 4 (short answer or essay): key/choices not verified"}},
		{name: "numeric question missing live", pkg: []itembank.Question{{Number: 2, Kind: itembank.KindOther, Other: "numeric", Stem: "How many bytes?"}}, live: nil,
			want: []itembank.DifferenceKind{itembank.DiffMissing}},
		{name: "numeric question came back as multiple choice", pkg: []itembank.Question{{Number: 2, Kind: itembank.KindOther, Other: "numeric", Stem: "How many bytes?"}}, live: []itembank.Question{q(0, itembank.KindSingle, "How many bytes?", abc, "a")},
			want: []itembank.DifferenceKind{itembank.DiffType}, wantWarnings: []string{"question 2 (numeric): key/choices not verified"}},
		{name: "live-only ordering question is fine when appending", pkg: []itembank.Question{mc(1, "one")}, live: []itembank.Question{mc(0, "one"), {Kind: itembank.KindOther, Other: "question type Ordering", Stem: "Order these"}}, appendMode: true},
		{name: "live-only ordering question is an extra otherwise", pkg: []itembank.Question{mc(1, "one")}, live: []itembank.Question{mc(0, "one"), {Kind: itembank.KindOther, Other: "question type Ordering", Stem: "Order these"}},
			want: []itembank.DifferenceKind{itembank.DiffExtra}},
		{name: "real superscript against real superscript", pkg: []itembank.Question{mc(1, itembank.NormalizePackageHTML("Compute 2<sup>10</sup> exactly"))}, live: []itembank.Question{mc(0, itembank.NormalizeHTML("Compute 2<SUP class=x>10</SUP> exactly"))}},
		{name: "real superscript against escaped text", pkg: []itembank.Question{mc(1, itembank.NormalizePackageHTML("Compute 2<sup>10</sup> exactly"))}, live: []itembank.Question{mc(0, itembank.NormalizeHTML("Compute 2&lt;sup&gt;10&lt;/sup&gt; exactly"))},
			want: []itembank.DifferenceKind{itembank.DiffStem}},
		{name: "real superscript against lost markup", pkg: []itembank.Question{mc(1, itembank.NormalizePackageHTML("Compute 2<sup>10</sup> exactly"))}, live: []itembank.Question{mc(0, itembank.NormalizeHTML("Compute 210 exactly"))},
			want: []itembank.DifferenceKind{itembank.DiffStem}, wantText: []string{"⟦sup⟧10⟦/sup⟧"}},
		{name: "essay against a live question whose key could not be read", pkg: []itembank.Question{{Number: 3, Kind: itembank.KindOther, Other: "short answer or essay", Stem: "Explain."}},
			live: []itembank.Question{{Kind: itembank.KindOther, Other: "true/false question without a readable answer", Unreadable: true, Stem: "Explain."}},
			want: []itembank.DifferenceKind{itembank.DiffType}, wantWarnings: []string{"question 3 (short answer or essay): key/choices not verified"}},
		{name: "append: an unreadable live question does not take the place of the good essay, either order", pkg: []itembank.Question{{Number: 3, Kind: itembank.KindOther, Other: "short answer or essay", Stem: "Explain."}},
			live: []itembank.Question{{Kind: itembank.KindOther, Other: "true/false question without a readable answer", Unreadable: true, Stem: "Explain."}, {Kind: itembank.KindOther, Other: "question type RichText", Stem: "Explain."}}, appendMode: true, wantWarnings: []string{"question 3 (short answer or essay): key/choices not verified"}},
		{name: "append: the good essay first, then the unreadable one", pkg: []itembank.Question{{Number: 3, Kind: itembank.KindOther, Other: "short answer or essay", Stem: "Explain."}},
			live: []itembank.Question{{Kind: itembank.KindOther, Other: "question type RichText", Stem: "Explain."}, {Kind: itembank.KindOther, Other: "true/false question without a readable answer", Unreadable: true, Stem: "Explain."}}, appendMode: true, wantWarnings: []string{"question 3 (short answer or essay): key/choices not verified"}},
		{name: "essay against a live question type that is unsupported: only a warning", pkg: []itembank.Question{{Number: 3, Kind: itembank.KindOther, Other: "short answer or essay", Stem: "Explain."}},
			live:         []itembank.Question{{Kind: itembank.KindOther, Other: "question type Ordering", Stem: "Explain."}},
			wantWarnings: []string{"question 3 (short answer or essay): key/choices not verified"}},
		{name: "extra live essay is still an extra", pkg: nil, live: []itembank.Question{{Kind: itembank.KindOther, Other: "question type RichText", Stem: "Essay"}},
			want: []itembank.DifferenceKind{itembank.DiffExtra}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			got, warnings := itembank.Compare(tt.pkg, tt.live, tt.appendMode)
			if !reflect.DeepEqual(warnings, tt.wantWarnings) {
				t.Errorf("Compare() warnings = %q, want %q", warnings, tt.wantWarnings)
			}
			kinds := make([]itembank.DifferenceKind, len(got))
			var text strings.Builder
			for i, d := range got {
				kinds[i] = d.Kind
				text.WriteString(d.String() + "\n")
			}
			if len(kinds) != len(tt.want) || (len(kinds) > 0 && !reflect.DeepEqual(kinds, tt.want)) {
				t.Fatalf("Compare() kinds = %v, want %v\n%s", kinds, tt.want, text.String())
			}
			for _, want := range tt.wantText {
				if !strings.Contains(text.String(), want) {
					t.Errorf("Compare() output missing %q:\n%s", want, text.String())
				}
			}
		})
	}
}

func TestVerifyResult_Err(t *testing.T) {
	t.Parallel()
	if err := (itembank.VerifyResult{PackageQuestions: 2, LiveQuestions: 2}).Err(); err != nil {
		t.Fatalf("Err() = %v, want nil for a matching bank", err)
	}
	result := itembank.VerifyResult{BankURL: "https://canvas.example.edu/courses/7/banks/9", PackageQuestions: 3, LiveQuestions: 2, Differences: []itembank.Difference{
		{Number: 2, Kind: itembank.DiffKey, Detail: "package marks [\"a\"] correct, live marks [\"b\"]"},
		{Number: 3, Kind: itembank.DiffMissing, Detail: "no live question matches"},
	}}
	err := result.Err()
	var verifyErr *itembank.VerifyError
	if !errors.As(err, &verifyErr) {
		t.Fatalf("Err() = %v, want a *VerifyError", err)
	}
	for _, want := range []string{"2 place(s)", "package: 3 questions, live: 2 questions", "/banks/9", "package question 2: answer key differs", "package question 3: missing from Canvas"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("Error() = %q, missing %q", err.Error(), want)
		}
	}
}

func TestDifference_String(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct {
		d    itembank.Difference
		want string
	}{
		{itembank.Difference{Number: 4, Kind: itembank.DiffStem, Detail: "x"}, "package question 4: stem differs: x"},
		{itembank.Difference{Kind: itembank.DiffExtra, Detail: "y"}, "live-only question: only in Canvas: y"},
	} {
		if got := tt.d.String(); got != tt.want {
			t.Errorf("String() = %q, want %q", got, tt.want)
		}
	}
}
