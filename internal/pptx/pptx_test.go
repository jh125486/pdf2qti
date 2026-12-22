package pptx_test

import (
	"archive/zip"
	"bytes"
	"encoding/xml"
	"errors"
	"fmt"
	"image"
	"image/color"
	"image/png"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"testing"

	"github.com/jh125486/pdf2qti/internal/distill"
	"github.com/jh125486/pdf2qti/internal/pptx"
)

func sampleContext() *distill.DistilledContext {
	return &distill.DistilledContext{
		SourceID:         "src01",
		Book:             "Systems Programming",
		ModuleName:       "Module 3",
		MaterialOverview: "Read chapter",
		Agenda:           []string{"Topic A", "Topic B", "Topic C"},
		Slides: []distill.Slide{
			{Title: "Topic A", Content: "Point 1\nPoint 2", Tag: "ch1"},
			{Title: "Topic B", Content: "Point 1", Tag: "ch1"},
			{Title: "Topic C", Content: "Point 1\nPoint 2\nPoint 3", Tag: "summary"},
		},
	}
}

// baseTemplateEntries returns a minimal but structurally valid pptx: 3 named slide layouts
// (Title/Agenda/Content) and one demo slide each for Title/Agenda/Content, wired up via _rels,
// presentation.xml, and presentation.xml.rels. The title slide is deliberately named slide0.xml
// (not slide3.xml) so it doesn't shift the slide-numbering tests below, which assume content
// duplication starts at slide3/slide4 as it did before the title slide existed.
func baseTemplateEntries() map[string][]byte {
	return map[string][]byte{
		"[Content_Types].xml": []byte(`<?xml version="1.0"?><Types xmlns="http://schemas.openxmlformats.org/package/2006/content-types"></Types>`),
		"ppt/presentation.xml": []byte(`<?xml version="1.0"?><p:presentation xmlns:p="http://schemas.openxmlformats.org/presentationml/2006/main" xmlns:r="http://schemas.openxmlformats.org/officeDocument/2006/relationships">` +
			`<p:sldIdLst><p:sldId id="255" r:id="rId1"/><p:sldId id="256" r:id="rId2"/><p:sldId id="257" r:id="rId3"/></p:sldIdLst></p:presentation>`),
		"ppt/_rels/presentation.xml.rels": []byte(`<?xml version="1.0"?><Relationships xmlns="http://schemas.openxmlformats.org/package/2006/relationships">` +
			`<Relationship Id="rId1" Type="http://schemas.openxmlformats.org/officeDocument/2006/relationships/slide" Target="slides/slide0.xml"/>` +
			`<Relationship Id="rId2" Type="http://schemas.openxmlformats.org/officeDocument/2006/relationships/slide" Target="slides/slide1.xml"/>` +
			`<Relationship Id="rId3" Type="http://schemas.openxmlformats.org/officeDocument/2006/relationships/slide" Target="slides/slide2.xml"/></Relationships>`),
		"ppt/slideLayouts/slideLayout1.xml": []byte(`<?xml version="1.0"?><p:sldLayout xmlns:p="http://schemas.openxmlformats.org/presentationml/2006/main"><p:cSld name="Title"/></p:sldLayout>`),
		"ppt/slideLayouts/slideLayout2.xml": []byte(`<?xml version="1.0"?><p:sldLayout xmlns:p="http://schemas.openxmlformats.org/presentationml/2006/main"><p:cSld name="Agenda"/></p:sldLayout>`),
		"ppt/slideLayouts/slideLayout3.xml": []byte(`<?xml version="1.0"?><p:sldLayout xmlns:p="http://schemas.openxmlformats.org/presentationml/2006/main"><p:cSld name="Content"/></p:sldLayout>`),
		"ppt/slides/slide0.xml":             []byte(demoSlideXML("Module Title")),
		"ppt/slides/_rels/slide0.xml.rels": []byte(`<?xml version="1.0"?><Relationships xmlns="http://schemas.openxmlformats.org/package/2006/relationships">` +
			`<Relationship Id="rId1" Type="http://schemas.openxmlformats.org/officeDocument/2006/relationships/slideLayout" Target="../slideLayouts/slideLayout1.xml"/></Relationships>`),
		"ppt/slides/slide1.xml": []byte(demoSlideXML("Agenda")),
		"ppt/slides/_rels/slide1.xml.rels": []byte(`<?xml version="1.0"?><Relationships xmlns="http://schemas.openxmlformats.org/package/2006/relationships">` +
			`<Relationship Id="rId1" Type="http://schemas.openxmlformats.org/officeDocument/2006/relationships/slideLayout" Target="../slideLayouts/slideLayout2.xml"/></Relationships>`),
		"ppt/slides/slide2.xml": []byte(demoSlideXML("Slide Title")),
		"ppt/slides/_rels/slide2.xml.rels": []byte(`<?xml version="1.0"?><Relationships xmlns="http://schemas.openxmlformats.org/package/2006/relationships">` +
			`<Relationship Id="rId1" Type="http://schemas.openxmlformats.org/officeDocument/2006/relationships/slideLayout" Target="../slideLayouts/slideLayout3.xml"/></Relationships>`),
	}
}

func demoSlideXML(titleText string) string {
	return `<?xml version="1.0"?><p:sld xmlns:a="http://schemas.openxmlformats.org/drawingml/2006/main" xmlns:r="http://schemas.openxmlformats.org/officeDocument/2006/relationships" xmlns:p="http://schemas.openxmlformats.org/presentationml/2006/main"><p:cSld><p:spTree>` +
		`<p:sp><p:nvSpPr><p:nvPr><p:ph type="title"/></p:nvPr></p:nvSpPr><p:txBody><a:bodyPr/><a:lstStyle/><a:p><a:r><a:rPr lang="en-US"/><a:t>` + titleText + `</a:t></a:r></a:p></p:txBody></p:sp>` +
		`<p:sp><p:nvSpPr><p:nvPr><p:ph type="body" idx="11"/></p:nvPr></p:nvSpPr><p:txBody><a:bodyPr/><a:lstStyle/><a:p><a:endParaRPr lang="en-US"/></a:p></p:txBody></p:sp>` +
		`</p:spTree></p:cSld></p:sld>`
}

func diagramTemplateEntries() map[string][]byte {
	e := baseTemplateEntries()
	e["ppt/presentation.xml"] = []byte(`<?xml version="1.0"?><p:presentation xmlns:p="http://schemas.openxmlformats.org/presentationml/2006/main" xmlns:r="http://schemas.openxmlformats.org/officeDocument/2006/relationships"><p:sldIdLst><p:sldId id="255" r:id="rId1"/><p:sldId id="256" r:id="rId2"/><p:sldId id="257" r:id="rId3"/><p:sldId id="258" r:id="rId4"/></p:sldIdLst></p:presentation>`)
	e["ppt/_rels/presentation.xml.rels"] = []byte(`<?xml version="1.0"?><Relationships xmlns="http://schemas.openxmlformats.org/package/2006/relationships"><Relationship Id="rId1" Type="http://schemas.openxmlformats.org/officeDocument/2006/relationships/slide" Target="slides/slide0.xml"/><Relationship Id="rId2" Type="http://schemas.openxmlformats.org/officeDocument/2006/relationships/slide" Target="slides/slide1.xml"/><Relationship Id="rId3" Type="http://schemas.openxmlformats.org/officeDocument/2006/relationships/slide" Target="slides/slide2.xml"/><Relationship Id="rId4" Type="http://schemas.openxmlformats.org/officeDocument/2006/relationships/slide" Target="slides/slide9.xml"/></Relationships>`)
	e["ppt/slideLayouts/slideLayout4.xml"] = []byte(`<?xml version="1.0"?><p:sldLayout xmlns:a="http://schemas.openxmlformats.org/drawingml/2006/main" xmlns:p="http://schemas.openxmlformats.org/presentationml/2006/main"><p:cSld name="Diagram"><p:spTree><p:sp><p:spPr><a:xfrm><a:off x="100" y="200"/><a:ext cx="300" cy="400"/></a:xfrm></p:spPr><p:nvSpPr><p:nvPr><p:ph idx="10" type="pic"/></p:nvPr></p:nvSpPr></p:sp></p:spTree></p:cSld></p:sldLayout>`)
	e["ppt/slides/slide9.xml"] = []byte(diagramSlideXML())
	e["ppt/slides/_rels/slide9.xml.rels"] = []byte(`<?xml version="1.0"?><Relationships xmlns="http://schemas.openxmlformats.org/package/2006/relationships"><Relationship Id="rId1" Type="http://schemas.openxmlformats.org/officeDocument/2006/relationships/slideLayout" Target="../slideLayouts/slideLayout4.xml"/></Relationships>`)
	return e
}

func diagramSlideXML() string {
	return `<?xml version="1.0"?><p:sld xmlns:a="http://schemas.openxmlformats.org/drawingml/2006/main" xmlns:r="http://schemas.openxmlformats.org/officeDocument/2006/relationships" xmlns:p="http://schemas.openxmlformats.org/presentationml/2006/main"><p:cSld><p:spTree>` +
		`<p:sp><p:nvSpPr><p:nvPr><p:ph type="title"/></p:nvPr></p:nvSpPr><p:txBody><a:bodyPr/><a:lstStyle/><a:p/></p:txBody></p:sp>` +
		`<p:sp><p:nvSpPr><p:nvPr><p:ph type="body"/></p:nvPr></p:nvSpPr><p:txBody><a:bodyPr/><a:lstStyle/><a:p/></p:txBody></p:sp>` +
		`<p:sp><p:nvSpPr><p:cNvPr id="9" name="Picture Placeholder"/><p:nvPr><p:ph idx="10" type="pic"/></p:nvPr></p:nvSpPr><p:spPr/></p:sp>` +
		`</p:spTree></p:cSld></p:sld>`
}

// diagramSlideXMLNoPicPlaceholder is diagramSlideXML with its picture-placeholder shape omitted,
// simulating a Diagram-layout slide the template author never gave one.
func diagramSlideXMLNoPicPlaceholder() string {
	return `<?xml version="1.0"?><p:sld xmlns:a="http://schemas.openxmlformats.org/drawingml/2006/main" xmlns:r="http://schemas.openxmlformats.org/officeDocument/2006/relationships" xmlns:p="http://schemas.openxmlformats.org/presentationml/2006/main"><p:cSld><p:spTree>` +
		`<p:sp><p:nvSpPr><p:nvPr><p:ph type="title"/></p:nvPr></p:nvSpPr><p:txBody><a:bodyPr/><a:lstStyle/><a:p/></p:txBody></p:sp>` +
		`<p:sp><p:nvSpPr><p:nvPr><p:ph type="body"/></p:nvPr></p:nvSpPr><p:txBody><a:bodyPr/><a:lstStyle/><a:p/></p:txBody></p:sp>` +
		`</p:spTree></p:cSld></p:sld>`
}

// diagramTemplateEntriesWithDuplicateDiagramLayout extends diagramTemplateEntries with a second
// slide (slide20.xml) using the same Diagram layout as slide9.xml, wired into presentation.xml,
// its rels, and its own layout relationship — simulating a template that ships two example slides
// on one layout.
func diagramTemplateEntriesWithDuplicateDiagramLayout() map[string][]byte {
	e := diagramTemplateEntries()
	e["ppt/presentation.xml"] = []byte(`<?xml version="1.0"?><p:presentation xmlns:p="http://schemas.openxmlformats.org/presentationml/2006/main" xmlns:r="http://schemas.openxmlformats.org/officeDocument/2006/relationships"><p:sldIdLst><p:sldId id="255" r:id="rId1"/><p:sldId id="256" r:id="rId2"/><p:sldId id="257" r:id="rId3"/><p:sldId id="258" r:id="rId4"/><p:sldId id="259" r:id="rId5"/></p:sldIdLst></p:presentation>`)
	e["ppt/_rels/presentation.xml.rels"] = []byte(`<?xml version="1.0"?><Relationships xmlns="http://schemas.openxmlformats.org/package/2006/relationships"><Relationship Id="rId1" Type="http://schemas.openxmlformats.org/officeDocument/2006/relationships/slide" Target="slides/slide0.xml"/><Relationship Id="rId2" Type="http://schemas.openxmlformats.org/officeDocument/2006/relationships/slide" Target="slides/slide1.xml"/><Relationship Id="rId3" Type="http://schemas.openxmlformats.org/officeDocument/2006/relationships/slide" Target="slides/slide2.xml"/><Relationship Id="rId4" Type="http://schemas.openxmlformats.org/officeDocument/2006/relationships/slide" Target="slides/slide9.xml"/><Relationship Id="rId5" Type="http://schemas.openxmlformats.org/officeDocument/2006/relationships/slide" Target="slides/slide20.xml"/></Relationships>`)
	e["ppt/slides/slide20.xml"] = []byte(diagramSlideXML())
	e["ppt/slides/_rels/slide20.xml.rels"] = []byte(`<?xml version="1.0"?><Relationships xmlns="http://schemas.openxmlformats.org/package/2006/relationships"><Relationship Id="rId1" Type="http://schemas.openxmlformats.org/officeDocument/2006/relationships/slideLayout" Target="../slideLayouts/slideLayout4.xml"/></Relationships>`)
	return e
}

