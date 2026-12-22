package distill

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"strconv"
	"strings"
)

// ProtoChapterInput is one chapter's distilled material used as source for a multi-chapter
// proto-slide deck. Tag identifies the chapter in the deck's meta markers and should be a
// stable identifier for the chapter (e.g. its config.Source.ID), since downstream PPTX
// generation groups slides into sections by matching this tag.
type ProtoChapterInput struct {
	Tag           string
	ModuleName    string
	Overview      string
	KeyConcepts   []string
	TeachingNotes string
	Text          string
	Sections      []Section
}

// charsPerContentSlide is the calibration constant behind AutoSlideRange: the number of
// condensed-text characters that comfortably fill one content slide's worth of bullets.
// Calibrated against a real distilled chapter (a 9-section, ~94-page zyBooks chapter condensing
// to ~14.2K chars of Text) where a 1-hour-lecture-worthy deck needs roughly 35-45 content slides
// — about 350-400 chars/slide — so 400 was picked to land the target near the lower end of a
// human-reviewed-good range rather than over-splitting sparse chapters.
const charsPerContentSlide = 400

// minContentSlides and maxContentSlides bound AutoSlideRange's content-slide estimate regardless
// of chapter length: minContentSlides keeps very short/thin sources from producing a
// single-slide-per-topic deck that's too sparse to present from, and maxContentSlides caps how
// far a single deck can grow before it should probably be split into multiple decks instead.
const (
	minContentSlides = 6
	maxContentSlides = 120
)

// AutoSlideRange estimates a (minSlides, maxSlides) range sized to the combined condensed Text
// length of chapters, rather than a flat default — a short chapter and a dense multi-section
// chapter both fed a fixed 8-30 range would either force padding on the short one or force
// under-coverage on the long one. It's used two ways: as the CLI's --min-slides/--max-slides
// auto-scale default, and as the comparison baseline GenerateProtoDeck's validateProtoDeck warns
// against when the actual generated count falls outside it — advisory only. This range itself is
// never passed into outline planning as a target (see GenerateProtoDeck's doc comment for why: a
// numeric target at whole-chapter scope is exactly the failure mode that made the old whole-
// chapter design silently drop topics) — generateOutlineChunked instead derives its own much
// smaller per-chunk targets from charsPerContentSlide directly (see outline_chunks.go), the same
// calibration constant this function's estimate is built on, so the two stay in sync if either is
// ever recalibrated.
//
// The range spans -15%/+25% around the point estimate rather than returning a single number,
// since it's a rough estimate from character count, not a precise measurement of how many
// distinct topics a chapter actually contains.
func AutoSlideRange(chapters []ProtoChapterInput) (minSlides, maxSlides int) {
	var totalChars int
	for i := range chapters {
		totalChars += len(chapters[i].Text)
	}

	target := totalChars / charsPerContentSlide
	minContent := clamp(target*85/100, minContentSlides, maxContentSlides)
	maxContent := max(clamp(target*125/100, minContentSlides, maxContentSlides), minContent)

	// +2 for the deck's fixed agenda and summary slides, which minSlides/maxSlides count
	// alongside content slides (see GenerateProtoDeck).
	return minContent + 2, maxContent + 2
}

func clamp(n, lo, hi int) int {
	switch {
	case n < lo:
		return lo
	case n > hi:
		return hi
	default:
		return n
	}
}

var reProtoMeta = regexp.MustCompile(`(?m)^<!-- meta:\s*(\d+)\s+(\S+)\s*-->\s*$`)

