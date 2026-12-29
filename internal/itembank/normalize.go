package itembank

import (
	"html"
	"regexp"
	"strings"
)

// htmlTagPattern matches the shape of an HTML tag: an optional slash, a name of
// letters and digits, optional attributes, an optional self-closing slash. A
// header name such as <stdio.h> does not match (the dot ends the name and is
// neither whitespace nor a closing bracket), and an unknown name such as
// <string> matches but is kept as text by htmlTagReplacement.
var htmlTagPattern = regexp.MustCompile(`(?s)</?([A-Za-z][A-Za-z0-9]*)(?:\s[^<>]*)?/?>|<!--.*?-->`)

// Tag classes of the markup Canvas and the QTI writer produce.
var (
	// blockTags separate text: they become a space.
	blockTags = setOf("p", "div", "pre", "li", "ul", "ol", "tr", "table", "tbody", "thead", "blockquote", "hr", "h1", "h2", "h3", "h4", "h5", "h6")
	// inlineTags wrap text without separating it: they vanish.
	inlineTags = setOf("span", "b", "i", "em", "strong", "u", "a", "sub", "sup", "kbd", "samp", "var", "tt", "small", "mark", "font", "s", "del", "ins", "abbr", "cite", "q", "td", "th", "label")
)

func setOf(names ...string) map[string]bool {
	set := make(map[string]bool, len(names))
	for _, n := range names {
		set[n] = true
	}
	return set
}

// htmlTagReplacement is the text a matched tag normalizes to. Only markup is
// removed: code boundaries become backticks, <br> a newline, block tags a space
// and inline tags nothing. Anything else that merely looks like a tag (a C
// header written as <stdio.h>, a C++ one as <string>) is text and is kept, so
// that text Canvas silently dropped on import still shows as a difference.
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

var (
	prePattern    = regexp.MustCompile(`(?is)(<pre(?:\s[^<>]*)?>)(.*?)(</pre\s*>)`)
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
	return preRestorer.Replace(strings.Join(strings.Fields(html.UnescapeString(s)), " "))
}

// NormalizeHTML reduces a stem or a choice, from a QTI package or from Canvas,
// to comparable text: real tags are stripped first (see htmlTagReplacement) and
// only then are entities decoded. The order matters: decoding first would turn
// an escaped &lt;stdio.h&gt; into a tag-like string that stripping then deletes,
// hiding exactly the loss the comparison exists to find. Whitespace, including
// non-breaking spaces and newlines, collapses to single spaces, except inside
// <pre>, where line breaks and indentation are kept.
func NormalizeHTML(raw string) string {
	return foldText(htmlTagPattern.ReplaceAllStringFunc(protectPre(raw), htmlTagReplacement))
}

// voidTags have no closing tag.
var voidTags = setOf("br", "hr", "img")

// NormalizePackageHTML is NormalizeHTML for text written by the package's
// author. A listed tag there with no matching closing tag (other than the void
// tags br, hr and img) is not markup but prose such as `goto <label>`, which
// Canvas drops; it is kept as text so that the loss is reported instead of
// being normalized away on one side only.
func NormalizePackageHTML(raw string) string {
	raw = protectPre(raw)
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