// diagramTemplateEntriesWithReversedSldIDAttrOrder is diagramTemplateEntries with every
// <p:sldId> element's attributes reversed (r:id before id) — real PowerPoint-authored XML doesn't
// guarantee id comes first, unlike every other fixture in this file.
func diagramTemplateEntriesWithReversedSldIDAttrOrder() map[string][]byte {
	e := diagramTemplateEntries()
	e["ppt/presentation.xml"] = []byte(`<?xml version="1.0"?><p:presentation xmlns:p="http://schemas.openxmlformats.org/presentationml/2006/main" xmlns:r="http://schemas.openxmlformats.org/officeDocument/2006/relationships"><p:sldIdLst><p:sldId r:id="rId1" id="255"/><p:sldId r:id="rId2" id="256"/><p:sldId r:id="rId3" id="257"/><p:sldId r:id="rId4" id="258"/></p:sldIdLst></p:presentation>`)
	return e
}

// diagramTemplateEntriesWithReversedOverrideAttrOrder is diagramTemplateEntries with the Content
// prototype (slide2.xml) given an explicit [Content_Types].xml Override whose ContentType
// attribute comes before PartName — real PowerPoint-authored XML doesn't guarantee PartName comes
// first, unlike every other fixture in this file.
func diagramTemplateEntriesWithReversedOverrideAttrOrder() map[string][]byte {
	e := diagramTemplateEntries()
	e["[Content_Types].xml"] = []byte(`<?xml version="1.0"?><Types xmlns="http://schemas.openxmlformats.org/package/2006/content-types">` +
		`<Override ContentType="application/vnd.openxmlformats-officedocument.presentationml.slide+xml" PartName="/ppt/slides/slide2.xml"/>` +
		`</Types>`)
	return e
}

// stubMmdc puts an executable named "mmdc" on a fresh PATH-only directory and points PATH at it,
// mirroring math_test.go's stubPandoc for the same external-tool-stubbing purpose. script is a
// full shell script body — e.g. one that inspects "$@" for its own "-o" argument to know where
// mmdc would have written a PNG. An empty script leaves the directory empty, simulating mmdc being
// unavailable at all. Not usable from a t.Parallel() test: mutates PATH via t.Setenv.
func stubMmdc(t *testing.T, script string) {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("stubMmdc writes a POSIX #!/bin/sh script named \"mmdc\": exec.LookPath only resolves it via a PATHEXT extension (.exe/.cmd/.bat) on Windows, which this bare-name file doesn't have")
	}
	dir := t.TempDir()
	if script != "" {
		if err := os.WriteFile(filepath.Join(dir, "mmdc"), []byte(script), 0o700); err != nil { //nolint:gosec // test-local executable stub
			t.Fatal(err)
		}
	}
	t.Setenv("PATH", dir)
}

// writePNGFixture encodes a trivial 1x1 PNG to path, for a stubbed "mmdc" script to `cp` into
// place as its fake rendered output — a real PNG is required since fillDiagramSlide decodes it
// (pngDimensions) to size the picture.
func writePNGFixture(t *testing.T, path string) {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, 1, 1))
	img.Set(0, 0, color.RGBA{R: 255, A: 255})
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, buf.Bytes(), 0o600); err != nil {
		t.Fatal(err)
	}
}

// mmdcCopyFixtureScript is a stubMmdc script that copies fixturePath to whatever "-o" path it's
// invoked with, simulating a successful mmdc render deterministically (no real Mermaid rendering
// involved) — for tests that need a render to succeed, not fail.
func mmdcCopyFixtureScript(fixturePath string) string {
	// /bin/cp by absolute path, not "cp": stubMmdc points PATH at nothing but this script's own
	// directory, so a bare "cp" wouldn't resolve inside the script's own subshell.
	return fmt.Sprintf(`#!/bin/sh
out=""
while [ $# -gt 0 ]; do
  case "$1" in
    -o) out="$2"; shift 2 ;;
    *) shift ;;
  esac
done
/bin/cp %q "$out"
`, fixturePath)
}

// existingTemplateAsset stands in for unrelated media a template ships with, in
// TestRender_MermaidDiagramMmdcScenarios's media-name-collision case.
const existingTemplateAsset = "not-a-real-png-but-a-stand-in-for-unrelated-template-artwork"

func mustContainAll(t *testing.T, label, haystack string, needles ...string) {
	t.Helper()
	for _, needle := range needles {
		if !strings.Contains(haystack, needle) {
			t.Fatalf("%s missing %q: %q", label, needle, haystack)
		}
	}
}

// renderFirstContentSlideDC returns a dc func with slide[0]'s content overridden to content, for
// TestRender table entries whose verify closure only needs the resulting first content slide's
// XML rather than the full outEntries map.
func renderFirstContentSlideDC(content string) func() *distill.DistilledContext {
	return func() *distill.DistilledContext {
		dc := sampleContext()
		dc.Slides[0].Content = content
		return dc
	}
}

type renderTestCase struct {
	name           string
	entries        func() map[string][]byte
	rawTemplate    []byte // when set, written verbatim instead of zipping entries()
	noTemplateFile bool   // when set, no file at all is written at templatePath
	dc             func() *distill.DistilledContext
	courseName     string
	outputPath     func(dir string) string // when set, overrides the default dir/out.pptx
	wantErr        bool
	errLike        string
	verify         func(t *testing.T, outEntries map[string][]byte)
}