// GenerateProtoDeck asks llm to produce a single markdown proto-slide deck spanning all of
// chapters (in order), plus any warnings worth surfacing to the caller (e.g. the deck's slide
// count falling outside minSlides-maxSlides — advisory only, see below). The returned markdown is
// validated for meta-marker numbering before it's returned to the caller.
//
// Generation is multi-pass rather than one-shot, on the principle that a single call asked to do
// several different jobs at once (plan every topic across a whole chapter, hit a numeric slide-
// count target, AND write full slide content) reliably does each of them worse than a call scoped
// to just one job. generateOutlineChunked plans slide topics in fixed-size chunks of each
// chapter's text, each chunk given a small explicit target slide count (see its doc comment for
// why: a single whole-chapter planning call was empirically unreliable, and so — worse — was
// asking one call per section with no numeric target at all; a small, bounded target per chunk is
// what actually holds slide count consistent run to run), generateAgenda separately frames the
// deck's title and agenda from the fully-planned topics, and expandOutline writes each topic's
// bullets in small batches, grounded in the chapter's condensed text.
//
// minSlides/maxSlides are advisory, not enforced: they still size the CLI's --min-slides/
// --max-slides default (see AutoSlideRange) and validateProtoDeck still warns when the actual
// generated count falls outside them, but generation no longer fails over it — the reconciled
// total is an emergent property of the chapter's actual length and each chunk's target, not
// something planning is asked to hit directly.
func GenerateProtoDeck(ctx context.Context, llm LLM, chapters []ProtoChapterInput, minSlides, maxSlides int) (deck string, warnings []string, err error) {
	if len(chapters) == 0 {
		return "", nil, errors.New("no chapters to build a proto deck from")
	}
	if minSlides <= 0 || maxSlides <= 0 || minSlides > maxSlides {
		return "", nil, fmt.Errorf("invalid slide range %d-%d", minSlides, maxSlides)
	}

	entries, outlineWarnings, err := generateOutlineChunked(ctx, llm, chapters)
	if err != nil {
		return "", nil, fmt.Errorf("generate outline: %w", err)
	}

	framing, err := generateAgenda(ctx, llm, chapters, entries)
	if err != nil {
		return "", nil, fmt.Errorf("generate agenda: %w", err)
	}

	outline := &outlineResponse{DeckTitle: framing.DeckTitle, Agenda: framing.Agenda, Outline: entries}
	deck, err = expandOutline(ctx, llm, chapters, outline)
	if err != nil {
		return "", nil, fmt.Errorf("expand outline: %w", err)
	}

	// Advisory only: a failure here must not throw away an otherwise-successful, already-expensive
	// generation (see reviewDeck's doc comment) — surfaced as a warning, not a returned error.
	reviewWarnings, reviewErr := reviewDeck(ctx, llm, deck)
	if reviewErr != nil {
		reviewWarnings = []string{fmt.Sprintf("automated deck review could not complete: %v", reviewErr)}
	}

	validateWarnings, err := validateProtoDeck(deck, minSlides, maxSlides)
	if err != nil {
		return "", nil, fmt.Errorf("invalid proto deck: %w", err)
	}
	warnings = append(warnings, outlineWarnings...)
	warnings = append(warnings, reviewWarnings...)
	warnings = append(warnings, validateWarnings...)
	return deck, warnings, nil
}

// validateProtoDeck checks that deck's <!-- meta: N tag --> markers are sequential starting at 1,
// with no gaps or repeats (a hard error — a numbering gap indicates broken generation, unrelated
// to how much content was planned) and returns a warning, not an error, when the slide count
// falls outside [minSlides, maxSlides] (advisory only — see GenerateProtoDeck's doc comment).
func validateProtoDeck(deck string, minSlides, maxSlides int) (warnings []string, err error) {
	matches := reProtoMeta.FindAllStringSubmatch(deck, -1)
	if got := len(matches); got < minSlides || got > maxSlides {
		warnings = append(warnings, fmt.Sprintf("deck has %d slides, outside the requested %d-%d range", got, minSlides, maxSlides))
	}
	for i, m := range matches {
		want := i + 1
		got, convErr := strconv.Atoi(m[1])
		if convErr != nil || got != want {
			return nil, fmt.Errorf("slide meta numbers must be sequential starting at 1: expected %d, got %q", want, m[1])
		}
	}
	return warnings, nil
}

// reProtoSeparator matches a "---" slide-separator line, the format GenerateProtoDeck emits and
// ParseProtoDeck reads back.
var reProtoSeparator = regexp.MustCompile(`^---\s*$`)

