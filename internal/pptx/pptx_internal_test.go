// Whitebox package: ensureNormAutofit, splitBullets, countMathRows, and resetLastView are
// unexported.
package pptx

import (
	"reflect"
	"strings"
	"testing"
)

func TestCountMathRows_Table(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		text string
		want int
	}{
		{name: "no math at all", text: "plain bullet text", want: 1},
		{name: "inline math with no multi-row environment", text: `\(x_1+x_2\)`, want: 1},
		{
			// Observed in practice: the model routinely puts a matrix inside "\(...\)" inline
			// delimiters, not just "\[...\]" display math — a 2x4 matrix (one "\\" row separator)
			// still renders as 2 stacked rows regardless of which delimiter wraps it.
			name: "bmatrix inside inline math delimiters",
			text: `\(B=\begin{bmatrix}0&0&-2&1\\3&1&-1&0\end{bmatrix}\)`,
			want: 2,
		},
		{
			name: "4-row bmatrix",
			text: `\(B^T=\begin{bmatrix}0&3\\0&1\\-2&-1\\1&0\end{bmatrix}\)`,
			want: 4,
		},
		{
			name: "3-equation aligned system",
			text: `\(\begin{aligned}3x_1-2x_2+2x_3&=2\\0x_1+2x_2+x_3&=-1\\x_1+0x_2-x_3&=0\end{aligned}\)`,
			want: 3,
		},
		{
			name: "the taller of two multi-row environments in the same bullet wins",
			text: `\(A=\begin{bmatrix}1&0\\0&1\end{bmatrix}\), \(B=\begin{bmatrix}1\\2\\3\end{bmatrix}\)`,
			want: 3,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			if got := countMathRows(tt.text); got != tt.want {
				t.Fatalf("got %d, want %d", got, tt.want)
			}
		})
	}
}

func TestSplitBullets_Table(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		content string
		want    []bulletLine
	}{
		{
			name:    "top-level bullets only",
			content: "First\nSecond",
			want:    []bulletLine{{text: "First", level: 0}, {text: "Second", level: 0}},
		},
		{
			name:    "two-space indent is a level-1 sub-bullet",
			content: "Top\n  Sub",
			want:    []bulletLine{{text: "Top", level: 0}, {text: "Sub", level: 1}},
		},
		{
			name:    "deeper indent still collapses to level 1 (only one sub-level supported)",
			content: "Top\n      Sub",
			want:    []bulletLine{{text: "Top", level: 0}, {text: "Sub", level: 1}},
		},
		{
			name:    "single leading space is not enough to count as a sub-bullet",
			content: "Top\n Not sub",
			want:    []bulletLine{{text: "Top", level: 0}, {text: "Not sub", level: 0}},
		},
		{
			name:    "blank lines are skipped",
			content: "First\n\n\nSecond",
			want:    []bulletLine{{text: "First", level: 0}, {text: "Second", level: 0}},
		},
		{
			name:    "numbered items carry their number and lose the prefix",
			content: "1. first\n2) second\n  3. sub",
			want:    []bulletLine{{text: "first", level: 0, numbered: true, num: 1}, {text: "second", level: 0, numbered: true, num: 2}, {text: "sub", level: 1, numbered: true, num: 3}},
		},
		{
			name:    "a zero-numbered item stays numbered",
			content: "0. zeroth",
			want:    []bulletLine{{text: "zeroth", level: 0, numbered: true, num: 0}},
		},
		{
			name:    "a number without a following space is plain text",
			content: "3.14 is pi",
			want:    []bulletLine{{text: "3.14 is pi", level: 0}},
		},
		{
			name:    "empty content",
			content: "",
			want:    []bulletLine{},
		},
		{
			// Regression: strings.Split on "\n" alone leaves a trailing "\r" dangling on every
			// line of CRLF content; TrimRight must strip it too, or it leaks into bullet text
			// (and a blank CRLF line, "\r" alone, would wrongly not count as blank).
			name:    "CRLF line endings don't leak a trailing \\r into bullet text",
			content: "Top\r\n  Sub\r\n\r\nSecond\r\n",
			want:    []bulletLine{{text: "Top", level: 0}, {text: "Sub", level: 1}, {text: "Second", level: 0}},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			got := splitBullets(tt.content)
			if !reflect.DeepEqual(got, tt.want) {
				t.Fatalf("got %+v, want %+v", got, tt.want)
			}
		})
	}
}