// renderTestCases builds TestRender's table. Split out from the test function itself to keep
// gocyclo's complexity count on the (trivial) runner, not this literal.
func renderTestCases() []renderTestCase {
	return []renderTestCase{
		{
			name: "success",
			entries: func() map[string][]byte {
				e := baseTemplateEntries()
				e["customXml/item1.xml"] = []byte(`<root>{{.module_name}} - {{.book}}</root>`)
				return e
			},
			dc:         sampleContext,
			courseName: "Test University",
			verify: func(t *testing.T, outEntries map[string][]byte) {
				t.Helper()
				mustContainAll(t, "custom part", string(outEntries["customXml/item1.xml"]), "Module 3 - Systems Programming")
				mustContainAll(t, "title slide", string(outEntries["ppt/slides/slide0.xml"]), "<a:t>Module 3</a:t>", "<a:t>Test University</a:t>")
				mustContainAll(t, "agenda slide", string(outEntries["ppt/slides/slide1.xml"]), "<a:t>Topic A</a:t>", "<a:t>Topic B</a:t>", "<a:t>Topic C</a:t>")
				// First content slide reuses the prototype part, id=2; slide3/4 are the duplicates.
				mustContainAll(t, "first content slide", string(outEntries["ppt/slides/slide2.xml"]), "<a:t>Topic A</a:t>", "<a:t>Point 1</a:t>", "<a:t>Point 2</a:t>")
				mustContainAll(t, "duplicated slide3", string(outEntries["ppt/slides/slide3.xml"]), "<a:t>Topic B</a:t>")
				mustContainAll(t, "duplicated slide4", string(outEntries["ppt/slides/slide4.xml"]), "<a:t>Topic C</a:t>")
				mustContainAll(t, "content types", string(outEntries["[Content_Types].xml"]), "/ppt/slides/slide3.xml", "/ppt/slides/slide4.xml")

				pres := string(outEntries["ppt/presentation.xml"])
				if got := strings.Count(pres, "<p:sldId "); got != 5 {
					t.Fatalf("expected 5 sldId entries (title+agenda+3 content), got %d: %q", got, pres)
				}

				presRels := string(outEntries["ppt/_rels/presentation.xml.rels"])
				if got := strings.Count(presRels, `Type="http://schemas.openxmlformats.org/officeDocument/2006/relationships/slide"`); got != 5 {
					t.Fatalf("expected 5 slide relationships, got %d: %q", got, presRels)
				}

				if got := strings.Count(pres, "<p14:section "); got != 3 {
					t.Fatalf("expected 3 sections (Introduction, ch1, Summary), got %d: %q", got, pres)
				}
				mustContainAll(t, "presentation.xml sections", pres,
					`<p14:section name="Introduction"`, `<p14:section name="ch1"`, `<p14:section name="Summary"`)
				// ch1 groups the two ch1-tagged slides (Topic A + Topic B) into one section, not two.
				if idx := strings.Index(pres, `<p14:section name="ch1"`); idx != -1 {
					end := strings.Index(pres[idx:], "</p14:section>")
					if got := strings.Count(pres[idx:idx+end], "<p14:sldId "); got != 2 {
						t.Fatalf("expected 2 sldIds in the ch1 section, got %d: %q", got, pres[idx:idx+end])
					}
				}
			},
		},
		{
			name:    "section name containing a quote renders as valid XML",
			entries: baseTemplateEntries,
			dc: func() *distill.DistilledContext {
				dc := sampleContext()
				dc.Slides[0].Tag = `Ch 1: "Intro"`
				return dc
			},
			courseName: "Test University",
			verify: func(t *testing.T, outEntries map[string][]byte) {
				t.Helper()
				pres := string(outEntries["ppt/presentation.xml"])
				mustContainAll(t, "presentation.xml", pres, `<p14:section name="Ch 1: &quot;Intro&quot;"`)
				if strings.Contains(pres, `\"`) {
					t.Fatalf("section name was Go-quote-escaped instead of XML-escaped: %q", pres)
				}
			},
		},
		{
			name: "binary entry passes through unchanged",
			entries: func() map[string][]byte {
				e := baseTemplateEntries()
				e["docProps/thumb.jpeg"] = []byte{0xFF, 0xD8, 0xFF, 0xE0, 0x00, 0x10, 'J', 'F', 'I', 'F'}
				return e
			},
			dc: sampleContext,
			verify: func(t *testing.T, outEntries map[string][]byte) {
				t.Helper()
				got := outEntries["docProps/thumb.jpeg"]
				want := []byte{0xFF, 0xD8, 0xFF, 0xE0, 0x00, 0x10, 'J', 'F', 'I', 'F'}
				if !bytes.Equal(got, want) {
					t.Fatalf("expected binary entry to pass through unchanged, got %v want %v", got, want)
				}
			},
		},
		{
			name: "empty title still produces a valid title run",
			// An empty title bullet makes runsXML's own text-to-render empty, hitting its
			// no-spans-matched-and-nothing-written fallback (as opposed to the normal case where
			// even plain unmatched text still produces a non-empty run via boldRunsXML).
			entries: baseTemplateEntries,
			dc: func() *distill.DistilledContext {
				dc := sampleContext()
				dc.ModuleName = ""
				return dc
			},
			verify: func(t *testing.T, outEntries map[string][]byte) {
				t.Helper()
				mustContainAll(t, "empty title run", string(outEntries["ppt/slides/slide0.xml"]), `<a:r><a:rPr lang="en-US" dirty="0"/><a:t></a:t></a:r>`)
			},
		},
		{
			// \[...\] display-math spans (as opposed to \(...\) inline math) are a distinct
			// branch in runsXML's switch; without pandoc's real conversion available (as here —
			// see math_test.go for the pandoc-available path), both bolded and unbolded must
			// degrade to plain escaped text rather than error or drop content.
			name:    "display math falls back to plain text without pandoc",
			entries: baseTemplateEntries,
			dc:      renderFirstContentSlideDC("Point 1\nSee \\[E = mc^2\\] for details and **\\[F = ma\\]** too"),
			verify: func(t *testing.T, outEntries map[string][]byte) {
				t.Helper()
				mustContainAll(t, "display math fallback", string(outEntries["ppt/slides/slide2.xml"]), "E = mc^2", "F = ma")
			},
		},
		{
			// Plain "**bold**" with no adjacent math span at all.
			name:    "plain bold text renders a bold run",
			entries: baseTemplateEntries,
			dc:      renderFirstContentSlideDC("Point 1\nThis is **important** text"),
			verify: func(t *testing.T, outEntries map[string][]byte) {
				t.Helper()
				contentSlide := string(outEntries["ppt/slides/slide2.xml"])
				mustContainAll(t, "bold run", contentSlide, `<a:rPr lang="en-US" b="1" dirty="0"/><a:t>important</a:t>`)
				mustContainAll(t, "surrounding plain runs", contentSlide, "This is ", " text")
			},
		},
		{
			// A two-space-indented Content line (see distill.bulletLines' convention) must render
			// as a sub-bullet paragraph (<a:pPr lvl="1"/>), not a plain top-level one.
			name:    "indented content line renders as a level-1 sub-bullet",
			entries: baseTemplateEntries,
			dc:      renderFirstContentSlideDC("Top point\n  Sub point"),
			verify: func(t *testing.T, outEntries map[string][]byte) {
				t.Helper()
				contentSlide := string(outEntries["ppt/slides/slide2.xml"])
				mustContainAll(t, "sub-bullet paragraph", contentSlide, `<a:p><a:pPr lvl="1"/><a:r><a:rPr lang="en-US" dirty="0"/><a:t>Sub point</a:t></a:r></a:p>`)
				if strings.Contains(contentSlide, `<a:pPr lvl="1"/><a:r><a:rPr lang="en-US" dirty="0"/><a:t>Top point</a:t>`) {
					t.Fatalf("top-level bullet incorrectly got a pPr lvl: %s", contentSlide)
				}
			},
		},
		{
			// Regression: a bold span that mixes math and plain text ("**\(n\)-tuple**", as
			// opposed to a formula bolded entirely on its own) used to leak both "**" markers
			// through as literal asterisks and leave "-tuple" unbolded — see runsXML's doc
			// comment for why (math extraction ran across the whole string before bold-splitting,
			// so the bold span's opening and closing "**" landed in two separate calls that each
			// only ever saw one of the two markers).
			name:    "bold span mixing math and plain text bolds the plain-text portion, not just the math",
			entries: baseTemplateEntries,
			dc:      renderFirstContentSlideDC("Point 1\nAn **\\(n\\)-tuple** is an ordered list."),
			verify: func(t *testing.T, outEntries map[string][]byte) {
				t.Helper()
				contentSlide := string(outEntries["ppt/slides/slide2.xml"])
				if strings.Contains(contentSlide, "**") {
					t.Fatalf("literal \"**\" leaked into output: %s", contentSlide)
				}
				mustContainAll(t, "bold plain-text portion of the mixed span", contentSlide, `<a:rPr lang="en-US" b="1" dirty="0"/><a:t>-tuple</a:t>`)
				mustContainAll(t, "unbolded text before and after the bold span", contentSlide, "<a:t>An </a:t>", "is an ordered list.")
			},
		},
		{
			name:    "inline code span renders a Consolas run",
			entries: baseTemplateEntries,
			dc:      renderFirstContentSlideDC("Point 1\nRun `git status` to check."),
			verify: func(t *testing.T, outEntries map[string][]byte) {
				t.Helper()
				contentSlide := string(outEntries["ppt/slides/slide2.xml"])
				mustContainAll(t, "code run", contentSlide,
					`<a:rPr lang="en-US" dirty="0"><a:latin typeface="Consolas"/></a:rPr><a:t>git status</a:t>`)
				mustContainAll(t, "surrounding plain runs", contentSlide, "Run ", " to check.")
				if strings.Contains(contentSlide, "`") {
					t.Fatalf("literal backtick leaked into output: %s", contentSlide)
				}
			},
		},
		{
			// Code spans are extracted before bold-splitting (see runsXML's doc comment), so a
			// literal "**" inside a code span must render as plain text within the Consolas
			// run, never reinterpreted as a bold marker.
			name:    "code span content is not reinterpreted as bold markdown",
			entries: baseTemplateEntries,
			dc:      renderFirstContentSlideDC("Point 1\nSet `**not-bold**` in the config."),
			verify: func(t *testing.T, outEntries map[string][]byte) {
				t.Helper()
				contentSlide := string(outEntries["ppt/slides/slide2.xml"])
				mustContainAll(t, "code run with literal asterisks", contentSlide,
					`<a:rPr lang="en-US" dirty="0"><a:latin typeface="Consolas"/></a:rPr><a:t>**not-bold**</a:t>`)
				if strings.Contains(contentSlide, `b="1"`) {
					t.Fatalf("code span content was bolded, should have stayed plain: %s", contentSlide)
				}
			},
		},
		{
			// XML-sensitive characters inside a code span (angle brackets, ampersand) must go
			// through the same escaping as any other run's <a:t> content. The content here avoids
			// "{{"/"}}" — that's Go template syntax, and slide XML is rendered through
			// text/template before runsXML ever sees it (see the parse-template failure this
			// caused when the case used "${{ secrets.MY_SECRET }}").
			name:    "code span escapes XML-sensitive characters",
			entries: baseTemplateEntries,
			dc:      renderFirstContentSlideDC("Point 1\nUse `a < b && b > c` <here> & there."),
			verify: func(t *testing.T, outEntries map[string][]byte) {
				t.Helper()
				contentSlide := string(outEntries["ppt/slides/slide2.xml"])
				mustContainAll(t, "code run with escaped operators", contentSlide,
					`<a:latin typeface="Consolas"/></a:rPr><a:t>a &lt; b &amp;&amp; b &gt; c</a:t>`)
				mustContainAll(t, "escaped plain text around it", contentSlide, "&lt;here&gt;", "&amp; there.")
			},
		},
		{
			name:    "blank lines between bullets are skipped",
			entries: baseTemplateEntries,
			dc:      renderFirstContentSlideDC("Point 1\n\n\nPoint 2"),
			verify: func(t *testing.T, outEntries map[string][]byte) {
				t.Helper()
				contentSlide := string(outEntries["ppt/slides/slide2.xml"])
				// 1 title paragraph + 2 body bullets; blank lines must not produce empty extras.
				if got := strings.Count(contentSlide, "<a:p>"); got != 3 {
					t.Fatalf("expected blank lines to be skipped (3 total paragraphs: title+2 bullets), got %d: %s", got, contentSlide)
				}
				mustContainAll(t, "both bullets present", contentSlide, "<a:t>Point 1</a:t>", "<a:t>Point 2</a:t>")
			},
		},
		{
			name: "unresolvable extra slides are safely ignored",
			entries: func() map[string][]byte {
				e := baseTemplateEntries()
				// No _rels part at all: slidesByLayoutName's own rels lookup fails and skips it.
				e["ppt/slides/slide50.xml"] = []byte(demoSlideXML("Orphan"))
				// A _rels part with no slideLayout-type relationship in it.
				e["ppt/slides/slide51.xml"] = []byte(demoSlideXML("No Layout Rel"))
				e["ppt/slides/_rels/slide51.xml.rels"] = []byte(`<?xml version="1.0"?><Relationships xmlns="http://schemas.openxmlformats.org/package/2006/relationships">` +
					`<Relationship Id="rId1" Type="http://schemas.openxmlformats.org/officeDocument/2006/relationships/image" Target="../media/image1.png"/></Relationships>`)
				// A slideLayout relationship whose target doesn't resolve to any known layout part.
				e["ppt/slides/slide52.xml"] = []byte(demoSlideXML("Dangling Layout Target"))
				e["ppt/slides/_rels/slide52.xml.rels"] = []byte(`<?xml version="1.0"?><Relationships xmlns="http://schemas.openxmlformats.org/package/2006/relationships">` +
					`<Relationship Id="rId1" Type="http://schemas.openxmlformats.org/officeDocument/2006/relationships/slideLayout" Target="../slideLayouts/slideLayoutMissing.xml"/></Relationships>`)
				return e
			},
			dc: sampleContext,
			verify: func(t *testing.T, outEntries map[string][]byte) {
				t.Helper()
				// Normal slide numbering must be entirely unaffected by the unresolvable junk slides.
				mustContainAll(t, "title slide", string(outEntries["ppt/slides/slide0.xml"]), "<a:t>Module 3</a:t>")
				mustContainAll(t, "first content slide", string(outEntries["ppt/slides/slide2.xml"]), "<a:t>Topic A</a:t>")
			},
		},
		{
			name: "layout pictures gain descr in every tag form",
			entries: func() map[string][]byte {
				e := baseTemplateEntries()
				e["ppt/slideLayouts/slideLayout1.xml"] = []byte(`<?xml version="1.0"?><p:sldLayout xmlns:p="http://schemas.openxmlformats.org/presentationml/2006/main"><p:cSld name="Title">` +
					// Self-closing <p:cNvPr .../> with no descr: must gain descr="".
					`<p:pic><p:nvPicPr><p:cNvPr id="1" name="logo1"/></p:nvPicPr></p:pic>` +
					// Open <p:cNvPr ...> tag with no descr: must gain descr="".
					`<p:pic><p:nvPicPr><p:cNvPr id="2" name="logo2"></p:cNvPr></p:nvPicPr></p:pic>` +
					// Already has a descr: left untouched.
					`<p:pic><p:nvPicPr><p:cNvPr id="3" name="logo3" descr="Company logo"/></p:nvPicPr></p:pic>` +
					`</p:cSld></p:sldLayout>`)
				return e
			},
			dc: sampleContext,
			verify: func(t *testing.T, outEntries map[string][]byte) {
				t.Helper()
				layout := string(outEntries["ppt/slideLayouts/slideLayout1.xml"])
				mustContainAll(t, "self-closing tag gains descr", layout, `<p:cNvPr id="1" name="logo1" descr=""/>`)
				mustContainAll(t, "open tag gains descr", layout, `<p:cNvPr id="2" name="logo2" descr="">`)
				mustContainAll(t, "existing descr left untouched", layout, `<p:cNvPr id="3" name="logo3" descr="Company logo"/>`)
				if strings.Count(layout, `descr="Company logo"`) != 1 {
					t.Fatalf("existing descr must not be duplicated: %s", layout)
				}
			},
		},
		{
			name:           "missing template file",
			noTemplateFile: true,
			dc:             sampleContext,
			wantErr:        true,
			errLike:        "read pptx template",
		},
		{
			name:        "template file is not a valid zip",
			rawTemplate: []byte("this is not a zip archive"),
			dc:          sampleContext,
			wantErr:     true,
			errLike:     "open pptx template",
		},
		{
			// A syntactically-valid zip (correct central directory) whose title-slide entry
			// fails its CRC-32 checksum on read — distinct from "not a valid zip" above, which
			// fails earlier at zip.NewReader itself.
			name:        "template entry fails checksum on read",
			rawTemplate: zipBytesWithCorruptEntry(baseTemplateEntries(), "ppt/slides/slide0.xml"),
			dc:          sampleContext,
			wantErr:     true,
			errLike:     `read template entry "ppt/slides/slide0.xml"`,
		},
		{
			name:    "output dir blocked by an existing file",
			entries: baseTemplateEntries,
			dc:      sampleContext,
			outputPath: func(dir string) string {
				blocker := filepath.Join(dir, "blocker")
				if err := os.WriteFile(blocker, []byte("x"), 0o600); err != nil {
					panic(err)
				}
				return filepath.Join(blocker, "out.pptx")
			},
			wantErr: true,
			errLike: "create output dir",
		},
		{
			name:    "output path is an existing directory",
			entries: baseTemplateEntries,
			dc:      sampleContext,
			outputPath: func(dir string) string {
				return dir // dir itself already exists; os.Create on it must fail
			},
			wantErr: true,
			errLike: "create output",
		},
		{
			name: "bad entry template syntax",
			entries: func() map[string][]byte {
				e := baseTemplateEntries()
				e["customXml/item1.xml"] = []byte(`<root>{{.module_name</root>`)
				return e
			},
			dc:      sampleContext,
			wantErr: true,
			errLike: "parse template entry",
		},
		{
			name: "template execute error from bad field access",
			entries: func() map[string][]byte {
				e := baseTemplateEntries()
				e["customXml/item1.xml"] = []byte(`<root>{{.module_name.Bogus}}</root>`)
				return e
			},
			dc:      sampleContext,
			wantErr: true,
			errLike: "execute template entry",
		},
		{
			name: "missing required layout",
			entries: func() map[string][]byte {
				e := baseTemplateEntries()
				e["ppt/slideLayouts/slideLayout2.xml"] = []byte(`<?xml version="1.0"?><p:sldLayout xmlns:p="http://schemas.openxmlformats.org/presentationml/2006/main"><p:cSld name="Schedule"/></p:sldLayout>`)
				return e
			},
			dc:      sampleContext,
			wantErr: true,
			errLike: "template missing required slide layout(s)",
		},
		{
			name:    "agenda count out of range",
			entries: baseTemplateEntries,
			dc: func() *distill.DistilledContext {
				dc := sampleContext()
				dc.Agenda = []string{"Only One", "Only Two"}
				return dc
			},
			wantErr: true,
			errLike: "agenda must have between 3 and 8 bullets",
		},
		{
			name: "no slide using agenda layout",
			entries: func() map[string][]byte {
				e := baseTemplateEntries()
				e["ppt/slides/_rels/slide1.xml.rels"] = []byte(`<?xml version="1.0"?><Relationships xmlns="http://schemas.openxmlformats.org/package/2006/relationships">` +
					`<Relationship Id="rId1" Type="http://schemas.openxmlformats.org/officeDocument/2006/relationships/slideLayout" Target="../slideLayouts/slideLayout1.xml"/></Relationships>`)
				return e
			},
			dc:      sampleContext,
			wantErr: true,
			errLike: `no slide using the "Agenda" layout`,
		},
		{
			name: "no slide using content layout",
			entries: func() map[string][]byte {
				e := baseTemplateEntries()
				e["ppt/slides/_rels/slide2.xml.rels"] = []byte(`<?xml version="1.0"?><Relationships xmlns="http://schemas.openxmlformats.org/package/2006/relationships">` +
					`<Relationship Id="rId1" Type="http://schemas.openxmlformats.org/officeDocument/2006/relationships/slideLayout" Target="../slideLayouts/slideLayout1.xml"/></Relationships>`)
				return e
			},
			dc:      sampleContext,
			wantErr: true,
			errLike: `no slide using the "Content" layout`,
		},
		{
			name:    "no slides to render",
			entries: baseTemplateEntries,
			dc: func() *distill.DistilledContext {
				dc := sampleContext()
				dc.Slides = nil
				return dc
			},
			wantErr: true,
			errLike: "no slides to render",
		},
		{
			name: "title slide has no title placeholder",
			entries: func() map[string][]byte {
				e := baseTemplateEntries()
				e["ppt/slides/slide0.xml"] = []byte(`<?xml version="1.0"?><p:sld xmlns:a="http://schemas.openxmlformats.org/drawingml/2006/main" xmlns:p="http://schemas.openxmlformats.org/presentationml/2006/main"><p:cSld><p:spTree>` +
					`<p:sp><p:nvSpPr><p:nvPr><p:ph type="body" idx="11"/></p:nvPr></p:nvSpPr><p:txBody><a:bodyPr/><a:lstStyle/><a:p><a:endParaRPr lang="en-US"/></a:p></p:txBody></p:sp>` +
					`</p:spTree></p:cSld></p:sld>`)
				return e
			},
			dc:      sampleContext,
			wantErr: true,
			errLike: `fill title slide "ppt/slides/slide0.xml"`,
		},
		{
			name: "title slide has no body placeholder for courseName",
			entries: func() map[string][]byte {
				e := baseTemplateEntries()
				e["ppt/slides/slide0.xml"] = []byte(`<?xml version="1.0"?><p:sld xmlns:a="http://schemas.openxmlformats.org/drawingml/2006/main" xmlns:p="http://schemas.openxmlformats.org/presentationml/2006/main"><p:cSld><p:spTree>` +
					`<p:sp><p:nvSpPr><p:nvPr><p:ph type="title"/></p:nvPr></p:nvSpPr><p:txBody><a:bodyPr/><a:lstStyle/><a:p><a:endParaRPr lang="en-US"/></a:p></p:txBody></p:sp>` +
					`</p:spTree></p:cSld></p:sld>`)
				return e
			},
			dc:         sampleContext,
			courseName: "Test University",
			wantErr:    true,
			errLike:    `fill title slide "ppt/slides/slide0.xml"`,
		},
		{
			name: "slide layout missing name attribute",
			entries: func() map[string][]byte {
				e := baseTemplateEntries()
				e["ppt/slideLayouts/slideLayout1.xml"] = []byte(`<?xml version="1.0"?><p:sldLayout xmlns:p="http://schemas.openxmlformats.org/presentationml/2006/main"><p:cSld/></p:sldLayout>`)
				return e
			},
			dc:      sampleContext,
			wantErr: true,
			errLike: "has no name attribute",
		},
		{
			name: "no slide using title layout",
			entries: func() map[string][]byte {
				e := baseTemplateEntries()
				e["ppt/slides/_rels/slide0.xml.rels"] = []byte(`<?xml version="1.0"?><Relationships xmlns="http://schemas.openxmlformats.org/package/2006/relationships">` +
					`<Relationship Id="rId1" Type="http://schemas.openxmlformats.org/officeDocument/2006/relationships/slideLayout" Target="../slideLayouts/slideLayout2.xml"/></Relationships>`)
				return e
			},
			dc:      sampleContext,
			wantErr: true,
			errLike: `no slide using the "Title" layout`,
		},
		{
			name: "presentation rels missing entry for title slide",
			entries: func() map[string][]byte {
				e := baseTemplateEntries()
				e["ppt/_rels/presentation.xml.rels"] = []byte(`<?xml version="1.0"?><Relationships xmlns="http://schemas.openxmlformats.org/package/2006/relationships">` +
					`<Relationship Id="rId2" Type="http://schemas.openxmlformats.org/officeDocument/2006/relationships/slide" Target="slides/slide1.xml"/>` +
					`<Relationship Id="rId3" Type="http://schemas.openxmlformats.org/officeDocument/2006/relationships/slide" Target="slides/slide2.xml"/></Relationships>`)
				return e
			},
			dc:      sampleContext,
			wantErr: true,
			errLike: `find presentation relationship for "ppt/slides/slide0.xml"`,
		},
		{
			name: "presentation rels missing entry for agenda slide",
			entries: func() map[string][]byte {
				e := baseTemplateEntries()
				e["ppt/_rels/presentation.xml.rels"] = []byte(`<?xml version="1.0"?><Relationships xmlns="http://schemas.openxmlformats.org/package/2006/relationships">` +
					`<Relationship Id="rId1" Type="http://schemas.openxmlformats.org/officeDocument/2006/relationships/slide" Target="slides/slide0.xml"/>` +
					`<Relationship Id="rId3" Type="http://schemas.openxmlformats.org/officeDocument/2006/relationships/slide" Target="slides/slide2.xml"/></Relationships>`)
				return e
			},
			dc:      sampleContext,
			wantErr: true,
			errLike: `find presentation relationship for "ppt/slides/slide1.xml"`,
		},
		{
			name: "agenda slide has no body placeholder",
			entries: func() map[string][]byte {
				e := baseTemplateEntries()
				e["ppt/slides/slide1.xml"] = []byte(`<?xml version="1.0"?><p:sld xmlns:a="http://schemas.openxmlformats.org/drawingml/2006/main" xmlns:p="http://schemas.openxmlformats.org/presentationml/2006/main"><p:cSld><p:spTree>` +
					`<p:sp><p:nvSpPr><p:nvPr><p:ph type="title"/></p:nvPr></p:nvSpPr><p:txBody><a:bodyPr/><a:lstStyle/><a:p><a:endParaRPr lang="en-US"/></a:p></p:txBody></p:sp>` +
					`</p:spTree></p:cSld></p:sld>`)
				return e
			},
			dc:      sampleContext,
			wantErr: true,
			errLike: `fill agenda slide "ppt/slides/slide1.xml"`,
		},
		{
			// A slide missing its _rels part entirely can't be matched to any layout at all
			// (slidesByLayoutName's own rels lookup fails first, skipping it), not just the
			// Content one — duplicateContentSlides never even gets a chance to run its own
			// (separate, always-redundant-in-practice) rels-presence check on the prototype,
			// since a part slidesByLayoutName already resolved is guaranteed to still have its
			// rels part in scope by the time duplicateContentSlides re-reads it.
			name: "slide missing relationships part can't be resolved to any layout",
			entries: func() map[string][]byte {
				e := baseTemplateEntries()
				delete(e, "ppt/slides/_rels/slide2.xml.rels")
				return e
			},
			dc:      sampleContext,
			wantErr: true,
			errLike: `no slide using the "Content" layout`,
		},
		{
			name: "presentation rels missing entry for content slide",
			entries: func() map[string][]byte {
				e := baseTemplateEntries()
				e["ppt/_rels/presentation.xml.rels"] = []byte(`<?xml version="1.0"?><Relationships xmlns="http://schemas.openxmlformats.org/package/2006/relationships">` +
					`<Relationship Id="rId1" Type="http://schemas.openxmlformats.org/officeDocument/2006/relationships/slide" Target="slides/slide0.xml"/>` +
					`<Relationship Id="rId2" Type="http://schemas.openxmlformats.org/officeDocument/2006/relationships/slide" Target="slides/slide1.xml"/></Relationships>`)
				return e
			},
			dc:      sampleContext,
			wantErr: true,
			errLike: `find presentation relationship for "ppt/slides/slide2.xml"`,
		},
		{
			// Same visible error as the case above, but exercises a different internal branch:
			// the Relationship element DOES match the target, but is missing its Id attribute
			// entirely (relationshipIDForTarget's idm==nil continue), rather than never matching
			// the target at all.
			name: "presentation rels entry for content slide has no Id attribute",
			entries: func() map[string][]byte {
				e := baseTemplateEntries()
				e["ppt/_rels/presentation.xml.rels"] = []byte(`<?xml version="1.0"?><Relationships xmlns="http://schemas.openxmlformats.org/package/2006/relationships">` +
					`<Relationship Id="rId1" Type="http://schemas.openxmlformats.org/officeDocument/2006/relationships/slide" Target="slides/slide0.xml"/>` +
					`<Relationship Id="rId2" Type="http://schemas.openxmlformats.org/officeDocument/2006/relationships/slide" Target="slides/slide1.xml"/>` +
					`<Relationship Type="http://schemas.openxmlformats.org/officeDocument/2006/relationships/slide" Target="slides/slide2.xml"/></Relationships>`)
				return e
			},
			dc:      sampleContext,
			wantErr: true,
			errLike: `find presentation relationship for "ppt/slides/slide2.xml"`,
		},
		{
			name: "presentation.xml sldIdLst missing entry for content slide",
			entries: func() map[string][]byte {
				e := baseTemplateEntries()
				e["ppt/presentation.xml"] = []byte(`<?xml version="1.0"?><p:presentation xmlns:p="http://schemas.openxmlformats.org/presentationml/2006/main" xmlns:r="http://schemas.openxmlformats.org/officeDocument/2006/relationships">` +
					`<p:sldIdLst><p:sldId id="255" r:id="rId1"/><p:sldId id="256" r:id="rId2"/></p:sldIdLst></p:presentation>`)
				return e
			},
			dc:      sampleContext,
			wantErr: true,
			errLike: `no sldId found for r:id "rId3"`,
		},
		{
			name: "content slide has no title placeholder",
			entries: func() map[string][]byte {
				e := baseTemplateEntries()
				e["ppt/slides/slide2.xml"] = []byte(`<?xml version="1.0"?><p:sld xmlns:a="http://schemas.openxmlformats.org/drawingml/2006/main" xmlns:p="http://schemas.openxmlformats.org/presentationml/2006/main"><p:cSld><p:spTree>` +
					`<p:sp><p:nvSpPr><p:nvPr><p:ph type="body" idx="11"/></p:nvPr></p:nvSpPr><p:txBody><a:bodyPr/><a:lstStyle/><a:p><a:endParaRPr lang="en-US"/></a:p></p:txBody></p:sp>` +
					`</p:spTree></p:cSld></p:sld>`)
				return e
			},
			dc:      sampleContext,
			wantErr: true,
			errLike: "set title for slide 1",
		},
		{
			name: "content slide has no body placeholder",
			entries: func() map[string][]byte {
				e := baseTemplateEntries()
				e["ppt/slides/slide2.xml"] = []byte(`<?xml version="1.0"?><p:sld xmlns:a="http://schemas.openxmlformats.org/drawingml/2006/main" xmlns:p="http://schemas.openxmlformats.org/presentationml/2006/main"><p:cSld><p:spTree>` +
					`<p:sp><p:nvSpPr><p:nvPr><p:ph type="title"/></p:nvPr></p:nvSpPr><p:txBody><a:bodyPr/><a:lstStyle/><a:p><a:endParaRPr lang="en-US"/></a:p></p:txBody></p:sp>` +
					`</p:spTree></p:cSld></p:sld>`)
				return e
			},
			dc:      sampleContext,
			wantErr: true,
			errLike: "set content for slide 1",
		},
		{
			name: "Content_Types missing closing tag blocks second content slide",
			entries: func() map[string][]byte {
				e := baseTemplateEntries()
				e["[Content_Types].xml"] = []byte(`<?xml version="1.0"?><Types xmlns="http://schemas.openxmlformats.org/package/2006/content-types"></NotTypes>`)
				return e
			},
			dc:      sampleContext, // 3 slides: the 2nd (i=1) is where duplication first appends a part
			wantErr: true,
			errLike: "no </Types> marker",
		},
		{
			name: "presentation rels missing closing tag blocks second content slide",
			entries: func() map[string][]byte {
				e := baseTemplateEntries()
				e["ppt/_rels/presentation.xml.rels"] = []byte(`<?xml version="1.0"?><NotRelationships xmlns="http://schemas.openxmlformats.org/package/2006/relationships">` +
					`<Relationship Id="rId1" Type="http://schemas.openxmlformats.org/officeDocument/2006/relationships/slide" Target="slides/slide0.xml"/>` +
					`<Relationship Id="rId2" Type="http://schemas.openxmlformats.org/officeDocument/2006/relationships/slide" Target="slides/slide1.xml"/>` +
					`<Relationship Id="rId3" Type="http://schemas.openxmlformats.org/officeDocument/2006/relationships/slide" Target="slides/slide2.xml"/></NotRelationships>`)
				return e
			},
			dc:      sampleContext,
			wantErr: true,
			errLike: "no </Relationships> marker",
		},
		{
			name: "title slide missing enclosing sp",
			entries: func() map[string][]byte {
				e := baseTemplateEntries()
				e["ppt/slides/slide0.xml"] = []byte(`<?xml version="1.0"?><p:sld xmlns:a="http://schemas.openxmlformats.org/drawingml/2006/main" xmlns:p="http://schemas.openxmlformats.org/presentationml/2006/main"><p:cSld><p:spTree>` +
					`<p:ph type="title"/><a:lstStyle/></p:txBody>` +
					`</p:spTree></p:cSld></p:sld>`)
				return e
			},
			dc:      sampleContext,
			wantErr: true,
			errLike: "no enclosing <p:sp>",
		},
		{
			name: "title slide missing closing sp",
			entries: func() map[string][]byte {
				e := baseTemplateEntries()
				e["ppt/slides/slide0.xml"] = []byte(`<?xml version="1.0"?><p:sld xmlns:a="http://schemas.openxmlformats.org/drawingml/2006/main" xmlns:p="http://schemas.openxmlformats.org/presentationml/2006/main"><p:cSld><p:spTree>` +
					`<p:sp><p:nvSpPr><p:nvPr><p:ph type="title"/></p:nvPr></p:nvSpPr><p:txBody><a:bodyPr/><a:lstStyle/><a:p><a:endParaRPr lang="en-US"/></a:p></p:txBody>` +
					`</p:spTree></p:cSld></p:sld>`)
				return e
			},
			dc:      sampleContext,
			wantErr: true,
			errLike: "no closing </p:sp>",
		},
		{
			name: "title slide missing lstStyle",
			entries: func() map[string][]byte {
				e := baseTemplateEntries()
				e["ppt/slides/slide0.xml"] = []byte(`<?xml version="1.0"?><p:sld xmlns:a="http://schemas.openxmlformats.org/drawingml/2006/main" xmlns:p="http://schemas.openxmlformats.org/presentationml/2006/main"><p:cSld><p:spTree>` +
					`<p:sp><p:nvSpPr><p:nvPr><p:ph type="title"/></p:nvPr></p:nvSpPr><p:txBody><a:bodyPr/><a:p><a:endParaRPr lang="en-US"/></a:p></p:txBody></p:sp>` +
					`</p:spTree></p:cSld></p:sld>`)
				return e
			},
			dc:      sampleContext,
			wantErr: true,
			errLike: "no <a:lstStyle/>",
		},
		{
			name: "title slide missing closing txBody",
			entries: func() map[string][]byte {
				e := baseTemplateEntries()
				e["ppt/slides/slide0.xml"] = []byte(`<?xml version="1.0"?><p:sld xmlns:a="http://schemas.openxmlformats.org/drawingml/2006/main" xmlns:p="http://schemas.openxmlformats.org/presentationml/2006/main"><p:cSld><p:spTree>` +
					`<p:sp><p:nvSpPr><p:nvPr><p:ph type="title"/></p:nvPr></p:nvSpPr><p:txBody><a:bodyPr/><a:lstStyle/><a:p><a:endParaRPr lang="en-US"/></a:p></p:sp>` +
					`</p:spTree></p:cSld></p:sld>`)
				return e
			},
			dc:      sampleContext,
			wantErr: true,
			errLike: "no closing </p:txBody>",
		},
	}
}