// reFenceLine matches any line that opens or could close a fenced code block: a run of 3-or-more
// backticks, optionally followed by an info string containing no further backticks — CommonMark
// forbids a backtick in a fence's own info string precisely so a prose line mentioning an inline
// code span right after opening backticks (“ ```mermaid``` is the opener “ in running text) isn't
// misread as a fence itself; requiring group 2 to be backtick-free is what makes such a line fail
// to match reFenceLine at all, rather than being treated as an open with a garbled info string.
// Shared by splitProtoDeckBlocks and findMermaidFence so both agree on the one thing that actually
// matters here: a fence's closing line must have a backtick run at least as long as its opening
// line's, per CommonMark's own nesting rule. Without that, a documentation example like a
// 4-backtick fence wrapping a literal, inert 3-backtick ```mermaid block — exactly the shape
// slides.md itself uses to show this format — would have its inner backticks misread as the real
// fence boundary: a "---" inside would wrongly end up treated as a slide separator
// (splitProtoDeckBlocks), and the literal example would wrongly get rendered as an actual diagram
// (findMermaidFence). A backtick run shorter than the currently-open fence's, or one carrying its
// own info string, is just ordinary content until the real close is found.
//
// Tilde fences (~~~) are accepted too, per CommonMark; a tilde fence's info string may contain
// backticks. A fence is only closed by a run of the same character as its opener, at least as long.
var reFenceLine = regexp.MustCompile("^(`{3,}|~{3,})(.*)$")

// matchFence reports whether the already-trimmed line is a fence line, returning the marker run
// (all backticks or all tildes) and the remaining info string. A backtick run followed by text
// containing a backtick is not a fence (see reFenceLine).
func matchFence(trimmed string) (marker, info string, ok bool) {
	m := reFenceLine.FindStringSubmatch(trimmed)
	if len(m) == 0 || (m[1][0] == '`' && strings.Contains(m[2], "`")) {
		return "", "", false
	}
	return m[1], m[2], true
}

// closesFence reports whether a fence line (marker, info) closes a fence opened with openMarker.
func closesFence(openMarker, marker, info string) bool {
	return strings.TrimSpace(info) == "" && marker[0] == openMarker[0] && len(marker) >= len(openMarker)
}

// splitProtoDeckBlocks splits markdown into "---"-separated blocks the way GenerateProtoDeck emits
// them, except a "---" line inside an open fenced code block (``` ... ```, any info string, any
// backtick-run length — see reFenceLine) is never treated as a slide separator: Mermaid permits
// "---"-delimited YAML frontmatter inside a ```mermaid fence, and a naive line-based split would
// otherwise cut that fence into unrelated blocks and report it as an unterminated or malformed
// diagram instead of parsing it. An unclosed fence anywhere in markdown is a hard error rather than
// silently merging every following block into the open one — a Markdown file missing a closing ```
// is exactly the kind of thing that would otherwise drop slides without any indication anything
// went wrong.
func splitProtoDeckBlocks(markdown string) ([]string, error) {
	lines := strings.Split(markdown, "\n")
	blocks := make([]string, 0, 8)
	current := make([]string, 0, len(lines))
	var fence string
	var fenceOpenedAtLine int
	for i, line := range lines {
		if marker, info, ok := matchFence(strings.TrimSpace(line)); ok {
			switch {
			case fence == "":
				fence = marker
				fenceOpenedAtLine = i + 1
			case closesFence(fence, marker, info):
				fence = ""
			}
		}
		if fence == "" && reProtoSeparator.MatchString(line) {
			blocks = append(blocks, strings.Join(current, "\n"))
			current = current[:0]
			continue
		}
		current = append(current, line)
	}
	if fence != "" {
		return nil, fmt.Errorf("unterminated fenced code block opened at line %d", fenceOpenedAtLine)
	}
	return append(blocks, strings.Join(current, "\n")), nil
}