func TestResetLastView_Table(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name  string
		parts map[string][]byte
		want  string // expected ppt/viewProps.xml content, or "" if unchanged/absent
	}{
		{
			name:  "sldMasterView is reset to sldView",
			parts: map[string][]byte{"ppt/viewProps.xml": []byte(`<p:viewPr lastView="sldMasterView"><p:normalViewPr/></p:viewPr>`)},
			want:  `<p:viewPr lastView="sldView"><p:normalViewPr/></p:viewPr>`,
		},
		{
			name:  "sldView is left unchanged",
			parts: map[string][]byte{"ppt/viewProps.xml": []byte(`<p:viewPr lastView="sldView"><p:normalViewPr/></p:viewPr>`)},
			want:  `<p:viewPr lastView="sldView"><p:normalViewPr/></p:viewPr>`,
		},
		{
			name:  "no lastView attribute at all is left unchanged",
			parts: map[string][]byte{"ppt/viewProps.xml": []byte(`<p:viewPr><p:normalViewPr/></p:viewPr>`)},
			want:  `<p:viewPr><p:normalViewPr/></p:viewPr>`,
		},
		{
			name:  "no viewProps.xml part at all is a no-op",
			parts: map[string][]byte{"ppt/presentation.xml": []byte(`<p:presentation/>`)},
			want:  "",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			resetLastView(tt.parts)
			got := string(tt.parts["ppt/viewProps.xml"])
			if tt.want == "" {
				if _, ok := tt.parts["ppt/viewProps.xml"]; ok {
					t.Fatalf("expected no ppt/viewProps.xml part, got %q", got)
				}
				return
			}
			if got != tt.want {
				t.Fatalf("got %q, want %q", got, tt.want)
			}
		})
	}
}