// TestRender covers pptx.Render (pptx.go's only exported function) end to end: the success path
// and every error branch across template parsing, layout validation, slide duplication, and
// section grouping. Table-driven per this repo's Go test conventions; scenarios needing a real
// on-disk template fixture instead of the synthetic entries below are the one justified
// exception (see TestRender_RealTemplate).
func TestRender(t *testing.T) {
	t.Parallel()

	for _, tt := range renderTestCases() {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			dir := t.TempDir()
			templatePath := filepath.Join(dir, "template.pptx")
			outputPath := filepath.Join(dir, "out.pptx")
			if tt.outputPath != nil {
				outputPath = tt.outputPath(dir)
			}
			switch {
			case tt.noTemplateFile:
				// intentionally leave templatePath unwritten
			case tt.rawTemplate != nil:
				if err := os.WriteFile(templatePath, tt.rawTemplate, 0o600); err != nil {
					t.Fatal(err)
				}
			default:
				if err := writeZip(templatePath, tt.entries()); err != nil {
					t.Fatal(err)
				}
			}

			_, err := pptx.Render(templatePath, tt.dc(), tt.courseName, map[string]string{"module_name": "Module 3"}, outputPath)
			if (err != nil) != tt.wantErr {
				t.Fatalf("error=%v wantErr=%v", err, tt.wantErr)
			}
			if tt.errLike != "" && (err == nil || !strings.Contains(err.Error(), tt.errLike)) {
				t.Fatalf("expected error containing %q, got %v", tt.errLike, err)
			}
			if tt.verify != nil {
				outEntries, err := readZip(outputPath)
				if err != nil {
					t.Fatal(err)
				}
				tt.verify(t, outEntries)
			}
		})
	}
}

