package pptx

import (
	"bytes"
	"fmt"
	"regexp"
	"strings"
)

// defaultBodyGeometry is the content body placeholder's box on a 12192000x6858000 slide, used for
// laying out a code box when the template's Content layout geometry can't be read.
var defaultBodyGeometry = bodyGeometry{
	offXEMU: 353171, offYEMU: 1278968,
	widthEMU: 11511595, heightEMU: 4404656,
	fontSizeHundredths: 3600, lineSpacePermille: 100000,
}

const (
	codeBoxInsetLREMU = 91440
	codeBoxInsetTBEMU = 45720
	codeBoxGapEMU     = 91440
	codeCharWidth     = 0.6 // monospace advance as a fraction of font size (Courier New; Consolas is narrower)
	codeLineHeight    = 1.2
	codeMinFontPt     = 10.0
	codePrefFontPt    = 14.0
	codeMaxFontPt     = 20.0
	codeTabWidth      = 4
)

// codeLayout is the computed geometry (EMU) and font size of a slide's code box, plus the height
// left for the bullet placeholder above it (0 when the slide has no bullets). lnSpcPct is the
// paragraph line spacing in percent (100 unless the code only fits by tightening it).
type codeLayout struct {
	bulletsH int
	codeY    int
	codeH    int
	fontPt   int
	lnSpcPct int
	lines    []string
}

// codeLines expands tabs and splits code into display lines.
func codeLines(code string) []string {
	code = strings.TrimRight(strings.ReplaceAll(strings.ReplaceAll(code, "\r\n", "\n"), "\t", strings.Repeat(" ", codeTabWidth)), "\n \t")
	return strings.Split(code, "\n")
}

// displayWidth is the number of monospace columns s occupies: East Asian wide and fullwidth
// runes take two.
func displayWidth(s string) int {
	n := 0
	for _, r := range s {
		n++
		if isWideRune(r) {
			n++
		}
	}
	return n
}

// wideRanges are approximate East Asian Wide/Fullwidth rune ranges (inclusive).
var wideRanges = [][2]rune{
	{0x1100, 0x115F}, {0x2E80, 0x303E}, {0x3041, 0x33FF}, {0x3400, 0x4DBF}, {0x4E00, 0x9FFF},
	{0xA000, 0xA4CF}, {0xAC00, 0xD7A3}, {0xF900, 0xFAFF}, {0xFE30, 0xFE6F}, {0xFF00, 0xFF60},
	{0xFFE0, 0xFFE6}, {0x1F300, 0x1F64F}, {0x1F900, 0x1F9FF}, {0x20000, 0x3FFFD},
}

// isWideRune reports whether r is an East Asian Wide or Fullwidth character (approximate).
func isWideRune(r rune) bool {
	for _, w := range wideRanges {
		if r >= w[0] && r <= w[1] {
			return true
		}
	}
	return false
}

// visualLines is how many rows lines occupy at font size fs once any line wider than the box
// wraps (the text box uses wrap="square").
func visualLines(lines []string, innerWPt, fs float64) int {
	perLine := max(1, int(innerWPt/(codeCharWidth*fs)))
	n := 0
	for _, l := range lines {
		n += max(1, (displayWidth(l)+perLine-1)/perLine)
	}
	return n
}