// ParseProtoDeck is the inverse of GenerateProtoDeck: it parses proto-deck markdown — whether
// produced by GenerateProtoDeck or written by hand in the same format — into the pieces
// pptx.Render needs: the overall deck title, the agenda bullets, and one Slide per non-agenda
// block in document order ("summary" is included as a regular slide since there's no dedicated
// Summary layout in the PPTX template contract).
//
// A block is a diagram block, rendered as a dedicated diagram slide instead of a bullet slide,
// iff it contains a fenced code block whose info string is "mermaid". A diagram block additionally
// requires exactly one non-empty "<!-- alt: ... -->" comment line (screen-reader alt text) and
// exactly one non-empty "> " blockquote line (the visible on-slide caption) — both are hard parse
// errors when missing, empty, or duplicated, as is a bullet line inside a diagram block (a diagram
// slide is title + diagram + caption, full stop) and an unterminated mermaid fence. Every such
// error is wrapped with the block's meta number so the author can find the offending block. A
// block with no mermaid fence ignores any "<!-- alt: ... -->"/"> " lines it happens to contain,
// silently, the same as any other non-bullet line ParseProtoDeck already drops.
func ParseProtoDeck(markdown string) (title string, agenda []string, slides []Slide, err error) {
	// Normalized once, up front: CRLF/CR line endings would otherwise survive into a diagram's
	// Source verbatim (a trailing "\r" per line), making the same diagram saved with different
	// line endings hash to different cache keys in pptx.mermaidRenderer, and would need every
	// line-anchored regex in this file (reProtoMeta, reAltComment, "> "/"```" line checks) to
	// separately account for a possible trailing "\r".
	markdown = strings.NewReplacer("\r\n", "\n", "\r", "\n").Replace(markdown)

	blocks, err := splitProtoDeckBlocks(markdown)
	if err != nil {
		return "", nil, nil, err
	}
	if len(blocks) == 0 {
		return "", nil, nil, errors.New("empty proto deck markdown")
	}

	title = firstHeading(blocks[0])

	for _, block := range blocks[1:] {
		m := reProtoMeta.FindStringSubmatch(block)
		if m == nil {
			continue
		}
		tag := m[2]
		metaNum, _ := strconv.Atoi(m[1]) // digits guaranteed by reProtoMeta

		diagram, derr := parseDiagramBlock(block, metaNum)
		if derr != nil {
			return "", nil, nil, derr
		}

		if tag == "agenda" {
			if diagram != nil {
				return "", nil, nil, fmt.Errorf("slide %d: agenda block cannot contain a mermaid diagram", metaNum)
			}
			agenda = bulletLines(block)
			continue
		}

		if diagram != nil {
			slides = append(slides, Slide{Title: firstHeading(block), Tag: tag, Diagram: diagram})
			continue
		}

		// Fenced code is lifted out before the heading/bullet scan: a "# comment" or "- x" line
		// inside a fence is code, not a heading or bullet.
		rest, code := extractCodeFences(block)
		bullets := bulletLines(rest)
		slides = append(slides, Slide{Title: firstHeading(rest), Content: strings.Join(bullets, "\n"), Code: code, Tag: tag})
	}

	if len(agenda) == 0 && len(slides) == 0 {
		return "", nil, nil, errors.New("no agenda or slides found in proto deck markdown")
	}
	return title, agenda, slides, nil
}

// reAltComment matches a "<!-- alt: ... -->" screen-reader alt-text comment line, a diagram
// block's own convention (see parseDiagramBlock), distinct from the "<!-- meta: N tag -->" marker
// reProtoMeta reads.
var reAltComment = regexp.MustCompile(`(?m)^<!--[ \t]*alt:[ \t]*(.*?)[ \t]*-->[ \t\r]*$`)

// errNoMermaidFence is parseDiagramBlock's internal sentinel for "block has no mermaid fence at
// all" — the ordinary, far more common case, which ParseProtoDeck treats as "not a diagram block,
// parse it as a plain bullet block instead" rather than as a failure.
var errNoMermaidFence = errors.New("no mermaid fence")

// reMermaidInfoString matches a fence-opening line's info string when it's exactly "mermaid",
// with only trailing whitespace tolerated — "mermaid ", not " mermaid" or "mermaidfoo" — the same
// adjacency the format has always required (backticks immediately followed by the word).
var reMermaidInfoString = regexp.MustCompile(`^mermaid[ \t]*$`)

