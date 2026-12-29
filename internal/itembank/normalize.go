package itembank

import (
	"fmt"
	"html"
	"regexp"
	"strconv"
	"strings"
)

// tagAttributes matches a tag's attributes: whitespace, then any run of
// characters other than < and >, quotes, or a quoted value. A quoted value may
// hold a ">" and a "<" that does not start a tag, comment or closing tag (not
// followed by a letter, "/" or "!"), as in alt="i < n"; a tag with a stray
// quote is not a tag. Go's regexp has no lookahead, so the character after the
// "<" is consumed.
const tagAttributes = `(?:\s(?:[^<>"']|"(?:[^"<]|<[^A-Za-z/!"<])*<?"|'(?:[^'<]|<[^A-Za-z/!'<])*<?')*)?`

// htmlTagPattern matches the shape of an HTML tag: an optional slash, a name of
// letters and digits, optional attributes (see tagAttributes) and an optional
// self-closing slash. A header name such as <stdio.h> does not match (the dot
// ends the name and is neither whitespace nor a closing bracket), and an
// unknown name such as <string> matches but is kept as text by
// htmlTagReplacement.
var htmlTagPattern = regexp.MustCompile(`(?s)</?([A-Za-z][A-Za-z0-9]*)` + tagAttributes + `/?>|<!--.*?-->`)

// Tag classes of the markup Canvas and the QTI writer produce.
var (
	// blockTags separate text: they become a space.
	blockTags = setOf("p", "div", "pre", "li", "ul", "ol", "tr", "table", "tbody", "thead", "blockquote", "hr", "h1", "h2", "h3", "h4", "h5", "h6")
	// inlineTags wrap text without separating it: they vanish.
	inlineTags = setOf("span", "b", "i", "em", "strong", "u", "a", "kbd", "samp", "var", "tt", "small", "mark", "font", "s", "del", "ins", "abbr", "cite", "q", "td", "th", "label")
)

func setOf(names ...string) map[string]bool {
	set := make(map[string]bool, len(names))
	for _, n := range names {
		set[n] = true
	}
	return set
}

var (
	// attributePattern matches one attribute of a tag, the value (if any) in
	// double, single or no quotes. Quoted values are consumed whole, so an
	// attribute name inside a value is never taken for an attribute.
	attributePattern = regexp.MustCompile(`(?s)\s([^\s=/>"']+)(?:\s*=\s*(?:"([^"]*)"|'([^']*)'|([^\s"'>]+)))?`)
	// tagEnding is what ends a tag after its attributes.
	tagEnding = regexp.MustCompile(`\s*/?>$`)
)

// imageReplacement is the text an <img> with a src attribute normalizes to: a
// marker (see foldText) that reads as ⟦image: alt⟧ and that decoded text cannot
// equal, with its alt text, so a rewritten src is no difference but a dropped
// image or a changed description is. The alt text is decoded and its
// whitespace folded here, then escaped again so that foldText decodes it only
// once. An <img> without src is not an image Canvas keeps, so it stays text.
func imageReplacement(tag string) string {
	attrs := tagEnding.ReplaceAllString(tag[len("<img"):], "")
	hasSrc, alt := false, ""
	for _, m := range attributePattern.FindAllStringSubmatch(attrs, -1) {
		switch strings.ToLower(m[1]) {
		case "src":
			hasSrc = true
		case "alt":
			alt = m[2] + m[3] + m[4]
		}
	}
	alt = strings.Join(strings.Fields(html.UnescapeString(alt)), " ")
	switch {
	case !hasSrc:
		return tag
	case alt == "":
		return preImage
	default:
		return preImageOpen + html.EscapeString(alt) + preImageClose
	}
}

// htmlTagReplacement is the text a matched tag normalizes to. Only markup is
// removed: code boundaries become backticks, <br> a newline, block tags a space
// and inline tags nothing, except that <sup> and <sub> become markers that
// read as ⟦sup⟧10⟦/sup⟧ (dropping them would let 2<sup>10</sup> and 210 compare
// equal, and escaped text &lt;sup&gt; must not equal real markup) and <img>
// with a src a marker too (see imageReplacement). Anything else that merely
// looks like a tag (a C header written as <stdio.h>, a C++ one as <string>) is
// text and is kept, so that text Canvas silently dropped on import still shows
// as a difference.
func htmlTagReplacement(tag string) string {
	if strings.HasPrefix(tag, "<!--") {
		return ""
	}
	name := strings.ToLower(htmlTagPattern.FindStringSubmatch(tag)[1])
	switch {
	case name == "code":
		return "`"
	case name == "br":
		return "\n"
	case name == "img":
		return imageReplacement(tag)
	case scriptMarkers[name][0] != "":
		if strings.HasPrefix(tag, "</") {
			return scriptMarkers[name][1]
		}
		return scriptMarkers[name][0]
	case blockTags[name]:
		return " "
	case inlineTags[name]:
		return ""
	default:
		return tag
	}
}