func TestRender_MermaidDiagram(t *testing.T) {
	t.Parallel()
	if _, err := exec.LookPath("mmdc"); err != nil {
		t.Skip("mmdc not installed; Mermaid CLI integration unavailable")
	}

	dir := t.TempDir()
	templatePath := filepath.Join(dir, "template.pptx")
	outputPath := filepath.Join(dir, "out.pptx")
	if err := writeZip(templatePath, diagramTemplateEntries()); err != nil {
		t.Fatal(err)
	}
	dc := &distill.DistilledContext{
		ModuleName: "Diagrams",
		Agenda:     []string{"One", "Two", "Three"},
		Slides: []distill.Slide{
			{Title: "Text", Content: "Bullet", Tag: "ch01"},
			{
				Title: "Lifecycle",
				Tag:   "ch01",
				Diagram: &distill.Diagram{
					Source:  "flowchart LR\n  Client --> API --> Database",
					Alt:     `Client sends request to API, then API queries database.`,
					Caption: "The API mediates storage access.",
				},
			},
		},
	}
	warnings, err := pptx.Render(templatePath, dc, "", nil, outputPath)
	if err != nil {
		t.Fatalf("render: %v", err)
	}
	if len(warnings) != 0 {
		t.Fatalf("mmdc is on PATH; render should not have produced a diagram warning: %v", warnings)
	}
	out, err := readZip(outputPath)
	if err != nil {
		t.Fatal(err)
	}
	diagram := string(out["ppt/slides/slide9.xml"])
	mustContainAll(t, "diagram slide", diagram,
		`<a:t>Lifecycle</a:t>`,
		`<a:t>The API mediates storage access.</a:t>`,
		`<p:pic>`,
		`descr="Client sends request to API, then API queries database."`,
		`r:embed="rId2"`,
	)
	if _, ok := out["ppt/media/diagram1.png"]; !ok {
		t.Fatal("expected rendered Mermaid PNG media part")
	}
	if !strings.Contains(string(out["[Content_Types].xml"]), `Extension="png" ContentType="image/png"`) {
		t.Fatal("expected PNG content type")
	}
}

// TestRender_MermaidDiagramMmdcScenarios is a justified exception to the single-table-function
// convention above: every case needs its own t.Setenv-stubbed "mmdc", which forbids t.Parallel()
// (see go-test-conventions), so these are folded into one non-parallel table instead of
// proliferating standalone functions. Each case's Diagram.Source must stay unique across this
// whole package: defaultMermaidRenderer's PNG cache is package-level and keyed by source text, so
// a reused source would skip invoking the stub entirely.
// mermaidDiagramMmdcScenario is one TestRender_MermaidDiagramMmdcScenarios table case.
type mermaidDiagramMmdcScenario struct {
	name            string
	script          func(fixture string) string
	templateEntries func() map[string][]byte
	dc              func() *distill.DistilledContext
	wantErr         string
	wantWarnings    int
	verify          func(t *testing.T, dir string, out map[string][]byte)
}

