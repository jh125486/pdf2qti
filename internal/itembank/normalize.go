package itembank

import (
	"fmt"
	"html"
	"regexp"
	"strings"
)

// tagAttributes matches a tag's attributes: whitespace, then any run of
// characters other than < and >, and quotes. As in HTML, a quoted value that
// follows an equals sign runs to the closing quote whatever it holds (alt="i<n",
// alt="1 << 2", alt="a > b"); a tag with a stray quote is not a tag.
const tagAttributes = `(?:\s(?:[^<>"'=]|=\s*"[^"]*"|=\s*'[^']*'|=)*)?`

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

// tagSpace is the whitespace that separates a tag's attributes.
const tagSpace = " \t\n\f\r"

// parseAttributes reads the attributes of a tag htmlTagPattern matched, by the
// rules of the HTML tokenizer: names are case-insensitive, the first of two
// equal names counts, attributes need no space after a quoted value, and a slash
// in an unquoted value belongs to the value, so <a href=x/> is not self-closing.
// Values are not decoded.
func parseAttributes(tag string) (attrs map[string]string, selfClosing bool) {
	attrs = map[string]string{}
	s := strings.TrimSuffix(tag, ">")
	at := strings.IndexAny(s, tagSpace+"/")
	if at < 0 {
		return attrs, false
	}
	for s = s[at:]; ; {
		rest := strings.TrimLeft(s, tagSpace+"/")
		if rest == "" {
			return attrs, strings.HasSuffix(s, "/")
		}
		// An equals sign that starts a name is part of it.
		end := strings.IndexAny(rest[1:], tagSpace+"/=") + 1
		if end == 0 {
			end = len(rest)
		}
		name, value := strings.ToLower(rest[:end]), ""
		s = rest[end:]
		if after, ok := strings.CutPrefix(strings.TrimLeft(s, tagSpace), "="); ok {
			value, s = attributeValue(strings.TrimLeft(after, tagSpace))
		}
		if _, seen := attrs[name]; !seen {
			attrs[name] = value
		}
	}
}

// attributeValue splits s, which starts after an attribute's equals sign, into
// the value and what follows it.
func attributeValue(s string) (value, rest string) {
	if s != "" && (s[0] == '"' || s[0] == '\'') {
		if value, rest, ok := strings.Cut(s[1:], s[:1]); ok {
			return value, rest
		}
	}
	if end := strings.IndexAny(s, tagSpace); end >= 0 {
		return s[:end], s[end:]
	}
	return s, ""
}

// imageReplacement is the text an <img> with a src attribute normalizes to: a
// marker (see foldText) that reads as ⟦image: alt⟧ and that decoded text cannot
// equal, with its alt text, so a rewritten src is no difference but a dropped
// image or a changed description is. An <img> without src is not an image
// Canvas keeps, so it stays text.
func imageReplacement(tag string) string {
	attrs, _ := parseAttributes(tag)
	if _, ok := attrs["src"]; !ok {
		return decodeText(tag)
	}
	alt := strings.Join(strings.Fields(decodeText(attrs["alt"])), " ")
	if alt == "" {
		return preImage
	}
	return preImageOpen + alt + preImageClose
}

// htmlTagReplacement is the text a matched tag normalizes to. Only markup is
// removed: code boundaries become backticks, <br> a newline, block tags a space
// and inline tags nothing, except that <sup> and <sub> become markers that
// read as ⟦sup⟧10⟦/sup⟧ (dropping them would let 2<sup>10</sup> and 210 compare
// equal, and escaped text &lt;sup&gt; must not equal real markup) and <img>
// with a src a marker too (see imageReplacement). Anything else that merely
// looks like a tag (a C header written as <stdio.h>, a C++ one as <string>) is
// text and is kept, so that text Canvas silently dropped on import still shows
// as a difference. That kept text comes back decoded (see decodeText).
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
		return decodeText(tag)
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
// the input and from decoded text, so no text can equal them. foldText turns them into ⟦...⟧ for the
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

// privateUseScrubber replaces the characters U+E000 to U+E009.
var privateUseScrubber = func() *strings.Replacer {
	var pairs []string
	for r := '\uE000'; r <= '\uE009'; r++ {
		pairs = append(pairs, string(r), fmt.Sprintf("[U+%04X]", r))
	}
	return strings.NewReplacer(pairs...)
}()

// scrubPrivateUse replaces the private-use characters that the normalizer uses
// as markers with their visible code point, so that text can never equal a
// marker.
func scrubPrivateUse(s string) string {
	return privateUseScrubber.Replace(s)
}

// preMarker matches the whitespace markers protectPre leaves in the text.
var preMarker = regexp.MustCompile("[" + preNewline + preSpace + preTab + "]")

// decodeText decodes the entities of the text between two tags. It works on one
// such piece at a time, before the pieces are joined, so a reference is never
// formed across a removed tag, and it scrubs what it decoded, so that no
// spelling of a reference yields a marker. The markers of protectPre pass.
func decodeText(s string) string {
	var b strings.Builder
	last := 0
	for _, loc := range preMarker.FindAllStringIndex(s, -1) {
		b.WriteString(scrubPrivateUse(html.UnescapeString(s[last:loc[0]])))
		b.WriteString(s[loc[0]:loc[1]])
		last = loc[1]
	}
	b.WriteString(scrubPrivateUse(html.UnescapeString(s[last:])))
	return b.String()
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

// foldText collapses the whitespace of decoded text and restores what
// protectPre and the tag markers marked.
func foldText(s string) string {
	return preRestorer.Replace(markerRestorer.Replace(strings.Join(strings.Fields(s), " ")))
}

// replaceTags joins the decoded text of raw, in which the matched tags at locs
// are replaced as markup, or kept as text where markup says so.
func replaceTags(raw string, locs [][]int, markup func(i int) bool) string {
	var b strings.Builder
	last := 0
	for i, loc := range locs {
		b.WriteString(decodeText(raw[last:loc[0]]))
		if tag := raw[loc[0]:loc[1]]; markup(i) {
			b.WriteString(htmlTagReplacement(tag))
		} else {
			b.WriteString(decodeText(tag))
		}
		last = loc[1]
	}
	b.WriteString(decodeText(raw[last:]))
	return foldText(b.String())
}

// NormalizeHTML reduces a stem or a choice, from a QTI package or from Canvas,
// to comparable text: real tags are stripped first (see htmlTagReplacement) and
// only then are entities decoded. The order matters: decoding first would turn
// an escaped &lt;stdio.h&gt; into a tag-like string that stripping then deletes,
// hiding exactly the loss the comparison exists to find. Whitespace, including
// non-breaking spaces and newlines, collapses to single spaces, except inside
// <pre>, where line breaks and indentation are kept.
func NormalizeHTML(raw string) string {
	raw = protectPre(scrubPrivateUse(raw))
	return replaceTags(raw, htmlTagPattern.FindAllStringIndex(raw, -1), func(int) bool { return true })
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
		name := tagName(raw, loc)
		_, selfClosing := parseAttributes(tag)
		switch {
		case voidTags[name] || selfClosing:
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
	return replaceTags(raw, locs, func(i int) bool { return markup[i] })
}

func tagName(raw string, loc []int) string {
	return strings.ToLower(htmlTagPattern.FindStringSubmatch(raw[loc[0]:loc[1]])[1])
}