// findMermaidFence scans lines for a single top-level ```mermaid ... ``` fenced block and returns
// its content line range [open+1, close) once found. Uses the same reFenceLine backtick-length
// tracking as splitProtoDeckBlocks (see its doc comment): once a fence of length N is open,
// nothing shorter than N (or carrying its own info string) can close it, so a literal, inert
// example fence nested one level deeper — a doc block wrapping a ```mermaid sample in 4 backticks,
// say — is read as ordinary content, never mistaken for the real mermaid fence or its close. It
// errors on a second top-level mermaid fence in the same block, an unterminated fence, or an empty
// one; errNoMermaidFence specifically signals no top-level mermaid fence was found at all, so
// ParseProtoDeck can tell that apart from a genuine validation failure.
func findMermaidFence(lines []string, metaNum int) (open, closeAt int, err error) {
	open, closeAt = -1, -1
	var fence string
	var isMermaidFence bool
	for i, line := range lines {
		marker, info, ok := matchFence(strings.TrimSpace(line))
		if !ok {
			continue
		}
		switch {
		case fence == "":
			if reMermaidInfoString.MatchString(info) {
				if open != -1 {
					return 0, 0, fmt.Errorf("slide %d: more than one mermaid diagram in one slide block", metaNum)
				}
				isMermaidFence = true
				open = i
			} else {
				isMermaidFence = false
			}
			fence = marker
		case closesFence(fence, marker, info):
			if isMermaidFence {
				closeAt = i
			}
			fence = ""
			isMermaidFence = false
		}
	}
	if open == -1 {
		return 0, 0, errNoMermaidFence
	}
	// Unreachable in practice: findMermaidFence only ever runs on a block splitProtoDeckBlocks
	// already produced, and that function uses this same fence-length tracking to guarantee every
	// block it emits is fence-balanced — an unterminated fence anywhere in the document is already
	// a hard error there, before any block reaches here. Kept as a direct, defensive translation of
	// that invariant rather than an assertion/panic, in case that guarantee ever changes.
	if closeAt == -1 {
		return 0, 0, fmt.Errorf("slide %d: unterminated mermaid fence", metaNum)
	}
	if strings.TrimSpace(strings.Join(lines[open+1:closeAt], "\n")) == "" {
		return 0, 0, fmt.Errorf("slide %d: mermaid fence cannot be empty", metaNum)
	}
	return open, closeAt, nil
}

// diagramAltText extracts a diagram block's exactly-one, non-empty "<!-- alt: ... -->" line.
func diagramAltText(block string, metaNum int) (string, error) {
	matches := reAltComment.FindAllStringSubmatch(block, -1)
	switch {
	case len(matches) > 1:
		return "", fmt.Errorf("slide %d: diagram slide has more than one \"<!-- alt: ... -->\" line", metaNum)
	case len(matches) == 0 || strings.TrimSpace(matches[0][1]) == "":
		return "", fmt.Errorf("slide %d: diagram slide requires a non-empty \"<!-- alt: ... -->\" line", metaNum)
	}
	return strings.TrimSpace(matches[0][1]), nil
}

// diagramCaption extracts a diagram block's exactly-one, non-empty "> " blockquote line.
func diagramCaption(lines []string, metaNum int) (string, error) {
	var captions []string
	for _, line := range lines {
		after, ok := strings.CutPrefix(strings.TrimSpace(line), "> ")
		if !ok {
			continue
		}
		captions = append(captions, strings.TrimSpace(after))
	}
	switch {
	case len(captions) > 1:
		return "", fmt.Errorf("slide %d: diagram slide has more than one \"> \" caption line", metaNum)
	case len(captions) == 0 || captions[0] == "":
		return "", fmt.Errorf("slide %d: diagram slide requires a non-empty \"> \" caption line", metaNum)
	}
	return captions[0], nil
}

// parseDiagramBlock inspects block for a "```mermaid" fenced code block and, if present, parses it
// (plus its required alt-text comment and caption blockquote — see ParseProtoDeck's doc comment)
// into a Diagram. It returns (nil, nil) for a block with no mermaid fence at all — see
// errNoMermaidFence — left for the caller to treat as a plain bullet block exactly as before this
// feature existed. metaNum is only used to name the offending block in a returned error.
func parseDiagramBlock(block string, metaNum int) (*Diagram, error) {
	lines := strings.Split(block, "\n")

	open, closeAt, err := findMermaidFence(lines, metaNum)
	if errors.Is(err, errNoMermaidFence) {
		return nil, nil //nolint:nilnil // "no diagram in this block" is the common case, not an error; see errNoMermaidFence.
	}
	if err != nil {
		return nil, err
	}

	// Every check below scans lines OUTSIDE the fence, not block/lines directly: the fence's own
	// content is the diagram's actual source, which can legitimately contain lines that look like
	// an alt comment, a "> " blockquote, or a "- " bullet (Mermaid frontmatter, mindmap syntax,
	// arrow labels, ...) without those being real diagram-block metadata to validate.
	outside := append(append([]string{}, lines[:open]...), lines[closeAt+1:]...)
	outsideBlock := strings.Join(outside, "\n")

	alt, err := diagramAltText(outsideBlock, metaNum)
	if err != nil {
		return nil, err
	}

	caption, err := diagramCaption(outside, metaNum)
	if err != nil {
		return nil, err
	}

	if len(bulletLines(outsideBlock)) > 0 {
		return nil, fmt.Errorf("slide %d: diagram slide cannot contain bullets", metaNum)
	}

	return &Diagram{
		Source:  strings.Join(lines[open+1:closeAt], "\n"),
		Alt:     alt,
		Caption: caption,
	}, nil
}