// mermaidDiagramMmdcScenarios builds TestRender_MermaidDiagramMmdcScenarios's table. Split out
// from the test function itself to keep gocyclo's complexity count on the (trivial) runner, not
// this literal — mirroring renderTestCases above for TestRender's own table.
func mermaidDiagramMmdcScenarios() []mermaidDiagramMmdcScenario {
	return []mermaidDiagramMmdcScenario{
		{
			name:            "render failure falls back to title/caption",
			script:          func(string) string { return "#!/bin/sh\nexit 1\n" },
			templateEntries: diagramTemplateEntries,
			dc: func() *distill.DistilledContext {
				return &distill.DistilledContext{
					ModuleName: "Diagrams",
					Agenda:     []string{"One", "Two", "Three"},
					Slides: []distill.Slide{
						{
							Title: "Lifecycle",
							Tag:   "ch01",
							Diagram: &distill.Diagram{
								Source:  "flowchart LR\n  A --> B --> C",
								Alt:     "A leads to B, which leads to C.",
								Caption: "A short pipeline.",
							},
						},
					},
				}
			},
			wantWarnings: 1,
			verify:       verifyRenderFailureFallback,
		},
		{
			name:            "two diagrams in one deck",
			script:          mmdcCopyFixtureScript,
			templateEntries: diagramTemplateEntries,
			dc: func() *distill.DistilledContext {
				return &distill.DistilledContext{
					ModuleName: "Diagrams",
					Agenda:     []string{"One", "Two", "Three"},
					Slides: []distill.Slide{
						{
							Title:   "First",
							Tag:     "ch01",
							Diagram: &distill.Diagram{Source: "flowchart LR\n  A --> B", Alt: "A leads to B.", Caption: "First diagram."},
						},
						{
							Title:   "Second",
							Tag:     "ch01",
							Diagram: &distill.Diagram{Source: "flowchart LR\n  X --> Y", Alt: "X leads to Y.", Caption: "Second diagram."},
						},
					},
				}
			},
			verify: verifyTwoDiagramsInOneDeck,
		},
		{
			name:   "diagram media name collides with an existing template asset",
			script: mmdcCopyFixtureScript,
			templateEntries: func() map[string][]byte {
				e := diagramTemplateEntries()
				e["ppt/media/diagram1.png"] = []byte(existingTemplateAsset)
				return e
			},
			dc: func() *distill.DistilledContext {
				return &distill.DistilledContext{
					ModuleName: "Diagrams",
					Agenda:     []string{"One", "Two", "Three"},
					Slides: []distill.Slide{
						{
							Title:   "Lifecycle",
							Tag:     "ch01",
							Diagram: &distill.Diagram{Source: "flowchart LR\n  P --> Q", Alt: "P leads to Q.", Caption: "A single step."},
						},
					},
				}
			},
			verify: verifyMediaNameCollision,
		},
		{
			name:   "removing an unused prototype cleans up a template's own Sections",
			script: mmdcCopyFixtureScript,
			templateEntries: func() map[string][]byte {
				e := diagramTemplateEntries()
				// 257: content prototype's sldId, per diagramTemplateEntries.
				const preexistingSectionExt = `<p:extLst><p:ext uri="{521415D9-36F7-43E2-AB2F-B90AF26B5E84}">` +
					`<p14:sectionLst xmlns:p14="http://schemas.microsoft.com/office/powerpoint/2010/main">` +
					`<p14:section name="Legacy" id="{00000000-0000-0000-0000-000000000001}">` +
					`<p14:sldIdLst><p14:sldId id="257"/></p14:sldIdLst></p14:section>` +
					`</p14:sectionLst></p:ext></p:extLst>`
				e["ppt/presentation.xml"] = bytes.Replace(e["ppt/presentation.xml"],
					[]byte("</p:presentation>"), []byte(preexistingSectionExt+"</p:presentation>"), 1)
				return e
			},
			dc: func() *distill.DistilledContext {
				return &distill.DistilledContext{
					ModuleName: "Diagrams",
					Agenda:     []string{"One", "Two", "Three"},
					Slides: []distill.Slide{
						{
							Title:   "Lifecycle",
							Tag:     "ch01",
							Diagram: &distill.Diagram{Source: "flowchart LR\n  M --> N", Alt: "M leads to N.", Caption: "One more step."},
						},
					},
				}
			},
			verify: verifySectionCleanup,
		},
		{
			name:            "diagram title/caption collide with the picture placeholder marker",
			script:          mmdcCopyFixtureScript,
			templateEntries: diagramTemplateEntries,
			dc: func() *distill.DistilledContext {
				return &distill.DistilledContext{
					ModuleName: "Diagrams",
					Agenda:     []string{"One", "Two", "Three"},
					Slides: []distill.Slide{
						{
							Title: `A type="pic" Diagram`,
							Tag:   "ch01",
							Diagram: &distill.Diagram{
								Source:  "flowchart LR\n  R --> S",
								Alt:     "R leads to S.",
								Caption: `Its caption also says type="pic" for good measure.`,
							},
						},
					},
				}
			},
			verify: func(t *testing.T, dir string, out map[string][]byte) {
				t.Helper()
				diagram := string(out["ppt/slides/slide9.xml"])
				mustContainAll(t, "diagram slide", diagram,
					`<a:t>A type="pic" Diagram</a:t>`,
					`<a:t>Its caption also says type="pic" for good measure.</a:t>`,
					`<p:pic>`,
				)
			},
		},
		{
			name:            "duplicate slides on the same layout are cleaned up",
			script:          mmdcCopyFixtureScript,
			templateEntries: diagramTemplateEntriesWithDuplicateDiagramLayout,
			dc: func() *distill.DistilledContext {
				return &distill.DistilledContext{
					ModuleName: "Diagrams",
					Agenda:     []string{"One", "Two", "Three"},
					Slides: []distill.Slide{
						{
							Title:   "Duplicate Layout",
							Tag:     "ch01",
							Diagram: &distill.Diagram{Source: "flowchart LR\n  U --> V", Alt: "U leads to V.", Caption: "One duplicate-layout diagram."},
						},
					},
				}
			},
			verify: verifyDuplicateLayoutCleanup,
		},
		{
			name:   "diagram slide missing a picture placeholder fails before any render attempt",
			script: func(string) string { return "" },
			templateEntries: func() map[string][]byte {
				e := diagramTemplateEntries()
				e["ppt/slides/slide9.xml"] = []byte(diagramSlideXMLNoPicPlaceholder())
				return e
			},
			dc: func() *distill.DistilledContext {
				return &distill.DistilledContext{
					ModuleName: "Diagrams",
					Agenda:     []string{"One", "Two", "Three"},
					Slides: []distill.Slide{
						{
							Title:   "Lifecycle",
							Tag:     "ch01",
							Diagram: &distill.Diagram{Source: "flowchart LR\n  W --> X", Alt: "W leads to X.", Caption: "Missing placeholder."},
						},
					},
				}
			},
			wantErr: "no picture placeholder",
		},
		{
			name:   "bullets-only deck renders fine against a template whose unused Diagram layout is broken",
			script: func(string) string { return "" },
			templateEntries: func() map[string][]byte {
				e := diagramTemplateEntries()
				e["ppt/slides/slide9.xml"] = []byte(diagramSlideXMLNoPicPlaceholder())
				return e
			},
			dc: func() *distill.DistilledContext {
				return &distill.DistilledContext{
					ModuleName: "Diagrams",
					Agenda:     []string{"One", "Two", "Three"},
					Slides: []distill.Slide{
						{Title: "Bullets Only", Content: "bullet", Tag: "ch01"},
					},
				}
			},
			verify: verifyBulletsOnlyDeckIgnoresBrokenDiagramLayout,
		},
		{
			name:            "content and diagram slides interleaved keep deck order",
			script:          mmdcCopyFixtureScript,
			templateEntries: diagramTemplateEntries,
			dc: func() *distill.DistilledContext {
				return &distill.DistilledContext{
					ModuleName: "Diagrams",
					Agenda:     []string{"One", "Two", "Three"},
					Slides: []distill.Slide{
						{Title: "C1", Content: "bullet", Tag: "ch01"},
						{Title: "D1", Tag: "ch01", Diagram: &distill.Diagram{Source: "flowchart LR\n  I1 --> I2", Alt: "I1 leads to I2.", Caption: "First interleaved diagram."}},
						{Title: "C2", Content: "bullet", Tag: "ch01"},
						{Title: "D2", Tag: "ch01", Diagram: &distill.Diagram{Source: "flowchart LR\n  I3 --> I4", Alt: "I3 leads to I4.", Caption: "Second interleaved diagram."}},
					},
				}
			},
			verify: verifyMixedDeckSlideOrder,
		},
		{
			name:            "template's sldId elements have r:id before id",
			script:          mmdcCopyFixtureScript,
			templateEntries: diagramTemplateEntriesWithReversedSldIDAttrOrder,
			dc: func() *distill.DistilledContext {
				return &distill.DistilledContext{
					ModuleName: "Diagrams",
					Agenda:     []string{"One", "Two", "Three"},
					Slides: []distill.Slide{
						{Title: "Bullets", Content: "bullet", Tag: "ch01"},
						{Title: "Reversed Order Diagram", Tag: "ch01", Diagram: &distill.Diagram{Source: "flowchart LR\n  RevOrd1 --> RevOrd2", Alt: "RevOrd1 leads to RevOrd2.", Caption: "Attribute order shouldn't matter."}},
					},
				}
			},
			verify: verifyReversedSldIDAttrOrderRenders,
		},
		{
			name:            "template's sldId elements have r:id before id, with an unused prototype removed and a diagram cloned",
			script:          mmdcCopyFixtureScript,
			templateEntries: diagramTemplateEntriesWithReversedSldIDAttrOrder,
			dc: func() *distill.DistilledContext {
				return &distill.DistilledContext{
					ModuleName: "Diagrams",
					Agenda:     []string{"One", "Two", "Three"},
					Slides: []distill.Slide{
						{Title: "First", Tag: "ch01", Diagram: &distill.Diagram{Source: "flowchart LR\n  RevOrd3 --> RevOrd4", Alt: "RevOrd3 leads to RevOrd4.", Caption: "First diagram."}},
						{Title: "Second", Tag: "ch01", Diagram: &distill.Diagram{Source: "flowchart LR\n  RevOrd5 --> RevOrd6", Alt: "RevOrd5 leads to RevOrd6.", Caption: "Second diagram."}},
					},
				}
			},
			verify: verifyReversedSldIDAttrOrderRemovalAndClone,
		},
		{
			name:            "[Content_Types].xml Override for removed prototype has ContentType before PartName",
			script:          mmdcCopyFixtureScript,
			templateEntries: diagramTemplateEntriesWithReversedOverrideAttrOrder,
			dc: func() *distill.DistilledContext {
				return &distill.DistilledContext{
					ModuleName: "Diagrams",
					Agenda:     []string{"One", "Two", "Three"},
					Slides: []distill.Slide{
						{Title: "First", Tag: "ch01", Diagram: &distill.Diagram{Source: "flowchart LR\n  Ov1 --> Ov2", Alt: "Ov1 leads to Ov2.", Caption: "First diagram."}},
						{Title: "Second", Tag: "ch01", Diagram: &distill.Diagram{Source: "flowchart LR\n  Ov3 --> Ov4", Alt: "Ov3 leads to Ov4.", Caption: "Second diagram."}},
					},
				}
			},
			verify: verifyReversedOverrideAttrOrderCleanup,
		},
		{
			name:            "diagram alt text and caption containing template-action-like syntax",
			script:          mmdcCopyFixtureScript,
			templateEntries: diagramTemplateEntries,
			dc: func() *distill.DistilledContext {
				return &distill.DistilledContext{
					ModuleName: "Diagrams",
					Agenda:     []string{"One", "Two", "Three"},
					Slides: []distill.Slide{
						{
							Title: "Templating",
							Tag:   "ch01",
							Diagram: &distill.Diagram{
								Source:  "flowchart LR\n  TplA --> TplB",
								Alt:     "The client calls {{.Endpoint}} on the API.",
								Caption: "Uses {{ curly braces }} in prose.",
							},
						},
					},
				}
			},
			verify: verifyTemplateActionLikeTextIsPreserved,
		},
	}
}

func verifyRenderFailureFallback(t *testing.T, dir string, out map[string][]byte) {
	t.Helper()
	diagram := string(out["ppt/slides/slide9.xml"])
	mustContainAll(t, "diagram slide fallback", diagram, `<a:t>Lifecycle</a:t>`, `<a:t>A short pipeline.</a:t>`)
	if strings.Contains(diagram, "<p:pic>") {
		t.Fatalf("expected no <p:pic> when mmdc render fails: %q", diagram)
	}
	if _, ok := out["ppt/media/diagram1.png"]; ok {
		t.Fatal("expected no media part when mmdc render fails")
	}
}

func verifyTwoDiagramsInOneDeck(t *testing.T, dir string, out map[string][]byte) {
	t.Helper()
	first := string(out["ppt/slides/slide9.xml"])
	mustContainAll(t, "first diagram slide", first, `<a:t>First</a:t>`, `<a:t>First diagram.</a:t>`, `<p:pic>`)
	second := string(out["ppt/slides/slide10.xml"])
	mustContainAll(t, "second diagram slide", second, `<a:t>Second</a:t>`, `<a:t>Second diagram.</a:t>`, `<p:pic>`)
	if _, ok := out["ppt/media/diagram1.png"]; !ok {
		t.Fatal("expected first diagram's media part")
	}
	if _, ok := out["ppt/media/diagram2.png"]; !ok {
		t.Fatal("expected second diagram's media part")
	}
}

func verifyMediaNameCollision(t *testing.T, dir string, out map[string][]byte) {
	t.Helper()
	if got := string(out["ppt/media/diagram1.png"]); got != existingTemplateAsset {
		t.Fatalf("template's own diagram1.png was overwritten: got %q, want unchanged %q", got, existingTemplateAsset)
	}
	if _, ok := out["ppt/media/diagram2.png"]; !ok {
		t.Fatal("expected the new diagram to be written as diagram2.png, since diagram1.png was already taken")
	}
	mustContainAll(t, "diagram slide rels", string(out["ppt/slides/_rels/slide9.xml.rels"]), `Target="../media/diagram2.png"`)
}

func verifySectionCleanup(t *testing.T, dir string, out map[string][]byte) {
	t.Helper()
	pres := string(out["ppt/presentation.xml"])
	if strings.Contains(pres, `<p14:sldId id="257"`) {
		t.Fatalf("dangling reference to the removed Content prototype's sldId survived: %q", pres)
	}
	if strings.Contains(pres, `name="Legacy"`) {
		t.Fatalf("the now-empty \"Legacy\" section should have been dropped entirely: %q", pres)
	}
}

func verifyDuplicateLayoutCleanup(t *testing.T, dir string, out map[string][]byte) {
	t.Helper()
	var slideParts []string
	for name := range out {
		if strings.HasPrefix(name, "ppt/slides/slide") && strings.HasSuffix(name, ".xml") {
			slideParts = append(slideParts, name)
		}
	}
	if len(slideParts) != 3 {
		t.Fatalf("got %d slide parts %v, want 3 (title, agenda, one diagram)", len(slideParts), slideParts)
	}
	var foundDiagram bool
	for _, name := range slideParts {
		if strings.Contains(string(out[name]), `<a:t>Duplicate Layout</a:t>`) {
			foundDiagram = true
		}
	}
	if !foundDiagram {
		t.Fatalf("no surviving slide part contains the deck's diagram title: %v", slideParts)
	}
}

// betweenFirst returns the substring of s between the first occurrence of open and the following
// occurrence of closeMarker, and whether both were found.
func betweenFirst(s, open, closeMarker string) (string, bool) {
	_, after, ok := strings.Cut(s, open)
	if !ok {
		return "", false
	}
	rest := after
	before, _, ok := strings.Cut(rest, closeMarker)
	if !ok {
		return "", false
	}
	return before, true
}

// sldIDOrder returns the r:id values from presXML's <p:sldIdLst>, in document order.
func sldIDOrder(presXML string) []string {
	var rIDs []string
	for _, part := range strings.Split(presXML, "<p:sldId ")[1:] {
		if rID, ok := betweenFirst(part, `r:id="`, `"`); ok {
			rIDs = append(rIDs, rID)
		}
	}
	return rIDs
}

// relTarget returns the Target attribute of the <Relationship Id="rID" .../> in relsXML.
func relTarget(relsXML, rID string) string {
	idx := strings.Index(relsXML, `Id="`+rID+`"`)
	if idx == -1 {
		return ""
	}
	target, _ := betweenFirst(relsXML[idx:], `Target="`, `"`)
	return target
}