func TestEnsureNormAutofit_Table(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name  string
		block string
		scale *autofitScale
		want  string
	}{
		{
			name:  "self-closing empty bodyPr gets normAutofit inserted",
			block: `<p:sp><p:txBody><a:bodyPr/><a:lstStyle/></p:txBody></p:sp>`,
			want:  `<p:sp><p:txBody><a:bodyPr><a:normAutofit/></a:bodyPr><a:lstStyle/></p:txBody></p:sp>`,
		},
		{
			name:  "self-closing bodyPr with attributes keeps them",
			block: `<p:sp><p:txBody><a:bodyPr anchor="ctr" wrap="square"/><a:lstStyle/></p:txBody></p:sp>`,
			want:  `<p:sp><p:txBody><a:bodyPr anchor="ctr" wrap="square"><a:normAutofit/></a:bodyPr><a:lstStyle/></p:txBody></p:sp>`,
		},
		{
			// CT_TextBodyProperties's schema requires prstTxWarp, when present, to precede the
			// autofit choice — normAutofit must be inserted after it, not as bodyPr's first child.
			name:  "open/close bodyPr with a prstTxWarp child keeps prstTxWarp before the inserted normAutofit",
			block: `<p:sp><p:txBody><a:bodyPr anchor="ctr"><a:prstTxWarp prst="textNoShape"/></a:bodyPr><a:lstStyle/></p:txBody></p:sp>`,
			want:  `<p:sp><p:txBody><a:bodyPr anchor="ctr"><a:prstTxWarp prst="textNoShape"/><a:normAutofit/></a:bodyPr><a:lstStyle/></p:txBody></p:sp>`,
		},
		{
			name:  "open/close bodyPr with a prstTxWarp that has children keeps it intact before normAutofit",
			block: `<p:sp><p:txBody><a:bodyPr><a:prstTxWarp prst="textArchUp"><a:avLst><a:gd name="adj" fmla="val 5400000"/></a:avLst></a:prstTxWarp></a:bodyPr><a:lstStyle/></p:txBody></p:sp>`,
			want:  `<p:sp><p:txBody><a:bodyPr><a:prstTxWarp prst="textArchUp"><a:avLst><a:gd name="adj" fmla="val 5400000"/></a:avLst></a:prstTxWarp><a:normAutofit/></a:bodyPr><a:lstStyle/></p:txBody></p:sp>`,
		},
		{
			name:  "bodyPr already declaring bare normAutofit is left untouched when scale is nil",
			block: `<p:sp><p:txBody><a:bodyPr><a:normAutofit/></a:bodyPr><a:lstStyle/></p:txBody></p:sp>`,
			want:  `<p:sp><p:txBody><a:bodyPr><a:normAutofit/></a:bodyPr><a:lstStyle/></p:txBody></p:sp>`,
		},
		{
			// Regression: duplicateContentSlides builds each slide from the previous slide's own
			// already-rendered bytes, so this shape's bodyPr routinely already has a *different*
			// slide's own computed normAutofit on it by the time this slide's turn comes — that
			// must be replaced with this slide's value, not left alone the way a genuine
			// noAutofit/spAutoFit author choice below correctly is.
			name:  "bodyPr already declaring a scaled normAutofit is replaced with a new scale",
			block: `<p:sp><p:txBody><a:bodyPr><a:normAutofit fontScale="67604" lnSpcReduction="16197"/></a:bodyPr><a:lstStyle/></p:txBody></p:sp>`,
			scale: &autofitScale{fontScale: 48656, lnSpcReduction: 25671},
			want:  `<p:sp><p:txBody><a:bodyPr><a:normAutofit fontScale="48656" lnSpcReduction="25671"/></a:bodyPr><a:lstStyle/></p:txBody></p:sp>`,
		},
		{
			name:  "bodyPr already declaring a bare normAutofit is replaced when a scale is now available",
			block: `<p:sp><p:txBody><a:bodyPr><a:normAutofit/></a:bodyPr><a:lstStyle/></p:txBody></p:sp>`,
			scale: &autofitScale{fontScale: 48656, lnSpcReduction: 25671},
			want:  `<p:sp><p:txBody><a:bodyPr><a:normAutofit fontScale="48656" lnSpcReduction="25671"/></a:bodyPr><a:lstStyle/></p:txBody></p:sp>`,
		},
		{
			name:  "bodyPr already declaring noAutofit is left untouched even when a scale is available",
			block: `<p:sp><p:txBody><a:bodyPr><a:noAutofit/></a:bodyPr><a:lstStyle/></p:txBody></p:sp>`,
			scale: &autofitScale{fontScale: 48656, lnSpcReduction: 25671},
			want:  `<p:sp><p:txBody><a:bodyPr><a:noAutofit/></a:bodyPr><a:lstStyle/></p:txBody></p:sp>`,
		},
		{
			name:  "bodyPr already declaring spAutoFit is left untouched",
			block: `<p:sp><p:txBody><a:bodyPr><a:spAutoFit/></a:bodyPr><a:lstStyle/></p:txBody></p:sp>`,
			want:  `<p:sp><p:txBody><a:bodyPr><a:spAutoFit/></a:bodyPr><a:lstStyle/></p:txBody></p:sp>`,
		},
		{
			name:  "no bodyPr at all is left untouched",
			block: `<p:sp><p:txBody><a:lstStyle/></p:txBody></p:sp>`,
			want:  `<p:sp><p:txBody><a:lstStyle/></p:txBody></p:sp>`,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			if got := string(ensureNormAutofit([]byte(tt.block), tt.scale)); got != tt.want {
				t.Fatalf("got %q, want %q", got, tt.want)
			}
		})
	}
}

