package pptx

import (
	"bytes"
	"fmt"
	"math"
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
// left for the bullet placeholder above it (0 when the slide has no bullets).
type codeLayout struct {
	bulletsH int
	codeY    int
	codeH    int
	fontPt   int
	lines    []string
}

// codeLines expands tabs and splits code into display lines.
func codeLines(code string) []string {
	code = strings.TrimRight(strings.ReplaceAll(strings.ReplaceAll(code, "\r\n", "\n"), "\t", strings.Repeat(" ", codeTabWidth)), "\n \t")
	return strings.Split(code, "\n")
}

// layoutCodeSlide places a code box in geom's body area beneath bullets: bullets keep what they
// need (bounded so the code keeps room for at least its preferred font size), the code box gets
// the rest, and its font is the largest whole-point size (10-20pt) at which the longest line fits
// the box width and all lines fit its height.
func layoutCodeSlide(bullets []bulletLine, code string, geom bodyGeometry) codeLayout {
	lines := codeLines(code)
	maxLen := 1
	for _, l := range lines {
		maxLen = max(maxLen, len([]rune(l)))
	}
	innerWPt := float64(geom.widthEMU-2*codeBoxInsetLREMU) / emuPerPoint
	fsW := innerWPt / (codeCharWidth * float64(maxLen))
	heightFor := func(fs float64) int {
		return int(float64(len(lines))*fs*codeLineHeight*emuPerPoint) + 2*codeBoxInsetTBEMU
	}

	l := codeLayout{lines: lines, codeY: geom.offYEMU}
	codeAvail := geom.heightEMU
	if len(bullets) > 0 {
		needed := int(bulletsHeightPt(bullets, geom, 1)*emuPerPoint) + 2*codeBoxInsetTBEMU
		wanted := heightFor(math.Min(math.Min(fsW, codeMaxFontPt), codePrefFontPt))
		l.bulletsH = max(geom.heightEMU/5, min(needed, geom.heightEMU-codeBoxGapEMU-wanted))
		l.codeY = geom.offYEMU + l.bulletsH + codeBoxGapEMU
		codeAvail = geom.heightEMU - l.bulletsH - codeBoxGapEMU
	}
	fsH := float64(codeAvail-2*codeBoxInsetTBEMU) / emuPerPoint / (float64(len(lines)) * codeLineHeight)
	fs := math.Floor(math.Min(math.Min(fsW, fsH), codeMaxFontPt))
	fs = math.Max(fs, codeMinFontPt)
	l.fontPt = int(fs)
	l.codeH = min(codeAvail, heightFor(fs))
	return l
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

var reSpPr = regexp.MustCompile(`(?s)<p:spPr\s*/>|<p:spPr>.*?</p:spPr>`)
var reXfrm = regexp.MustCompile(`(?s)<a:xfrm\b.*?</a:xfrm>`)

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
	var newSpPr string
	switch {
	case strings.HasSuffix(spPr, "/>"):
		newSpPr = "<p:spPr>" + xfrm + "</p:spPr>"
	case reXfrm.MatchString(spPr):
		newSpPr = reXfrm.ReplaceAllLiteralString(spPr, xfrm)
	default:
		newSpPr = strings.Replace(spPr, "<p:spPr>", "<p:spPr>"+xfrm, 1)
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
	const pPr = `<a:pPr marL="0" indent="0" algn="l"><a:lnSpc><a:spcPct val="100000"/></a:lnSpc><a:spcBef><a:spcPts val="0"/></a:spcBef><a:spcAft><a:spcPts val="0"/></a:spcAft><a:buNone/></a:pPr>`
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