// firstTitleText returns the text of the first <a:t> run in slideXML — every fixture slide in this
// file puts the title placeholder's run first.
func firstTitleText(slideXML string) string {
	text, _ := betweenFirst(slideXML, "<a:t>", "</a:t>")
	return text
}

func verifyBulletsOnlyDeckIgnoresBrokenDiagramLayout(t *testing.T, dir string, out map[string][]byte) {
	t.Helper()
	var found bool
	for name, data := range out {
		if strings.HasPrefix(name, "ppt/slides/slide") && strings.HasSuffix(name, ".xml") && strings.Contains(string(data), `<a:t>Bullets Only</a:t>`) {
			found = true
		}
	}
	if !found {
		t.Fatal("no slide contains the deck's content title")
	}
}

func verifyReversedSldIDAttrOrderRenders(t *testing.T, dir string, out map[string][]byte) {
	t.Helper()
	pres := string(out["ppt/presentation.xml"])
	if got := strings.Count(pres, "<p:sldId "); got != 4 {
		t.Fatalf("got %d sldId entries, want 4: %q", got, pres)
	}
	var foundBullets, foundDiagram bool
	for name, data := range out {
		if !strings.HasPrefix(name, "ppt/slides/slide") || !strings.HasSuffix(name, ".xml") {
			continue
		}
		s := string(data)
		if strings.Contains(s, `<a:t>Bullets</a:t>`) {
			foundBullets = true
		}
		if strings.Contains(s, `<a:t>Reversed Order Diagram</a:t>`) {
			foundDiagram = true
		}
	}
	if !foundBullets || !foundDiagram {
		t.Fatalf("missing expected slide content: foundBullets=%v foundDiagram=%v", foundBullets, foundDiagram)
	}
}

// verifyReversedSldIDAttrOrderRemovalAndClone exercises removeSlide's dangling-relationship
// cleanup and maxSldID's non-collision guarantee specifically under reversed sldId attribute
// order: the deck here is diagram-only (forcing the unused Content prototype's removal) with two
// diagrams (forcing a clone, which calls maxSldID to pick the new sldId).
func verifyReversedSldIDAttrOrderRemovalAndClone(t *testing.T, dir string, out map[string][]byte) {
	t.Helper()
	rels := string(out["ppt/_rels/presentation.xml.rels"])
	if strings.Contains(rels, `Id="rId3"`) {
		t.Fatalf("removed Content prototype's presentation relationship (rId3) survived: %q", rels)
	}

	pres := string(out["ppt/presentation.xml"])
	var ids []string
	for _, part := range strings.Split(pres, "<p:sldId ")[1:] {
		// Leading space prepended so id="..." is always preceded by whitespace regardless of
		// whether it's the first or second attribute — the same distinction from "r:id=" that
		// reSldIDGlobal's own "\sid=" requires in production code (see its doc comment).
		if id, ok := betweenFirst(" "+part, ` id="`, `"`); ok {
			ids = append(ids, id)
		}
	}
	if len(ids) != 4 {
		t.Fatalf("got %d sldId entries %v, want 4 (title, agenda, two diagrams)", len(ids), ids)
	}
	seen := make(map[string]bool, len(ids))
	for _, id := range ids {
		if seen[id] {
			t.Fatalf("duplicate sldId %q in %v", id, ids)
		}
		seen[id] = true
	}
}

func verifyReversedOverrideAttrOrderCleanup(t *testing.T, dir string, out map[string][]byte) {
	t.Helper()
	contentTypes := string(out["[Content_Types].xml"])
	if strings.Contains(contentTypes, `PartName="/ppt/slides/slide2.xml"`) {
		t.Fatalf("removed Content prototype's Override (ContentType before PartName) survived: %q", contentTypes)
	}
}

func verifyTemplateActionLikeTextIsPreserved(t *testing.T, dir string, out map[string][]byte) {
	t.Helper()
	diagram := string(out["ppt/slides/slide9.xml"])
	mustContainAll(t, "diagram slide", diagram,
		`descr="The client calls &#123;&#123;.Endpoint&#125;&#125; on the API."`,
		`<a:t>Uses &#123;&#123; curly braces &#125;&#125; in prose.</a:t>`,
	)
	if strings.Contains(diagram, "{{") {
		t.Fatalf("literal \"{{\" survived into the output XML, which writeEntry parses as a Go template action: %q", diagram)
	}
}

func verifyMixedDeckSlideOrder(t *testing.T, dir string, out map[string][]byte) {
	t.Helper()
	pres := string(out["ppt/presentation.xml"])
	rels := string(out["ppt/_rels/presentation.xml.rels"])
	rIDs := sldIDOrder(pres)
	if len(rIDs) != 6 {
		t.Fatalf("sldIdLst has %d entries %v, want 6 (title, agenda, C1, D1, C2, D2)", len(rIDs), rIDs)
	}
	titles := make([]string, 0, len(rIDs)-2)
	for _, rID := range rIDs[2:] {
		target := relTarget(rels, rID)
		if target == "" {
			t.Fatalf("no relationship target for %q", rID)
		}
		titles = append(titles, firstTitleText(string(out["ppt/"+target])))
	}
	if got, want := strings.Join(titles, ","), "C1,D1,C2,D2"; got != want {
		t.Fatalf("slide order = %q, want %q", got, want)
	}
}

func TestRender_MermaidDiagramMmdcScenarios(t *testing.T) {
	for _, tc := range mermaidDiagramMmdcScenarios() {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			fixture := filepath.Join(dir, "fixture.png")
			writePNGFixture(t, fixture)
			stubMmdc(t, tc.script(fixture))

			templatePath := filepath.Join(dir, "template.pptx")
			outputPath := filepath.Join(dir, "out.pptx")
			if err := writeZip(templatePath, tc.templateEntries()); err != nil {
				t.Fatal(err)
			}
			warnings, err := pptx.Render(templatePath, tc.dc(), "", nil, outputPath)
			if tc.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
					t.Fatalf("err=%v, want substring %q", err, tc.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatalf("render: %v", err)
			}
			if len(warnings) != tc.wantWarnings {
				t.Fatalf("got %d warnings, want %d: %v", len(warnings), tc.wantWarnings, warnings)
			}
			out, err := readZip(outputPath)
			if err != nil {
				t.Fatal(err)
			}
			tc.verify(t, dir, out)
		})
	}
}

// TestRender_RealTemplate is a justified exception to the single-table-function convention
// above: it exercises the full pipeline against the actual PowerPoint-authored template checked
// into testdata, which has richer markup (extLst, notesSlides, media, etc.) than the minimal
// synthetic fixtures TestRender builds, and needs its own multi-part verification that doesn't
// reduce to a simple wantErr/errLike/verify-closure table entry.
func TestRender_RealTemplate(t *testing.T) {
	t.Parallel()

	dc := sampleContext()
	dir := t.TempDir()
	outputPath := filepath.Join(dir, "out.pptx")

	if _, err := pptx.Render("testdata/template.pptx", dc, "Test University", nil, outputPath); err != nil {
		t.Fatalf("render: %v", err)
	}

	outEntries, err := readZip(outputPath)
	if err != nil {
		t.Fatal(err)
	}

	for _, name := range []string{"ppt/slides/slide3.xml", "ppt/slides/slide4.xml", "ppt/slides/slide5.xml"} {
		if _, ok := outEntries[name]; !ok {
			t.Fatalf("expected generated slide part %q in output", name)
		}
	}
	pres := string(outEntries["ppt/presentation.xml"])
	if strings.Count(pres, "<p:sldId ") != 5 {
		t.Fatalf("expected 5 sldId entries (title+agenda+3 content), got: %q", pres)
	}

	// The real template already has a <p:extLst> (sldGuideLst) — sections must merge into it
	// rather than duplicate the element, and it must still be well-formed (exactly one open/close
	// pair) afterward.
	if got := strings.Count(pres, "<p:extLst>"); got != 1 {
		t.Fatalf("expected exactly 1 <p:extLst>, got %d: %q", got, pres)
	}
	mustContainAll(t, "presentation.xml", pres, "p15:sldGuideLst", "<p14:sectionLst", `<p14:section name="Introduction"`)

	// Every picture in a slide layout should be marked decorative (empty descr), since they're
	// template chrome (logos, background graphics) identical on every generated slide.
	for _, name := range []string{"ppt/slideLayouts/slideLayout1.xml", "ppt/slideLayouts/slideLayout2.xml", "ppt/slideLayouts/slideLayout3.xml"} {
		layout, ok := outEntries[name]
		if !ok {
			continue
		}
		picCount := strings.Count(string(layout), "<p:pic>")
		descrCount := strings.Count(string(layout), `descr=""`)
		if picCount > 0 && descrCount != picCount {
			t.Fatalf("%s: %d pictures but only %d marked decorative", name, picCount, descrCount)
		}
	}

	// Every placeholder setPlaceholderBullets populated with generated text must declare
	// <a:normAutofit/> on its own bodyPr. This testdata template's layouts (unlike the real
	// course template ensureNormAutofit's doc comment describes) don't declare normAutofit at
	// all, so its presence here can only have come from the generator itself — the strongest
	// possible version of this assertion, independent of what any given template's layouts do.
	for _, name := range []string{"ppt/slides/slide3.xml", "ppt/slides/slide4.xml", "ppt/slides/slide5.xml"} {
		slide := string(outEntries[name])
		bodyPrCount := strings.Count(slide, "<a:bodyPr")
		autofitCount := strings.Count(slide, "<a:normAutofit/>")
		if autofitCount != bodyPrCount {
			t.Fatalf("%s: %d bodyPr but only %d with normAutofit", name, bodyPrCount, autofitCount)
		}
	}

	// This real template's viewProps.xml declares lastView="sldMasterView" (its author's last
	// save was in Slide Master view) — Render must force it to "sldView" so a generated deck
	// opens straight to slide 1 in Normal view instead of inheriting the template author's
	// editing view.
	mustContainAll(t, "viewProps.xml", string(outEntries["ppt/viewProps.xml"]), `lastView="sldView"`)
	if strings.Contains(string(outEntries["ppt/viewProps.xml"]), "sldMasterView") {
		t.Fatal("viewProps.xml still declares sldMasterView")
	}
}

// TestRender_AutofitScalePerSlide is the ch01_slides.pptx regression: duplicateContentSlides
// builds each duplicated content slide from the *previous* slide's already-rendered bytes, not a
// pristine copy of the prototype each time — a real generated deck was observed with every single
// content slide sharing the exact same fontScale, because ensureNormAutofit treated the previous
// slide's own already-present normAutofit as "an explicit choice, leave it alone" the same way it
// correctly treats a genuine author noAutofit/spAutoFit choice, silently discarding every slide
// after the first's own computed scale. Needs the real testdata template (unlike most of
// TestRender's table, which uses baseTemplateEntries — a synthetic template with no placeholder
// geometry at all, so contentBodyGeometry can never succeed against it and no scale is ever
// computed to discard in the first place).
func TestRender_AutofitScalePerSlide(t *testing.T) {
	t.Parallel()

	longBullet := "A moderately long bullet point that takes real horizontal room on the slide.\n"
	dc := &distill.DistilledContext{
		SourceID:   "src01",
		Book:       "Systems Programming",
		ModuleName: "Module 3",
		Agenda:     []string{"Topic A", "Topic B", "Topic C"},
		Slides: []distill.Slide{
			{Title: "Short", Content: "One short point", Tag: "ch1"},
			{Title: "Long", Content: strings.TrimSuffix(strings.Repeat(longBullet, 14), "\n"), Tag: "ch1"},
		},
	}

	dir := t.TempDir()
	outputPath := filepath.Join(dir, "out.pptx")
	if _, err := pptx.Render("testdata/template.pptx", dc, "Test University", nil, outputPath); err != nil {
		t.Fatalf("render: %v", err)
	}
	outEntries, err := readZip(outputPath)
	if err != nil {
		t.Fatal(err)
	}

	short := string(outEntries["ppt/slides/slide3.xml"])
	long := string(outEntries["ppt/slides/slide4.xml"])
	if strings.Contains(short, "fontScale=") {
		t.Fatalf("short slide's content shouldn't need an explicit autofit scale: %s", short)
	}
	if !strings.Contains(long, `fontScale="`) {
		t.Fatalf("long slide's content should get its own explicit autofit scale: %s", long)
	}
}

func writeZip(path string, entries map[string][]byte) error {
	f, err := os.Create(path)
	if err != nil {
		return err
	}
	defer f.Close()

	zw := zip.NewWriter(f)
	for name, body := range entries {
		w, err := zw.Create(name)
		if err != nil {
			return err
		}
		if _, err := w.Write(body); err != nil {
			return err
		}
	}
	return zw.Close()
}