// layoutCodeSlide places a code box in geom's body area beneath bullets: bullets keep what they
// need (bounded so the code keeps room for at least its preferred font size), the code box gets
// the rest, and its font is the largest whole-point size (10-20pt) at which every line, counting
// wrapped rows, fits the box height. If even 10pt overflows, line spacing is tightened (down to
// 80%) before giving up with an error asking the author to split the code across slides.
func layoutCodeSlide(bullets []bulletLine, code string, geom bodyGeometry) (codeLayout, error) {
	lines := codeLines(code)
	innerWPt := float64(geom.widthEMU-2*codeBoxInsetLREMU) / emuPerPoint
	heightFor := func(fs float64, lnSpcPct int) int {
		rows := float64(visualLines(lines, innerWPt, fs))
		return int(rows*fs*codeLineHeight*float64(lnSpcPct)/100*emuPerPoint) + 2*codeBoxInsetTBEMU
	}

	l := codeLayout{lines: lines, codeY: geom.offYEMU, lnSpcPct: 100}
	codeAvail := geom.heightEMU
	if len(bullets) > 0 {
		needed := int(bulletsHeightPt(bullets, geom, 1)*emuPerPoint) + 2*codeBoxInsetTBEMU
		wanted := heightFor(codePrefFontPt, 100)
		l.bulletsH = max(geom.heightEMU/5, min(needed, geom.heightEMU-codeBoxGapEMU-wanted))
		l.codeY = geom.offYEMU + l.bulletsH + codeBoxGapEMU
		codeAvail = geom.heightEMU - l.bulletsH - codeBoxGapEMU
	}

	for _, pct := range []int{100, 90, 80} {
		for fs := codeMaxFontPt; fs >= codeMinFontPt; fs-- {
			if pct != 100 && fs != codeMinFontPt {
				continue // only tighten spacing once the font is already at its floor
			}
			if h := heightFor(fs, pct); h <= codeAvail {
				l.fontPt, l.lnSpcPct, l.codeH = int(fs), pct, h
				return l, nil
			}
		}
	}
	return codeLayout{}, fmt.Errorf("code block (%d lines) does not fit the slide at %gpt; split it across slides", len(lines), codeMinFontPt)
}

// placeholderShape returns the byte range of the <p:sp> shape holding <p:ph type="phType".../>.
func placeholderShape(slideXML []byte, phType string) (start, end int, err error) {
	phIdx := bytes.Index(slideXML, []byte(`<p:ph type="`+phType+`"`))
	if phIdx == -1 {
		return 0, 0, fmt.Errorf("no %q placeholder found", phType)
	}
	start = bytes.LastIndex(slideXML[:phIdx], []byte("<p:sp>"))
	if start == -1 {
		return 0, 0, fmt.Errorf("no enclosing <p:sp> for %q placeholder", phType)
	}
	rel := bytes.Index(slideXML[phIdx:], []byte("</p:sp>"))
	if rel == -1 {
		return 0, 0, fmt.Errorf("no closing </p:sp> for %q placeholder", phType)
	}
	return start, phIdx + rel + len("</p:sp>"), nil
}

// removePlaceholder deletes the shape holding the phType placeholder.
func removePlaceholder(slideXML []byte, phType string) ([]byte, error) {
	start, end, err := placeholderShape(slideXML, phType)
	if err != nil {
		return nil, err
	}
	return append(append([]byte(nil), slideXML[:start]...), slideXML[end:]...), nil
}

var (
	reSpPr     = regexp.MustCompile(`(?s)<p:spPr\b[^>]*/>|<p:spPr\b[^>]*>.*?</p:spPr>`)
	reSpPrOpen = regexp.MustCompile(`^<p:spPr\b[^>]*>`)
	reXfrm     = regexp.MustCompile(`(?s)<a:xfrm\b[^>]*/>|<a:xfrm\b.*?</a:xfrm>`)
)