// extractCodeFences removes every top-level fenced code block (any info string, fence-length
// tracked like splitProtoDeckBlocks) from block and returns the block without them plus their
// contents joined by a blank line. Code lines are kept verbatim (indentation preserved); trailing
// blank lines of each fence are dropped. A fence left open at the end of the block is treated as
// running to the end of the block.
func extractCodeFences(block string) (rest, code string) {
	var (
		restLines []string
		codes     []string
		cur       []string
		fence     string
		indent    int // the opening fence line's leading whitespace, stripped from each code line
	)
	for line := range strings.SplitSeq(block, "\n") {
		marker, info, isFence := matchFence(strings.TrimSpace(line))
		switch {
		case fence == "" && isFence:
			fence = marker
			indent = len(line) - len(strings.TrimLeft(line, " \t"))
			cur = cur[:0]
		case fence != "" && isFence && closesFence(fence, marker, info):
			fence = ""
			codes = append(codes, strings.TrimRight(strings.Join(cur, "\n"), "\n \t"))
		case fence != "":
			cur = append(cur, stripIndent(strings.TrimRight(line, " \t"), indent))
		default:
			restLines = append(restLines, line)
		}
	}
	if fence != "" {
		codes = append(codes, strings.TrimRight(strings.Join(cur, "\n"), "\n \t"))
	}
	nonEmpty := codes[:0]
	for _, c := range codes {
		if strings.TrimSpace(c) != "" {
			nonEmpty = append(nonEmpty, c)
		}
	}
	return strings.Join(restLines, "\n"), strings.Join(nonEmpty, "\n\n")
}

// stripIndent removes up to n leading space/tab characters from line (CommonMark's rule for
// content lines of an indented fence), keeping any further indentation.
func stripIndent(line string, n int) string {
	i := 0
	for i < n && i < len(line) && (line[i] == ' ' || line[i] == '\t') {
		i++
	}
	return line[i:]
}

// reNumberedItem matches an ordered-list line ("1. text" or "1) text") after indentation is trimmed.
var reNumberedItem = regexp.MustCompile(`^\d{1,3}[.)] +\S`)

// firstHeading returns the text of the first "# " line in block, or "" if none.
func firstHeading(block string) string {
	for line := range strings.SplitSeq(block, "\n") {
		line = strings.TrimSpace(line)
		if after, ok := strings.CutPrefix(line, "# "); ok {
			return strings.TrimSpace(after)
		}
	}
	return ""
}

// bulletLines returns the text of every "- " line (and every numbered "1. " line, prefix kept) in block, in order, with the "- " marker
// stripped but a leading two-space indent preserved for a sub-bullet ("  - text") — the
// convention writeBulletLine (outline.go) writes and pptx.splitBullets reads back on the other
// end of Slide.Content, which stays a marker-free plain string (each line implicitly its own
// bullet) with only that leading indent distinguishing a sub-bullet from a top-level one.
func bulletLines(block string) []string {
	var bullets []string
	for line := range strings.SplitSeq(block, "\n") {
		trimmedRight := strings.TrimRight(line, " \t")
		trimmed := strings.TrimLeft(trimmedRight, " \t")
		after, ok := strings.CutPrefix(trimmed, "- ")
		if !ok {
			if !reNumberedItem.MatchString(trimmed) {
				continue
			}
			// Numbered item: the "N. " prefix is kept in the text; pptx.splitBullets turns it
			// into an auto-numbered paragraph.
			after = trimmed
		}
		text := strings.TrimSpace(after)
		if indent := len(trimmedRight) - len(trimmed); indent >= 2 {
			text = "  " + text
		}
		bullets = append(bullets, text)
	}
	return bullets
}