// zipBytesWithCorruptEntry builds a zip archive (uncompressed, Store method, for predictable
// byte layout) from entries, then flips one byte inside targetEntry's stored data — without
// updating its CRC-32 header field — so the archive still parses (valid central directory,
// correct sizes) but the corrupted entry fails its CRC check on read. Exercises the
// io.ReadAll(rc) error branches in readParts/extractDocumentXML, which a syntactically-invalid
// zip can't reach (that fails earlier, at zip.NewReader itself).
// zipBytesWithCorruptEntry panics on failure rather than taking a *testing.T: it's called while
// building table-test fixtures, outside any subtest's closure.
func zipBytesWithCorruptEntry(entries map[string][]byte, targetEntry string) []byte {
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	for name, body := range entries {
		w, err := zw.CreateHeader(&zip.FileHeader{Name: name, Method: zip.Store})
		if err != nil {
			panic(err)
		}
		if _, err := w.Write(body); err != nil {
			panic(err)
		}
	}
	if err := zw.Close(); err != nil {
		panic(err)
	}
	data := buf.Bytes()

	body, ok := entries[targetEntry]
	if !ok {
		panic(fmt.Sprintf("entry %q not found in built zip", targetEntry))
	}
	// Store method means the entry's bytes appear verbatim right after its local file header;
	// locate them by content and flip the first byte, without touching the header's CRC-32
	// field, so the archive still parses but this entry fails its checksum on read.
	idx := bytes.Index(data, body)
	if idx == -1 {
		panic(fmt.Sprintf("could not locate raw bytes of entry %q to corrupt", targetEntry))
	}
	data[idx] ^= 0xFF
	return data
}

func readZip(path string) (map[string][]byte, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	zr, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	if err != nil {
		return nil, err
	}
	out := make(map[string][]byte, len(zr.File))
	for _, file := range zr.File {
		rc, err := file.Open()
		if err != nil {
			return nil, err
		}
		body, err := io.ReadAll(rc)
		if closeErr := rc.Close(); closeErr != nil {
			return nil, closeErr
		}
		if err != nil {
			return nil, err
		}
		out[file.Name] = body
	}
	return out, nil
}

// renderRealTemplate renders dc against testdata/template.pptx (optionally patched by patch) and
// returns the output archive's parts.
func renderRealTemplate(t *testing.T, dc *distill.DistilledContext, patch func(map[string][]byte)) map[string][]byte {
	t.Helper()
	dir := t.TempDir()
	templatePath := "testdata/template.pptx"
	if patch != nil {
		entries, err := readZip(templatePath)
		if err != nil {
			t.Fatal(err)
		}
		patch(entries)
		templatePath = filepath.Join(dir, "template.pptx")
		if err := writeZip(templatePath, entries); err != nil {
			t.Fatal(err)
		}
	}
	outputPath := filepath.Join(dir, "out.pptx")
	if _, err := pptx.Render(templatePath, dc, "Test University", nil, outputPath); err != nil {
		t.Fatalf("render: %v", err)
	}
	out, err := readZip(outputPath)
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func contextWithSlides(slides ...distill.Slide) *distill.DistilledContext {
	return &distill.DistilledContext{
		SourceID:   "src01",
		ModuleName: "Module 3",
		Agenda:     []string{"Topic A", "Topic B", "Topic C"},
		Slides:     slides,
	}
}

// TestRender_NoSharedNotesSlide: a template whose Content slide carries a notesSlide must not
// have that one notesSlide part referenced by every cloned slide — PowerPoint flags the file as
// corrupt and offers repair.
func TestRender_NoSharedNotesSlide(t *testing.T) {
	t.Parallel()

	withNotes := func(entries map[string][]byte) {
		const rels = "ppt/slides/_rels/slide3.xml.rels"
		entries[rels] = bytes.Replace(entries[rels], []byte("</Relationships>"),
			[]byte(`<Relationship Id="rId9" Type="http://schemas.openxmlformats.org/officeDocument/2006/relationships/notesSlide" Target="../notesSlides/notesSlide3.xml"/></Relationships>`), 1)
		entries["ppt/notesSlides/notesSlide3.xml"] = entries["ppt/notesSlides/notesSlide1.xml"]
		entries["ppt/notesSlides/_rels/notesSlide3.xml.rels"] = bytes.ReplaceAll(entries["ppt/notesSlides/_rels/notesSlide1.xml.rels"], []byte("slide1.xml"), []byte("slide3.xml"))
	}
	dc := contextWithSlides(
		distill.Slide{Title: "One", Content: "a", Tag: "ch1"},
		distill.Slide{Title: "Two", Content: "b", Tag: "ch1"},
		distill.Slide{Title: "Three", Content: "c", Tag: "ch1"},
	)
	out := renderRealTemplate(t, dc, withNotes)

	refs := map[string][]string{}
	for name, body := range out {
		if !strings.HasPrefix(name, "ppt/slides/_rels/") {
			continue
		}
		for _, m := range regexp.MustCompile(`Target="([^"]*notesSlides/[^"]+)"`).FindAllStringSubmatch(string(body), -1) {
			refs[m[1]] = append(refs[m[1]], name)
		}
	}
	for target, users := range refs {
		if len(users) > 1 {
			t.Errorf("notesSlide %q is shared by %v", target, users)
		}
	}
}

func TestRender_ContentKinds(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name      string
		slide     distill.Slide
		wantAll   []string
		wantNone  []string
		wantExtOK bool // every <a:ext> in the slide has non-zero cx and cy
	}{
		{
			name:     "numbered list renders as auto-numbered paragraphs",
			slide:    distill.Slide{Title: "Steps", Content: "1. compile\n2. link\n3. run", Tag: "ch1"},
			wantAll:  []string{`<a:buAutoNum type="arabicPeriod"/>`, "<a:t>compile</a:t>", "<a:t>link</a:t>", "<a:t>run</a:t>"},
			wantNone: []string{"1. compile"},
		},
		{
			name:    "numbered list not starting at 1 keeps its start",
			slide:   distill.Slide{Title: "Steps", Content: "3. third\n4. fourth", Tag: "ch1"},
			wantAll: []string{`<a:buAutoNum type="arabicPeriod" startAt="3"/>`},
		},
		{
			name:     "bold markers mixed with inline code",
			slide:    distill.Slide{Title: "T", Content: "**`Option`/`Result`:** values\n__Dunder__ text\n**bold** and `**not bold**`", Tag: "ch1"},
			wantAll:  []string{`b="1"`, "<a:t>Option</a:t>", "<a:t>Dunder</a:t>", "<a:t>**not bold**</a:t>"},
			wantNone: []string{"<a:t>__", "<a:t>**`", "`Option`"},
		},
		{
			name:     "title inline code drops the backticks",
			slide:    distill.Slide{Title: "The `malloc` family", Content: "x", Tag: "ch1"},
			wantAll:  []string{"<a:t>The </a:t>", "<a:t>malloc</a:t>", "<a:t> family</a:t>"},
			wantNone: []string{"`"},
		},
		{
			name:    "code only slide",
			slide:   distill.Slide{Title: "Code", Code: "#include <stdio.h>\n\nint main(void) {\n    puts(\"hi\");\n}", Tag: "ch1"},
			wantAll: []string{`typeface="Consolas"`, "<a:t>#include &lt;stdio.h&gt;</a:t>", `<a:t>    puts("hi");</a:t>`, "F2F2F2"},
		},
		{
			name:    "bullets plus code shrinks the placeholder with all four xfrm values",
			slide:   distill.Slide{Title: "Both", Content: "intro line", Code: "int x = 1;\nint y = 2;", Tag: "ch1"},
			wantAll: []string{`<a:off x="353171" y="1278968"/>`, "<a:t>intro line</a:t>", "<a:t>int x = 1;</a:t>", `typeface="Consolas"`},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			out := renderRealTemplate(t, contextWithSlides(tt.slide), nil)
			slideXML := string(out["ppt/slides/slide3.xml"])
			mustContainAll(t, "slide3.xml", slideXML, tt.wantAll...)
			for _, bad := range tt.wantNone {
				if strings.Contains(slideXML, bad) {
					t.Errorf("slide3.xml unexpectedly contains %q:\n%s", bad, slideXML)
				}
			}
			// The spTree group's own (0,0) extent is by design; every shape's must be non-zero.
			shapes := regexp.MustCompile(`(?s)<p:grpSpPr>.*?</p:grpSpPr>`).ReplaceAllString(slideXML, "")
			for _, m := range regexp.MustCompile(`<a:ext cx="(\d+)" cy="(\d+)"/>`).FindAllStringSubmatch(shapes, -1) {
				if m[1] == "0" || m[2] == "0" {
					t.Errorf("zero-sized shape extent %v in:\n%s", m[0], slideXML)
				}
			}
		})
	}
}

// TestRender_NoStoredEntriesWithDataDescriptor: archive/zip streams every entry with a data
// descriptor, which is invalid for Stored entries (LibreOffice refuses to load the file); the
// real template carries Stored entries whose method must not be carried over.
func TestRender_NoStoredEntriesWithDataDescriptor(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	outputPath := filepath.Join(dir, "out.pptx")
	if _, err := pptx.Render("testdata/template.pptx", sampleContext(), "Test University", nil, outputPath); err != nil {
		t.Fatalf("render: %v", err)
	}
	zr, err := zip.OpenReader(outputPath)
	if err != nil {
		t.Fatal(err)
	}
	defer zr.Close()
	for _, f := range zr.File {
		if f.Method == zip.Store && f.Flags&0x8 != 0 {
			t.Errorf("entry %q is Stored with a data descriptor", f.Name)
		}
	}
}

// TestRender_AgendaNumberedItemsHaveNoLiteralPrefix: an agenda item written "1. Topic" renders as
// plain "Topic" and still counts as one agenda item toward the 3-8 limit.
func TestRender_AgendaNumberedItemsHaveNoLiteralPrefix(t *testing.T) {
	t.Parallel()

	dc := contextWithSlides(distill.Slide{Title: "T", Content: "x", Tag: "ch1"})
	dc.Agenda = []string{"1. Basics", "2) Pointers", "3. Memory"}
	out := renderRealTemplate(t, dc, nil)
	var all strings.Builder
	for name, data := range out {
		if strings.HasPrefix(name, "ppt/slides/slide") && strings.HasSuffix(name, ".xml") {
			all.Write(data)
		}
	}
	mustContainAll(t, "slides", all.String(), "<a:t>Basics</a:t>", "<a:t>Pointers</a:t>", "<a:t>Memory</a:t>")
	for _, bad := range []string{"1. Basics", "2) Pointers", "3. Memory"} {
		if strings.Contains(all.String(), bad) {
			t.Errorf("slides unexpectedly contain literal %q", bad)
		}
	}
}

// TestRender_InvalidXMLCharactersAreDropped: control characters (form feed, ANSI escape) in any
// user text must not make the slide XML unparseable.
func TestRender_InvalidXMLCharactersAreDropped(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name  string
		slide distill.Slide
	}{
		{name: "code", slide: distill.Slide{Title: "Code", Code: "int a;\x0c\nputs(\"\x1b[31mred\x1b[0m\");\x00", Tag: "ch1"}},
		{name: "bullets and title", slide: distill.Slide{Title: "T\x0citle", Content: "a\x1b[1mb\x0bc\ufffe", Tag: "ch1"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			out := renderRealTemplate(t, contextWithSlides(tt.slide), nil)
			slide := out["ppt/slides/slide3.xml"]
			dec := xml.NewDecoder(bytes.NewReader(slide))
			for {
				if _, err := dec.Token(); err != nil {
					if errors.Is(err, io.EOF) {
						break
					}
					t.Fatalf("slide3.xml is not well-formed XML: %v", err)
				}
			}
			for _, bad := range []string{"\x0c", "\x1b", "\x00", "\x0b"} {
				if bytes.Contains(slide, []byte(bad)) {
					t.Errorf("slide3.xml still contains %q", bad)
				}
			}
			if tt.name == "code" {
				mustContainAll(t, "slide3.xml", string(slide), "[31mred[0m")
			}
		})
	}
}

// TestRender_CodeTooLongNamesSlide: code that cannot fit even at the minimum font and tightest
// spacing fails Render with an error naming the slide.
func TestRender_CodeTooLongNamesSlide(t *testing.T) {
	t.Parallel()

	slide := distill.Slide{Title: "Huge listing", Code: strings.Repeat("int a;\n", 200), Tag: "ch1"}
	_, err := pptx.Render("testdata/template.pptx", contextWithSlides(slide), "Test University", nil, filepath.Join(t.TempDir(), "out.pptx"))
	if err == nil {
		t.Fatal("expected an error for code that does not fit")
	}
	for _, want := range []string{"slide 1", "Huge listing", "split it across slides"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error %q missing %q", err, want)
		}
	}
}