func TestSplitBoldSegments_Table(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		in   string
		want []boldSegment
	}{
		{name: "plain", in: "hello", want: []boldSegment{{text: "hello"}}},
		{name: "star bold", in: "a **b** c", want: []boldSegment{{text: "a "}, {text: "b", bold: true}, {text: " c"}}},
		{name: "underscore bold at start", in: "__Bold__ rest", want: []boldSegment{{text: "Bold", bold: true}, {text: " rest"}}},
		{
			name: "bold spanning inline code",
			in:   "**`Option`/`Result`:** text",
			want: []boldSegment{{text: "`Option`/`Result`:", bold: true}, {text: " text"}},
		},
		{name: "markers inside code are literal", in: "`**x**` and `__y__`", want: []boldSegment{{text: "`**x**` and `__y__`"}}},
		{name: "intraword underscores are not bold", in: "call my__init__x now", want: []boldSegment{{text: "call my__init__x now"}}},
		{name: "unmatched opener stays literal", in: "a **b", want: []boldSegment{{text: "a **b"}}},
		{name: "empty pair is not bold", in: "a **** b", want: []boldSegment{{text: "a **** b"}}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			if got := splitBoldSegments(tt.in); !reflect.DeepEqual(got, tt.want) {
				t.Fatalf("got %+v, want %+v", got, tt.want)
			}
		})
	}
}

func TestRunsXML_Table(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name     string
		in       string
		wantAll  []string
		wantNone []string
	}{
		{
			name:     "bold wrapping code spans",
			in:       "**`Option`/`Result`:** text",
			wantAll:  []string{`<a:rPr lang="en-US" b="1" dirty="0"><a:latin typeface="Consolas"/>`, "<a:t>Option</a:t>", "<a:t>:</a:t>", "<a:t> text</a:t>"},
			wantNone: []string{"**", "`"},
		},
		{name: "leading underscore bold", in: "__Note__: be careful", wantAll: []string{`b="1"`, "<a:t>Note</a:t>"}, wantNone: []string{"__"}},
		{name: "bold with math inside", in: `**\(n\)-tuple**`, wantAll: []string{"<a:t>-tuple</a:t>"}, wantNone: []string{"**"}},
		{name: "title-style inline code", in: "The `malloc` call", wantAll: []string{"<a:t>malloc</a:t>"}, wantNone: []string{"`"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			got := runsXML(tt.in, &mathWarnings{})
			for _, w := range tt.wantAll {
				if !strings.Contains(got, w) {
					t.Errorf("missing %q in %s", w, got)
				}
			}
			for _, w := range tt.wantNone {
				if strings.Contains(got, w) {
					t.Errorf("unexpected %q in %s", w, got)
				}
			}
		})
	}
}

func TestLayoutCodeSlide_Table(t *testing.T) {
	t.Parallel()

	long := strings.Repeat("x", 120)
	tests := []struct {
		name        string
		bullets     []bulletLine
		code        string
		wantMinFont int
		wantMaxFont int
		wantErr     bool
	}{
		{name: "short snippet gets the max font", code: "int x;", wantMinFont: 20, wantMaxFont: 20},
		{name: "wide line wraps rather than overflowing", code: long, wantMinFont: 10, wantMaxFont: 20},
		{name: "many lines shrink font to fit height", code: strings.Repeat("a\n", 29) + "a", wantMinFont: 10, wantMaxFont: 14},
		{name: "tight spacing rescues a block that just overflows at 10pt", code: strings.Repeat("a\n", 32) + "a", wantMinFont: 10, wantMaxFont: 10},
		{name: "code that cannot fit at all is an error", code: strings.Repeat("a\n", 80) + "a", wantErr: true},
		{name: "bullets share the area", bullets: []bulletLine{{text: "one"}, {text: "two"}}, code: "a\nb\nc", wantMinFont: 14, wantMaxFont: 20},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			geom := defaultBodyGeometry
			l, err := layoutCodeSlide(tt.bullets, tt.code, geom)
			if (err != nil) != tt.wantErr {
				t.Fatalf("err=%v wantErr=%v", err, tt.wantErr)
			}
			if tt.wantErr {
				return
			}
			if l.fontPt < tt.wantMinFont || l.fontPt > tt.wantMaxFont {
				t.Errorf("fontPt=%d, want within [%d,%d]", l.fontPt, tt.wantMinFont, tt.wantMaxFont)
			}
			if l.codeH <= 0 || l.codeY < geom.offYEMU {
				t.Errorf("bad code box: %+v", l)
			}
			if len(tt.bullets) > 0 {
				if l.bulletsH <= 0 || l.bulletsH+l.codeH+codeBoxGapEMU > geom.heightEMU {
					t.Errorf("bullets (%d) and code (%d) don't fit in %d", l.bulletsH, l.codeH, geom.heightEMU)
				}
			}
		})
	}
}