// Inside <pre>, spaces and line breaks are content: they pass through the
// whitespace folding as private-use characters.
const (
	preNewline = "\uE000"
	preSpace   = "\uE001"
	preTab     = "\uE002"
)

// Markers for the tags that stay visible in the normalized text. They are
// private-use characters, and scrubPrivateUse removes any such character from
// the input, so no text can equal them. foldText turns them into ⟦...⟧ for the
// messages, after escaping any ⟦ or ⟧ the text itself holds (⟦ becomes ⟦⟦ and
// ⟧ becomes ⟦⟧), so the visible form cannot be forged either.
const (
	preSupOpen    = "\uE003"
	preSupClose   = "\uE004"
	preSubOpen    = "\uE005"
	preSubClose   = "\uE006"
	preImage      = "\uE007"
	preImageOpen  = "\uE008"
	preImageClose = "\uE009"
)

// scriptMarkers are the opening and closing markers of <sup> and <sub>.
var scriptMarkers = map[string][2]string{
	"sup": {preSupOpen, preSupClose},
	"sub": {preSubOpen, preSubClose},
}

// privateUseReference matches a numeric character reference, with or without
// its semicolon and with any number of leading zeros.
var privateUseReference = regexp.MustCompile(`&#(?:[xX]0*([0-9A-Fa-f]+)|0*(\d+));?`)

// scrubPrivateUse replaces the characters U+E000 to U+E009, which the
// normalizer uses as markers, written raw or as numeric references, with their
// visible code point, so that input can never equal a marker.
func scrubPrivateUse(raw string) string {
	scrub := func(r rune) string { return fmt.Sprintf("[U+%04X]", r) }
	raw = privateUseReference.ReplaceAllStringFunc(raw, func(ref string) string {
		m := privateUseReference.FindStringSubmatch(ref)
		base, digits := 10, m[2]
		if m[1] != "" {
			base, digits = 16, m[1]
		}
		if n, err := strconv.ParseUint(digits, base, 32); err == nil && n >= 0xE000 && n <= 0xE009 {
			return scrub(rune(n))
		}
		return ref
	})
	return strings.NewReplacer(
		"\uE000", scrub(0xE000), "\uE001", scrub(0xE001), "\uE002", scrub(0xE002), "\uE003", scrub(0xE003), "\uE004", scrub(0xE004),
		"\uE005", scrub(0xE005), "\uE006", scrub(0xE006), "\uE007", scrub(0xE007), "\uE008", scrub(0xE008), "\uE009", scrub(0xE009),
	).Replace(raw)
}

var markerRestorer = strings.NewReplacer(
	"\u27e6", "\u27e6\u27e6", "\u27e7", "\u27e6\u27e7",
	preSupOpen, "\u27e6sup\u27e7", preSupClose, "\u27e6/sup\u27e7",
	preSubOpen, "\u27e6sub\u27e7", preSubClose, "\u27e6/sub\u27e7",
	preImage, "\u27e6image\u27e7", preImageOpen, "\u27e6image: ", preImageClose, "\u27e7",
)

var (
	prePattern    = regexp.MustCompile(`(?is)(<pre` + tagAttributes + `>)(.*?)(</pre\s*>)`)
	preProtector  = strings.NewReplacer("\r\n", preNewline, "\n", preNewline, "\t", preTab, " ", preSpace, "\u00a0", preSpace, "\r", preNewline)
	charReference = regexp.MustCompile(`&(?:#\d+|#[xX][[:xdigit:]]+|nbsp|Tab|NewLine);`)
	preRestorer   = strings.NewReplacer(preNewline, "\n", preSpace, " ", preTab, "\t")
	// The text's end may be followed by closing tags, as in <pre><code>.
	preTextEnding = regexp.MustCompile("[" + preSpace + preTab + preNewline + "]+((?:</[A-Za-z][A-Za-z0-9]*>)*)$")
	preLineEnding = regexp.MustCompile("[" + preSpace + preTab + "]+" + preNewline)
)