// setPlaceholderXfrm overrides the phType placeholder's position and size on the slide. All four
// values are always written together: a partial xfrm (say only offset-y and height) leaves the
// other two at zero rather than inherited, producing a zero-width box.
func setPlaceholderXfrm(slideXML []byte, phType string, x, y, w, h int) ([]byte, error) {
	start, end, err := placeholderShape(slideXML, phType)
	if err != nil {
		return nil, err
	}
	block := slideXML[start:end]
	xfrm := fmt.Sprintf(`<a:xfrm><a:off x="%d" y="%d"/><a:ext cx="%d" cy="%d"/></a:xfrm>`, x, y, w, h)
	loc := reSpPr.FindIndex(block)
	if loc == nil {
		return nil, fmt.Errorf("no <p:spPr> in %q placeholder shape", phType)
	}
	spPr := string(block[loc[0]:loc[1]])
	open := reSpPrOpen.FindString(spPr) // keeps any attributes on the element
	var newSpPr string
	switch {
	case strings.HasSuffix(open, "/>"):
		newSpPr = strings.TrimSuffix(open, "/>") + ">" + xfrm + "</p:spPr>"
	case reXfrm.MatchString(spPr):
		newSpPr = reXfrm.ReplaceAllLiteralString(spPr, xfrm)
	default:
		newSpPr = open + xfrm + strings.TrimPrefix(spPr, open)
	}
	out := append([]byte(nil), slideXML[:start+loc[0]]...)
	out = append(out, newSpPr...)
	out = append(out, slideXML[start+loc[1]:]...)
	return out, nil
}

// appendCodeBox adds a monospace, light-grey text box holding code to the slide's shape tree,
// one paragraph per line with indentation preserved.
func appendCodeBox(slideXML []byte, l codeLayout, geom bodyGeometry) ([]byte, error) {
	closeAt := bytes.LastIndex(slideXML, []byte("</p:spTree>"))
	if closeAt == -1 {
		return nil, fmt.Errorf("no </p:spTree> in slide")
	}
	sz := l.fontPt * 100
	var b strings.Builder
	fmt.Fprintf(&b, `<p:sp><p:nvSpPr><p:cNvPr id="%d" name="Code"/><p:cNvSpPr txBox="1"/><p:nvPr/></p:nvSpPr>`, maxCNvPrID(slideXML)+1)
	fmt.Fprintf(&b, `<p:spPr><a:xfrm><a:off x="%d" y="%d"/><a:ext cx="%d" cy="%d"/></a:xfrm><a:prstGeom prst="rect"><a:avLst/></a:prstGeom>`,
		geom.offXEMU, l.codeY, geom.widthEMU, l.codeH)
	b.WriteString(`<a:solidFill><a:srgbClr val="F2F2F2"/></a:solidFill><a:ln w="9525"><a:solidFill><a:srgbClr val="D9D9D9"/></a:solidFill></a:ln></p:spPr>`)
	fmt.Fprintf(&b, `<p:txBody><a:bodyPr wrap="square" lIns="%d" tIns="%d" rIns="%d" bIns="%d" rtlCol="0" anchor="t"><a:noAutofit/></a:bodyPr><a:lstStyle/>`,
		codeBoxInsetLREMU, codeBoxInsetTBEMU, codeBoxInsetLREMU, codeBoxInsetTBEMU)
	pPr := fmt.Sprintf(`<a:pPr marL="0" indent="0" algn="l"><a:lnSpc><a:spcPct val="%d"/></a:lnSpc><a:spcBef><a:spcPts val="0"/></a:spcBef><a:spcAft><a:spcPts val="0"/></a:spcAft><a:buNone/></a:pPr>`, l.lnSpcPct*1000)
	for _, line := range l.lines {
		if strings.TrimSpace(line) == "" {
			fmt.Fprintf(&b, `<a:p>%s<a:endParaRPr lang="en-US" sz="%d" dirty="0"><a:latin typeface="Consolas"/></a:endParaRPr></a:p>`, pPr, sz)
			continue
		}
		fmt.Fprintf(&b, `<a:p>%s<a:r><a:rPr lang="en-US" sz="%d" b="0" dirty="0"><a:solidFill><a:srgbClr val="1F1F1F"/></a:solidFill><a:latin typeface="Consolas"/><a:cs typeface="Consolas"/></a:rPr><a:t>%s</a:t></a:r></a:p>`,
			pPr, sz, xmlTextReplacer.Replace(line))
	}
	b.WriteString(`</p:txBody></p:sp>`)

	out := append([]byte(nil), slideXML[:closeAt]...)
	out = append(out, b.String()...)
	out = append(out, slideXML[closeAt:]...)
	return out, nil
}