func TestSetPlaceholderXfrm_Table(t *testing.T) {
	t.Parallel()

	const frame = `<p:sld><p:spTree><p:sp><p:nvSpPr><p:nvPr><p:ph type="body"/></p:nvPr></p:nvSpPr>%s<p:txBody/></p:sp></p:spTree></p:sld>`
	const want = `<a:xfrm><a:off x="1" y="2"/><a:ext cx="3" cy="4"/></a:xfrm>`
	tests := []struct {
		name  string
		spPr  string
		wantS string
	}{
		{name: "empty self-closing spPr", spPr: `<p:spPr/>`, wantS: `<p:spPr>` + want + `</p:spPr>`},
		{name: "spPr with existing xfrm", spPr: `<p:spPr><a:xfrm><a:off x="9" y="9"/><a:ext cx="9" cy="9"/></a:xfrm></p:spPr>`, wantS: `<p:spPr>` + want + `</p:spPr>`},
		{name: "spPr with attributes, self-closing", spPr: `<p:spPr bwMode="auto"/>`, wantS: `<p:spPr bwMode="auto">` + want + `</p:spPr>`},
		{name: "spPr with attributes and content", spPr: `<p:spPr bwMode="auto"><a:prstGeom prst="rect"/></p:spPr>`, wantS: `<p:spPr bwMode="auto">` + want + `<a:prstGeom prst="rect"/></p:spPr>`},
		{name: "self-closing xfrm is replaced, not duplicated", spPr: `<p:spPr><a:xfrm/></p:spPr>`, wantS: `<p:spPr>` + want + `</p:spPr>`},
		{name: "spPr without xfrm", spPr: `<p:spPr><a:prstGeom prst="rect"/></p:spPr>`, wantS: `<p:spPr>` + want + `<a:prstGeom prst="rect"/></p:spPr>`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			got, err := setPlaceholderXfrm([]byte(strings.Replace(frame, "%s", tt.spPr, 1)), "body", 1, 2, 3, 4)
			if err != nil {
				t.Fatal(err)
			}
			if !strings.Contains(string(got), tt.wantS) {
				t.Fatalf("got %s, want it to contain %s", got, tt.wantS)
			}
		})
	}
}

func TestStripInvalidXML_Table(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		in   string
		want string
	}{
		{name: "plain text untouched", in: "hello\tworld\r\n", want: "hello\tworld\r\n"},
		{name: "form feed and ANSI escape char dropped", in: "a\x0cb\x1b[0mc", want: "ab[0mc"},
		{name: "NUL and FFFE FFFF dropped", in: "a\x00b\ufffec\uffff", want: "abc"},
		{name: "invalid UTF-8 byte dropped", in: "a\xffb", want: "ab"},
		{name: "non-BMP and CJK kept", in: "\U0001F600 \u4e2d", want: "\U0001F600 \u4e2d"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			if got := stripInvalidXML(tt.in); got != tt.want {
				t.Errorf("stripInvalidXML(%q) = %q, want %q", tt.in, got, tt.want)
			}
		})
	}
}

func TestVisualLines_Table(t *testing.T) {
	t.Parallel()

	// innerWPt/(0.6*fs) = 10 columns per row.
	const fs, innerW = 10.0, 60.0
	tests := []struct {
		name  string
		lines []string
		want  int
	}{
		{name: "short lines one row each", lines: []string{"abc", ""}, want: 2},
		{name: "ASCII exactly one row", lines: []string{"0123456789"}, want: 1},
		{name: "ASCII wraps to two rows", lines: []string{"01234567890"}, want: 2},
		{name: "six wide runes are 12 columns so two rows", lines: []string{"\u4e2d\u6587\u4e2d\u6587\u4e2d\u6587"}, want: 2},
		{name: "five wide runes are 10 columns so one row", lines: []string{"\u4e2d\u6587\u4e2d\u6587\u4e2d"}, want: 1},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			if got := visualLines(tt.lines, innerW, fs); got != tt.want {
				t.Errorf("visualLines = %d, want %d", got, tt.want)
			}
		})
	}
}