// protectPreText marks the whitespace of text inside <pre>, also where it is
// written as a character reference such as &#10;. Other references stay as they
// are, to be decoded after the tags are gone.
func protectPreText(text string) string {
	text = charReference.ReplaceAllStringFunc(text, func(ref string) string {
		if decoded := html.UnescapeString(ref); strings.TrimSpace(decoded) == "" {
			return decoded
		}
		return ref
	})
	return preProtector.Replace(text)
}

// protectPre marks the whitespace of every <pre> element's text. As in HTML, a
// line break right after <pre> is not content; spaces at a line's end and blank
// lines at the text's end are invisible and dropped.
func protectPre(raw string) string {
	return prePattern.ReplaceAllStringFunc(raw, func(element string) string {
		parts := prePattern.FindStringSubmatch(element)
		body := parts[2]
		var b strings.Builder
		last := 0
		for _, loc := range htmlTagPattern.FindAllStringIndex(body, -1) {
			b.WriteString(protectPreText(body[last:loc[0]]))
			if tag := body[loc[0]:loc[1]]; !strings.HasPrefix(tag, "<!--") && tagName(body, loc) == "br" {
				b.WriteString(preNewline)
			} else {
				b.WriteString(tag)
			}
			last = loc[1]
		}
		b.WriteString(protectPreText(body[last:]))
		text := b.String()
		if !strings.HasPrefix(body, "<") { // a leading <br> is content
			text = strings.TrimPrefix(text, preNewline)
		}
		text = preTextEnding.ReplaceAllString(preLineEnding.ReplaceAllString(text, preNewline), "$1")
		return parts[1] + text + parts[3]
	})
}

// foldText decodes entities, collapses whitespace and restores what protectPre
// marked.
func foldText(s string) string {
	return preRestorer.Replace(markerRestorer.Replace(strings.Join(strings.Fields(html.UnescapeString(s)), " ")))
}

// NormalizeHTML reduces a stem or a choice, from a QTI package or from Canvas,
// to comparable text: real tags are stripped first (see htmlTagReplacement) and
// only then are entities decoded. The order matters: decoding first would turn
// an escaped &lt;stdio.h&gt; into a tag-like string that stripping then deletes,
// hiding exactly the loss the comparison exists to find. Whitespace, including
// non-breaking spaces and newlines, collapses to single spaces, except inside
// <pre>, where line breaks and indentation are kept.
func NormalizeHTML(raw string) string {
	return foldText(htmlTagPattern.ReplaceAllStringFunc(protectPre(scrubPrivateUse(raw)), htmlTagReplacement))
}

// voidTags have no closing tag.
var voidTags = setOf("br", "hr", "img")

// NormalizePackageHTML is NormalizeHTML for text written by the package's
// author. A listed tag there with no matching closing tag (other than the void
// tags br, hr and img) is not markup but prose such as `goto <label>`, which
// Canvas drops; it is kept as text so that the loss is reported instead of
// being normalized away on one side only.
func NormalizePackageHTML(raw string) string {
	raw = protectPre(scrubPrivateUse(raw))
	locs := htmlTagPattern.FindAllStringIndex(raw, -1)
	markup := make([]bool, len(locs))
	var open []int // indexes into locs of open tags still waiting for a close
	for i, loc := range locs {
		tag := raw[loc[0]:loc[1]]
		if strings.HasPrefix(tag, "<!--") {
			markup[i] = true
			continue
		}
		name := strings.ToLower(htmlTagPattern.FindStringSubmatch(tag)[1])
		switch {
		case voidTags[name] || strings.HasSuffix(tag, "/>"):
			markup[i] = true
		case strings.HasPrefix(tag, "</"):
			for k := len(open) - 1; k >= 0; k-- {
				if tagName(raw, locs[open[k]]) == name {
					markup[i], markup[open[k]] = true, true
					open = open[:k]
					break
				}
			}
		default:
			open = append(open, i)
		}
	}
	var b strings.Builder
	last := 0
	for i, loc := range locs {
		b.WriteString(raw[last:loc[0]])
		tag := raw[loc[0]:loc[1]]
		if markup[i] {
			b.WriteString(htmlTagReplacement(tag))
		} else {
			b.WriteString(tag)
		}
		last = loc[1]
	}
	b.WriteString(raw[last:])
	return foldText(b.String())
}

func tagName(raw string, loc []int) string {
	return strings.ToLower(htmlTagPattern.FindStringSubmatch(raw[loc[0]:loc[1]])[1])
}
