package distill_test

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"regexp"
	"strings"
	"testing"

	"github.com/jh125486/pdf2qti/internal/distill"
)

func validDeck(n int) string {
	var b strings.Builder
	b.WriteString("# Deck\n\n---\n\n<!-- meta: 1 agenda -->\n# Agenda\n\n- a\n\n---\n\n")
	for i := 2; i < n; i++ {
		fmt.Fprintf(&b, "<!-- meta: %d ch1 -->\n# Slide %d\n\n- a\n\n---\n\n", i, i)
	}
	fmt.Fprintf(&b, "<!-- meta: %d summary -->\n# Summary\n\n- a\n", n)
	return b.String()
}

var (
	rePlannedSlideLine = regexp.MustCompile(`(?m)^\d+\. \[`)
	reReconcileLine    = regexp.MustCompile(`(?m)^\d+\. \[([^\]]*)\] \(chunk (\d+)\) (.*) — (.*)$`)
	reChapterHeading   = regexp.MustCompile(`(?m)^### (\S+):`)
)

// protoDeckStubLLM answers GenerateProtoDeck's prompt shapes (per-chunk outline planning,
// outline reconciliation, agenda/title framing, batch expansion, summary) — distinguished by
// content, like stubProtoDeckShape in cmd/pdf2qti/commands/llm.go does — plus BuildModuleDoc's
// JSON-merge prompt, so tests can exercise the full pipeline without a real LLM.
// chunkOutlineCount is the number of entries stubChunkOutline returns per chunk-outline call (0
// legitimately means "this chunk has no distinct topics," used to test the no-topics-at-all
// hard-failure path). injectUnknownTagInReconcile adds one extra entry with a tag no chapter has
// to the reconcile response, to test reconcileOutline's defensive drop-and-warn path for a
// hallucinated tag. reconcileEntryAsRawString appends one bare JSON string (instead of a
// {tag,title,focus} object) to the reconcile response's outline array, to test
// outlineEntry.UnmarshalJSON's string-fallback path. agendaBulletCount, if nonzero, overrides
// how many agenda bullets stubAgenda returns, to test generateAgenda's 3-8 bullet-count
// validation. summaryEmpty makes stubSummary return zero bullets, to test expandSummary's
// no-bullets error. expandEmptyFirstCall makes the first expand-batch call return zero slide
// entries (a schema-valid but empty response, observed in practice against the real OpenAI API)
// to test expandBatch's retry-once behavior; every subsequent expand call succeeds normally.
// expandTruncatedFirstCall makes the first expand-batch call return truncated (invalid) JSON —
// observed in practice against the real OpenAI API as a distinct failure mode from the empty-
// response case above — to test expandBatch retries a genuine parse failure too, not just a
// successful-but-short response. reviewFails makes the automated post-generation review call
// fail, to test that GenerateProtoDeck treats it as advisory (a warning, not a returned error)
// rather than throwing away an otherwise-successful generation. reviewMalformed makes the review
// call return unparseable content, to test reviewDeck's own parse-error wrapping (still advisory,
// same as reviewFails). reviewIssues makes the review call return one populated issue, to test
// reviewDeck's issues-to-warnings formatting path. expandSubBullet makes the first expand-batch
// call's first slide return a level-1 sub-bullet after its level-0 bullet, to test that
// expandOutline's markdown output indents it and ParseProtoDeck/bulletLines round-trips that
// indent back out.
type protoDeckStubLLM struct {
	err                         error
	chunkOutlineCount           int
	injectUnknownTagInReconcile bool
	reconcileEntryAsRawString   bool
	agendaBulletCount           int
	summaryEmpty                bool
	expandEmptyFirstCall        bool
	expandTruncatedFirstCall    bool
	expandSubBullet             bool
	reviewFails                 bool
	reviewMalformed             bool
	reviewIssues                bool
	expandCalls                 int
	expandPrompts               []string // every expand-batch prompt seen, in order
	calls                       []string // records which shape each call was, in order
}

func (s *protoDeckStubLLM) Complete(_ context.Context, prompt string, _ *distill.Schema) (string, error) {
	if s.err != nil {
		return "", s.err
	}
	switch {
	case strings.Contains(prompt, "## This excerpt (part "):
		s.calls = append(s.calls, "chunk-outline")
		return s.stubChunkOutline(), nil
	case strings.Contains(prompt, "reviewing a slide outline that was planned in fixed-size chunks of chapter text"):
		s.calls = append(s.calls, "reconcile")
		return s.stubReconcileOutline(prompt), nil
	case strings.Contains(prompt, "writing the overall title and agenda for a prototype PowerPoint deck"):
		s.calls = append(s.calls, "agenda")
		return s.stubAgenda(), nil
	case strings.Contains(prompt, "writing the bullet content for"):
		s.calls = append(s.calls, "expand")
		s.expandPrompts = append(s.expandPrompts, prompt)
		return s.stubExpandBatch(prompt), nil
	case strings.Contains(prompt, "exactly one summary bullet per agenda item"):
		s.calls = append(s.calls, "summary")
		return s.stubSummary(prompt), nil
	case strings.Contains(prompt, "reviewing a finished prototype PowerPoint deck"):
		s.calls = append(s.calls, "review")
		if s.reviewFails {
			return "", errors.New("review boom")
		}
		if s.reviewMalformed {
			return "not json", nil
		}
		if s.reviewIssues {
			return `{"issues":[{"severity":"high","slide_title":"Vector Magnitude","description":"formula is wrong"}]}`, nil
		}
		return `{"issues":[]}`, nil
	default:
		s.calls = append(s.calls, "merge")
		return `{"overview":"","objectives":[],"vocabulary":[],"theorems":[]}`, nil
	}
}

func (s *protoDeckStubLLM) stubChunkOutline() string {
	entries := make([]string, s.chunkOutlineCount)
	for i := range entries {
		entries[i] = fmt.Sprintf(`{"title":"Slide %d","focus":"f"}`, i+1)
	}
	return fmt.Sprintf(`{"outline":[%s]}`, strings.Join(entries, ","))
}

// stubReconcileOutline echoes back the joined outline entries the reconcile prompt renders
// (one "N. [tag] (chunk N) Title — Focus" line per entry), unmerged — a legitimately valid "no
// duplicates found" response, since these stub-driven entries never actually duplicate each
// other. Echoes the tag back WITH its surrounding brackets ("[ch01]" rather than "ch01"),
// matching real observed behavior from the OpenAI API — this exercises reconcileOutline's
// defensive bracket-stripping on every table case using this stub, not just a dedicated one,
// guarding against a regression of the bug it fixed (every real-API run failing "no slide topics
// after reconciliation" because no returned tag matched knownTags until brackets were stripped).
// Also echoes the parsed chunk index back as chunk_indices, exercising the real scoped-grounding
// path (see groundingText in outline.go) rather than always falling back to full chapter text.
// When injectUnknownTagInReconcile is set, appends one extra entry tagged with a chapter tag that
// doesn't exist even after stripping, to test reconcileOutline's drop-and-warn path.
func (s *protoDeckStubLLM) stubReconcileOutline(prompt string) string {
	matches := reReconcileLine.FindAllStringSubmatch(prompt, -1)
	entries := make([]string, 0, len(matches)+1)
	for _, m := range matches {
		entries = append(entries, fmt.Sprintf(`{"tag":"[%s]","title":%q,"focus":%q,"chunk_indices":[%s]}`, m[1], m[3], m[4], m[2]))
	}
	if s.injectUnknownTagInReconcile {
		entries = append(entries, `{"tag":"bogus-tag","title":"Ghost","focus":"f"}`)
	}
	if s.reconcileEntryAsRawString {
		entries = append(entries, `"just a title string"`)
	}
	return fmt.Sprintf(`{"outline":[%s],"warnings":[]}`, strings.Join(entries, ","))
}

// stubAgenda returns a fixed 3-bullet agenda by default, or agendaBulletCount bullets when set,
// to test generateAgenda's 3-8 bullet-count validation.
func (s *protoDeckStubLLM) stubAgenda() string {
	n := 3
	if s.agendaBulletCount != 0 {
		n = s.agendaBulletCount
	}
	bullets := make([]string, n)
	for i := range bullets {
		bullets[i] = fmt.Sprintf(`"item %d"`, i+1)
	}
	return fmt.Sprintf(`{"deck_title":"Deck","agenda":[%s]}`, strings.Join(bullets, ","))
}

func (s *protoDeckStubLLM) stubExpandBatch(prompt string) string {
	s.expandCalls++
	if s.expandEmptyFirstCall && s.expandCalls == 1 {
		return `{"slides":[]}`
	}
	if s.expandTruncatedFirstCall && s.expandCalls == 1 {
		return `{"slides":[{"bullets":[{"text":"a","level":0}]` // deliberately truncated mid-object
	}
	n := len(rePlannedSlideLine.FindAllString(prompt, -1))
	slides := make([]string, n)
	for i := range slides {
		slides[i] = `{"bullets":[{"text":"a","level":0}]}`
	}
	if s.expandSubBullet && s.expandCalls == 1 && n > 0 {
		slides[0] = `{"bullets":[{"text":"a","level":0},{"text":"sub","level":1}]}`
	}
	return fmt.Sprintf(`{"slides":[%s]}`, strings.Join(slides, ","))
}

// stubSummary returns one bullet per chapter heading in prompt (a fixed 1 if empty), or zero
// bullets when summaryEmpty is set, to test expandSummary's no-bullets error.
func (s *protoDeckStubLLM) stubSummary(prompt string) string {
	if s.summaryEmpty {
		return `{"bullets":[]}`
	}
	n := len(reChapterHeading.FindAllString(prompt, -1))
	if n == 0 {
		n = 1
	}
	bullets := make([]string, n)
	for i := range bullets {
		bullets[i] = `"a"`
	}
	return fmt.Sprintf(`{"bullets":[%s]}`, strings.Join(bullets, ","))
}

func TestGenerateProtoDeck_Table(t *testing.T) {
	t.Parallel()

	chapters := []distill.ProtoChapterInput{{Tag: "ch1", ModuleName: "Signals", Overview: "o", Text: "t"}}

	tests := []struct {
		name         string
		llm          *protoDeckStubLLM
		chapters     []distill.ProtoChapterInput
		minSlides    int
		maxSlides    int
		wantErr      bool
		errLike      string
		wantWarnLike string // if set, at least one returned warning must contain this
	}{
		{name: "happy path", llm: &protoDeckStubLLM{chunkOutlineCount: 3}, chapters: chapters, minSlides: 3, maxSlides: 8},
		{name: "no chapters", llm: &protoDeckStubLLM{}, chapters: nil, minSlides: 3, maxSlides: 8, wantErr: true, errLike: "no chapters"},
		{name: "invalid slide range", llm: &protoDeckStubLLM{}, chapters: chapters, minSlides: 8, maxSlides: 3, wantErr: true, errLike: "invalid slide range"},
		{name: "llm error", llm: &protoDeckStubLLM{err: fmt.Errorf("boom")}, chapters: chapters, minSlides: 3, maxSlides: 8, wantErr: true, errLike: "llm complete"},
		{
			// The chapter's Text ("t") is short enough to produce exactly one chunk; that
			// chunk's stub outline call returns zero entries, so the joined list across the
			// whole chapter is empty before reconciliation is ever attempted.
			name: "no topics in any chunk is a hard failure", llm: &protoDeckStubLLM{chunkOutlineCount: 0}, chapters: chapters,
			minSlides: 5, maxSlides: 8, wantErr: true, errLike: "no slide topics",
		},
		{
			// Each chunk gets a small target, but there's no chapter-level cap on how many
			// chunks a chapter has or how their per-chunk counts sum — a single-chunk count
			// this high is unrealistic in practice but exercises the same "advisory, not
			// truncated" path a multi-chunk chapter's summed count could hit for real.
			name: "count above max is a warning, not truncated", llm: &protoDeckStubLLM{chunkOutlineCount: 20}, chapters: chapters,
			minSlides: 3, maxSlides: 8, wantWarnLike: "outside the requested 3-8 range",
		},
		{
			// Deck total = 1 agenda + 1 content (single chunk, 1 entry) + 1 summary = 3, outside
			// the requested 2-2 range — advisory warning, not the hard failure this used to be
			// before slide-count enforcement became advisory-only.
			name: "count outside range is a warning, not a hard failure", llm: &protoDeckStubLLM{chunkOutlineCount: 1}, chapters: chapters,
			minSlides: 2, maxSlides: 2, wantWarnLike: "deck has 3 slides, outside the requested 2-2 range",
		},
		{
			// reconcileOutline must defensively drop (not trust) any returned entry whose tag
			// doesn't match a known chapter, in case the LLM hallucinates one during merging.
			name: "reconcile entry with unknown tag is dropped as a warning", llm: &protoDeckStubLLM{chunkOutlineCount: 1, injectUnknownTagInReconcile: true}, chapters: chapters,
			minSlides: 3, maxSlides: 8, wantWarnLike: `unknown tag "bogus-tag", dropped`,
		},
		{
			// outlineEntry.UnmarshalJSON's bare-string fallback (Tag left empty) must not crash
			// reconcileOutline's parse — the resulting empty tag is then correctly dropped by the
			// same knownTags check as any other unrecognized tag.
			name: "reconcile entry as bare string is tolerated and dropped as a warning", llm: &protoDeckStubLLM{chunkOutlineCount: 1, reconcileEntryAsRawString: true}, chapters: chapters,
			minSlides: 3, maxSlides: 8, wantWarnLike: `unknown tag ""`,
		},
		{
			// generateAgenda validates the model returned 3-8 agenda bullets, same as the old
			// whole-chapter design's agenda validation.
			name: "agenda with too few bullets is an error", llm: &protoDeckStubLLM{chunkOutlineCount: 1, agendaBulletCount: 2}, chapters: chapters,
			minSlides: 3, maxSlides: 8, wantErr: true, errLike: "agenda has 2 bullets, need 3-8",
		},
		{
			// expandSummary requires at least one summary bullet.
			name: "empty summary is an error", llm: &protoDeckStubLLM{chunkOutlineCount: 1, summaryEmpty: true}, chapters: chapters,
			minSlides: 3, maxSlides: 8, wantErr: true, errLike: "summary has no bullets",
		},
		{
			// expandBatch retries once when the model returns a schema-valid but empty slides
			// response (observed in practice against the real OpenAI API) — the retry succeeds
			// and generation completes normally rather than failing on the first empty response.
			name: "expand batch retries once on empty response", llm: &protoDeckStubLLM{chunkOutlineCount: 1, expandEmptyFirstCall: true}, chapters: chapters,
			minSlides: 3, maxSlides: 8,
		},
		{
			// expandBatch retries once when the model's response content is truncated mid-JSON
			// (observed in practice against the real OpenAI API, distinct from the empty-response
			// case above: the outer HTTP response is valid, but unmarshalRepaired fails to parse
			// the inner content string at all) — the retry succeeds and generation completes
			// normally rather than failing on the first parse error.
			name: "expand batch retries once on truncated response", llm: &protoDeckStubLLM{chunkOutlineCount: 1, expandTruncatedFirstCall: true}, chapters: chapters,
			minSlides: 3, maxSlides: 8,
		},
		{
			// The automated post-generation review is advisory: a failure there must not throw
			// away an otherwise-successful generation, unlike every other LLM call in this
			// pipeline (whose output is literally part of the deck).
			name: "review failure is a warning, not an error", llm: &protoDeckStubLLM{chunkOutlineCount: 1, reviewFails: true}, chapters: chapters,
			minSlides: 3, maxSlides: 8, wantWarnLike: "automated deck review could not complete",
		},
		{
			// A review response reviewDeck can't parse (distinct from an outright Complete error
			// above) must be just as advisory — same non-fatal treatment, different failure point
			// inside reviewDeck itself.
			name: "review response that fails to parse is a warning, not an error", llm: &protoDeckStubLLM{chunkOutlineCount: 1, reviewMalformed: true}, chapters: chapters,
			minSlides: 3, maxSlides: 8, wantWarnLike: "automated deck review could not complete",
		},
		{
			// When the review call finds a real issue, it must come back as a warning formatted
			// "[severity] slide_title: description", not be silently dropped.
			name: "review issue is surfaced as a formatted warning", llm: &protoDeckStubLLM{chunkOutlineCount: 1, reviewIssues: true}, chapters: chapters,
			minSlides: 3, maxSlides: 8, wantWarnLike: "[high] Vector Magnitude: formula is wrong",
		},
	}

	for _, tt := range tests {

		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			got, warnings, err := distill.GenerateProtoDeck(t.Context(), tt.llm, tt.chapters, tt.minSlides, tt.maxSlides)
			if (err != nil) != tt.wantErr {
				t.Fatalf("error=%v wantErr=%v", err, tt.wantErr)
			}
			if tt.errLike != "" && (err == nil || !strings.Contains(err.Error(), tt.errLike)) {
				t.Fatalf("expected error containing %q, got %v", tt.errLike, err)
			}
			if !tt.wantErr && got == "" {
				t.Fatal("expected non-empty deck")
			}
			if tt.wantWarnLike != "" {
				found := false
				for _, w := range warnings {
					if strings.Contains(w, tt.wantWarnLike) {
						found = true
						break
					}
				}
				if !found {
					t.Fatalf("expected a warning containing %q, got %v", tt.wantWarnLike, warnings)
				}
			}
		})
	}
}

// TestGenerateProtoDeck_CallSequence asserts the exact call sequence for a chapter whose Text
// splits into 3 chunks (one chunk-outline call each, in order, then one reconcile call, one
// agenda call, then expand batches, then summary, then the final automated review pass) — a
// structurally different assertion (call order, not error/warning shape) from
// TestGenerateProtoDeck_Table, so it's kept as its own function rather than folded into that
// table.
func TestGenerateProtoDeck_CallSequence(t *testing.T) {
	t.Parallel()

	// 3 paragraphs of 3000 chars each: splitIntoChunks (chunk.go), given outlineChunkChars =
	// 4000, packs at most one 3000-char paragraph per chunk (two together would exceed 4000),
	// so this deterministically produces exactly 3 chunks.
	text := strings.Repeat("a", 3000) + "\n\n" + strings.Repeat("b", 3000) + "\n\n" + strings.Repeat("c", 3000)
	chapters := []distill.ProtoChapterInput{{Tag: "ch1", ModuleName: "Signals", Overview: "o", Text: text}}
	llm := &protoDeckStubLLM{chunkOutlineCount: 3}
	_, _, err := distill.GenerateProtoDeck(t.Context(), llm, chapters, 3, 20)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	wantPrefix := []string{"chunk-outline", "chunk-outline", "chunk-outline", "reconcile", "agenda"}
	if len(llm.calls) < len(wantPrefix)+2 {
		t.Fatalf("expected at least %d calls, got %v", len(wantPrefix)+2, llm.calls)
	}
	for i, want := range wantPrefix {
		if llm.calls[i] != want {
			t.Fatalf("call %d: got %q, want %q (full sequence: %v)", i, llm.calls[i], want, llm.calls)
		}
	}
	if llm.calls[len(llm.calls)-1] != "review" {
		t.Fatalf("expected last call to be review, got %v", llm.calls)
	}
	if llm.calls[len(llm.calls)-2] != "summary" {
		t.Fatalf("expected second-to-last call to be summary, got %v", llm.calls)
	}
	for _, c := range llm.calls[len(wantPrefix) : len(llm.calls)-2] {
		if c != "expand" {
			t.Fatalf("expected all calls between agenda and summary to be expand, got %v", llm.calls)
		}
	}
}

// TestGenerateProtoDeck_DuplicateTitlesAreDisambiguated proves generateOutlineChunked guarantees
// unique slide titles even when the model doesn't — a real accessibility requirement (a screen
// reader or a PPTX's slide-navigation pane can't distinguish two identically-titled slides), not
// just a cosmetic nicety. stubChunkOutline titles every chunk's entries "Slide 1", "Slide 2", ...
// starting over at 1 for each chunk, and stubReconcileOutline echoes titles back verbatim with no
// disambiguation logic of its own — so a 2-chunk chapter with chunkOutlineCount: 1 naturally
// produces two entries both titled "Slide 1" reaching reconcile's output, exactly the collision
// disambiguateDuplicateTitles must catch.
func TestGenerateProtoDeck_DuplicateTitlesAreDisambiguated(t *testing.T) {
	t.Parallel()

	// 2 paragraphs of 3000 chars each: same splitIntoChunks sizing as
	// TestGenerateProtoDeck_CallSequence, deterministically producing exactly 2 chunks.
	text := strings.Repeat("a", 3000) + "\n\n" + strings.Repeat("b", 3000)
	chapters := []distill.ProtoChapterInput{{Tag: "ch1", ModuleName: "Signals", Overview: "o", Text: text}}
	llm := &protoDeckStubLLM{chunkOutlineCount: 1}
	deck, _, err := distill.GenerateProtoDeck(t.Context(), llm, chapters, 3, 20)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	_, _, slides, err := distill.ParseProtoDeck(deck)
	if err != nil {
		t.Fatalf("parse generated deck: %v", err)
	}
	titles := make([]string, len(slides))
	for i, s := range slides {
		titles[i] = s.Title
	}
	seen := make(map[string]bool, len(titles))
	for _, title := range titles {
		if seen[title] {
			t.Fatalf("duplicate slide title %q in generated deck, titles: %v", title, titles)
		}
		seen[title] = true
	}
	if titles[0] != "Slide 1" || titles[1] != "Slide 1 (2)" {
		t.Fatalf("got titles %v, want [\"Slide 1\", \"Slide 1 (2)\", ...]", titles)
	}
}

// TestGenerateProtoDeck_SubBulletRoundTrips checks a level-1 sub-bullet survives the full
// pipeline: expandOutline's markdown output must indent it ("  - text", see writeBulletLine), and
// ParseProtoDeck/bulletLines must read that indent back out into Slide.Content with the same
// leading-two-space convention (see bulletLines' doc comment) — the exact shape
// pptx.splitBullets expects on the render side.
func TestGenerateProtoDeck_SubBulletRoundTrips(t *testing.T) {
	t.Parallel()

	chapters := []distill.ProtoChapterInput{{Tag: "ch1", ModuleName: "Signals", Overview: "o", Text: "t"}}
	llm := &protoDeckStubLLM{chunkOutlineCount: 1, expandSubBullet: true}
	deck, _, err := distill.GenerateProtoDeck(t.Context(), llm, chapters, 3, 8)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	if !strings.Contains(deck, "\n  - sub\n") {
		t.Fatalf("expected indented sub-bullet in generated deck markdown, got:\n%s", deck)
	}

	_, _, slides, err := distill.ParseProtoDeck(deck)
	if err != nil {
		t.Fatalf("parse generated deck: %v", err)
	}
	found := false
	for _, s := range slides {
		if strings.Contains(s.Content, "\n  sub") || strings.HasPrefix(s.Content, "  sub") {
			found = true
		}
	}
	if !found {
		t.Fatalf("expected a slide's Content to contain a \"  sub\" (two-space-indented) line, got slides: %+v", slides)
	}
}

// TestGenerateProtoDeck_ExpandBatchGroundingScopedToOwnChunk proves expandBatch's grounding text
// is actually restricted to the chunk(s) a batch's entries were planned from, not the whole
// chapter — not just that the plumbing compiles and runs, but that cross-chunk content leakage
// doesn't happen. Uses the same 2-chunk char-length fixture technique as
// TestGenerateProtoDeck_CallSequence, with each chunk's text carrying a unique marker string
// nowhere else in the chapter, and chunkOutlineCount set to exactly expandBatchSize so
// expandOutline's batching aligns precisely on chunk boundaries (batch 1 = chunk 1's entries,
// batch 2 = chunk 2's).
func TestGenerateProtoDeck_ExpandBatchGroundingScopedToOwnChunk(t *testing.T) {
	t.Parallel()

	chunk1 := "MARKER_CHUNK_ONE " + strings.Repeat("a", 3000)
	chunk2 := "MARKER_CHUNK_TWO " + strings.Repeat("b", 3000)
	chapters := []distill.ProtoChapterInput{{Tag: "ch1", ModuleName: "Signals", Overview: "o", Text: chunk1 + "\n\n" + chunk2}}
	llm := &protoDeckStubLLM{chunkOutlineCount: 6}
	_, _, err := distill.GenerateProtoDeck(t.Context(), llm, chapters, 3, 20)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	if len(llm.expandPrompts) != 2 {
		t.Fatalf("expected 2 expand-batch calls (one per chunk), got %d: %v", len(llm.expandPrompts), llm.expandPrompts)
	}
	batch1, batch2 := llm.expandPrompts[0], llm.expandPrompts[1]
	if !strings.Contains(batch1, "MARKER_CHUNK_ONE") || strings.Contains(batch1, "MARKER_CHUNK_TWO") {
		t.Fatalf("batch 1 should ground on chunk 1 only, got: %s", batch1)
	}
	if !strings.Contains(batch2, "MARKER_CHUNK_TWO") || strings.Contains(batch2, "MARKER_CHUNK_ONE") {
		t.Fatalf("batch 2 should ground on chunk 2 only, got: %s", batch2)
	}
}

func TestParseProtoDeck_RoundTripsGenerateProtoDeck(t *testing.T) {
	t.Parallel()

	title, agenda, slides, err := distill.ParseProtoDeck(validDeck(5))
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if title != "Deck" {
		t.Fatalf("got title %q, want %q", title, "Deck")
	}
	if len(agenda) != 1 || agenda[0] != "a" {
		t.Fatalf("got agenda %v, want [\"a\"]", agenda)
	}
	wantSlides := []distill.Slide{
		{Title: "Slide 2", Content: "a", Tag: "ch1"},
		{Title: "Slide 3", Content: "a", Tag: "ch1"},
		{Title: "Slide 4", Content: "a", Tag: "ch1"},
		{Title: "Summary", Content: "a", Tag: "summary"},
	}
	if len(slides) != len(wantSlides) {
		t.Fatalf("got %d slides, want %d: %+v", len(slides), len(wantSlides), slides)
	}
	for i, want := range wantSlides {
		if slides[i] != want {
			t.Fatalf("slide %d: got %+v, want %+v", i, slides[i], want)
		}
	}
}

func TestParseProtoDeck_Table(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		in      string
		wantErr bool
	}{
		{name: "empty markdown", in: "", wantErr: true},
		{name: "no meta markers at all", in: "# Just A Title\n\nSome prose, no slides.\n", wantErr: true},
		{
			name: "hand-written deck, loose spacing",
			in: "# My Deck\n---\n<!-- meta: 1 agenda -->\n# Agenda\n- one\n- two\n---\n" +
				"<!-- meta: 2 ch01 -->\n# A Slide\n- bullet\n",
		},
		{
			// A stray block with no meta marker at all (e.g. leftover prose between separators)
			// must be silently skipped, not break parsing of the valid blocks around it.
			name: "stray block without meta marker is skipped",
			in: "# My Deck\n---\n<!-- meta: 1 agenda -->\n# Agenda\n- one\n- two\n---\n" +
				"Some stray prose with no meta marker at all.\n---\n" +
				"<!-- meta: 2 ch01 -->\n# A Slide\n- bullet\n",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			_, _, _, err := distill.ParseProtoDeck(tt.in)
			if (err != nil) != tt.wantErr {
				t.Fatalf("error=%v wantErr=%v", err, tt.wantErr)
			}
		})
	}
}

func TestParseProtoDeck_HandWrittenLooseSpacing(t *testing.T) {
	t.Parallel()

	in := "# My Deck\n---\n<!-- meta: 1 agenda -->\n# Agenda\n- one\n- two\n---\n" +
		"<!-- meta: 2 ch01 -->\n# A Slide\n- bullet\n"

	title, agenda, slides, err := distill.ParseProtoDeck(in)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if title != "My Deck" {
		t.Fatalf("got title %q, want %q", title, "My Deck")
	}
	if len(agenda) != 2 || agenda[0] != "one" || agenda[1] != "two" {
		t.Fatalf("got agenda %v", agenda)
	}
	if len(slides) != 1 || slides[0] != (distill.Slide{Title: "A Slide", Content: "bullet", Tag: "ch01"}) {
		t.Fatalf("got slides %+v", slides)
	}
}

func TestParseProtoDeck_MermaidDiagram(t *testing.T) {
	t.Parallel()

	in := "# My Deck\n---\n<!-- meta: 1 agenda -->\n# Agenda\n- one\n- two\n- three\n---\n" +
		"<!-- meta: 2 ch01 -->\n# Request lifecycle\n<!-- alt: Client sends a request to an API, which queries a database and responds to client. -->\n" +
		"> The API mediates every database request.\n```mermaid\nflowchart LR\n  Client --> API --> Database\n```\n"

	_, _, slides, err := distill.ParseProtoDeck(in)
	if err != nil {
		t.Fatalf("parse diagram deck: %v", err)
	}
	want := distill.Slide{
		Title: "Request lifecycle",
		Tag:   "ch01",
		Diagram: &distill.Diagram{
			Source:  "flowchart LR\n  Client --> API --> Database",
			Alt:     "Client sends a request to an API, which queries a database and responds to client.",
			Caption: "The API mediates every database request.",
		},
	}
	if len(slides) != 1 || !reflect.DeepEqual(slides[0], want) {
		t.Fatalf("slides=%+v, want [%+v]", slides, want)
	}
}

func TestParseProtoDeck_MermaidDiagramFrontmatter(t *testing.T) {
	t.Parallel()

	in := "# My Deck\n---\n<!-- meta: 1 agenda -->\n# Agenda\n- one\n- two\n- three\n---\n" +
		"<!-- meta: 2 ch01 -->\n# Themed lifecycle\n<!-- alt: Client sends a request to an API, which queries a database and responds to client. -->\n" +
		"> The API mediates every database request.\n```mermaid\n---\ntitle: Lifecycle\n---\nflowchart LR\n  Client --> API --> Database\n```\n"

	_, _, slides, err := distill.ParseProtoDeck(in)
	if err != nil {
		t.Fatalf("parse diagram deck with frontmatter: %v", err)
	}
	want := distill.Slide{
		Title: "Themed lifecycle",
		Tag:   "ch01",
		Diagram: &distill.Diagram{
			Source:  "---\ntitle: Lifecycle\n---\nflowchart LR\n  Client --> API --> Database",
			Alt:     "Client sends a request to an API, which queries a database and responds to client.",
			Caption: "The API mediates every database request.",
		},
	}
	if len(slides) != 1 || !reflect.DeepEqual(slides[0], want) {
		t.Fatalf("slides=%+v, want [%+v]", slides, want)
	}
}

func TestParseProtoDeck_MermaidDiagramValidation(t *testing.T) {
	t.Parallel()

	prefix := "# My Deck\n---\n<!-- meta: 1 agenda -->\n# Agenda\n- one\n- two\n- three\n---\n<!-- meta: 2 ch01 -->\n# Diagram\n"
	tests := []struct {
		name string
		body string
		want string
	}{
		{name: "missing alt text", body: "> caption\n```mermaid\nflowchart LR\n A --> B\n```", want: "requires a non-empty"},
		{name: "missing caption", body: "<!-- alt: diagram -->\n```mermaid\nflowchart LR\n A --> B\n```", want: "caption line"},
		{name: "empty diagram", body: "<!-- alt: diagram -->\n> caption\n```mermaid\n```", want: "cannot be empty"},
		{name: "diagram bullet", body: "<!-- alt: diagram -->\n> caption\n- forbidden\n```mermaid\nflowchart LR\n A --> B\n```", want: "cannot contain bullets"},
		{name: "caption not silently taken from a source line", body: "<!-- alt: diagram -->\n```mermaid\nflowchart LR\n> A --> B\n```", want: "caption line"},
		{name: "unterminated fence swallowing the rest of the deck", body: "<!-- alt: diagram -->\n> caption\n```mermaid\nflowchart LR\n A --> B", want: "unterminated"},
		{name: "two top-level mermaid fences in one block", body: "<!-- alt: diagram -->\n> caption\n```mermaid\nflowchart LR\n A --> B\n```\n```mermaid\nflowchart LR\n C --> D\n```", want: "more than one"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			_, _, _, err := distill.ParseProtoDeck(prefix + tt.body)
			if err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Fatalf("error=%v, want substring %q", err, tt.want)
			}
		})
	}
}

func TestParseProtoDeck_MermaidDiagramFenceContentNotScanned(t *testing.T) {
	t.Parallel()

	prefix := "# My Deck\n---\n<!-- meta: 1 agenda -->\n# Agenda\n- one\n- two\n- three\n---\n<!-- meta: 2 ch01 -->\n# Diagram\n" +
		"<!-- alt: diagram -->\n> caption\n"
	tests := []struct {
		name   string
		fence  string
		source string
	}{
		{name: "yaml frontmatter list", fence: "```", source: "---\nconfig:\n  items:\n    - one\n    - two\n---\nflowchart LR\n A --> B"},
		{name: "mindmap syntax", fence: "```", source: "mindmap\n  root\n    - child one\n    - child two"},
		{name: "fence content resembling an alt comment", fence: "```", source: "flowchart LR\n A --> B\n%% <!-- alt: not the real one -->"},
		{name: "four-backtick fence", fence: "````", source: "flowchart LR\n A --> B"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			in := prefix + tt.fence + "mermaid\n" + tt.source + "\n" + tt.fence
			_, _, slides, err := distill.ParseProtoDeck(in)
			if err != nil {
				t.Fatalf("parse: %v", err)
			}
			if len(slides) != 1 || slides[0].Diagram == nil || slides[0].Diagram.Source != tt.source {
				t.Fatalf("slides=%+v, want one diagram slide with Source %q", slides, tt.source)
			}
		})
	}
}

func TestParseProtoDeck_NestedFenceExamples(t *testing.T) {
	t.Parallel()

	prefix := "# My Deck\n---\n<!-- meta: 1 agenda -->\n# Agenda\n- one\n- two\n- three\n---\n"
	tests := []struct {
		name        string
		block       string
		wantContent string
		wantSource  string
	}{
		{
			name: "bare four-backtick fence wraps an inert three-backtick example containing a separator",
			block: "<!-- meta: 2 ch01 -->\n# Documenting Mermaid\n- An example:\n" +
				"````\n---\ntitle: literal, not real frontmatter\n---\n```mermaid\nflowchart LR\n  A --> B\n```\n````\n",
			wantContent: "An example:",
		},
		{
			name: "markdown-labeled four-backtick fence wraps the same inert example",
			block: "<!-- meta: 2 ch01 -->\n# Documenting Mermaid\n- An example:\n" +
				"````markdown\n```mermaid\nflowchart LR\n  A --> B\n```\n````\n",
			wantContent: "An example:",
		},
		{
			name: "a real mermaid fence following an inert nested example in the same block",
			block: "<!-- meta: 2 ch01 -->\n# Real Diagram\n````\n```mermaid\nnot the real one\n```\n````\n" +
				"<!-- alt: real one -->\n> caption\n```mermaid\nflowchart LR\n  X --> Y\n```\n",
			wantSource: "flowchart LR\n  X --> Y",
		},
		{
			name: "a line starting with an inline code span is not misread as a fence opener",
			block: "<!-- meta: 2 ch01 -->\n# Prose\n- Real point\n" +
				"```mermaid``` is the opener, mentioned here only in passing.\n",
			wantContent: "Real point",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			_, _, slides, err := distill.ParseProtoDeck(prefix + tt.block)
			if err != nil {
				t.Fatalf("parse: %v", err)
			}
			if len(slides) != 1 {
				t.Fatalf("slides=%+v, want exactly one", slides)
			}
			switch {
			case tt.wantContent != "":
				if slides[0].Diagram != nil || slides[0].Content != tt.wantContent {
					t.Fatalf("slide=%+v, want a content slide with Content %q", slides[0], tt.wantContent)
				}
			case tt.wantSource != "":
				if slides[0].Diagram == nil || slides[0].Diagram.Source != tt.wantSource {
					t.Fatalf("slide=%+v, want a diagram slide with Source %q", slides[0], tt.wantSource)
				}
			}
		})
	}
}

func TestParseProtoDeck_NestedFenceExampleDoesNotSwallowTheNextSlide(t *testing.T) {
	t.Parallel()

	in := "# My Deck\n---\n<!-- meta: 1 agenda -->\n# Agenda\n- one\n- two\n- three\n---\n" +
		"<!-- meta: 2 ch01 -->\n# Documenting Mermaid\n- A mermaid fence starts with:\n" +
		"````\n```mermaid\n````\n---\n<!-- meta: 3 ch01 -->\n# Next Slide\n- another bullet\n"

	_, _, slides, err := distill.ParseProtoDeck(in)
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	want := []distill.Slide{
		{Title: "Documenting Mermaid", Content: "A mermaid fence starts with:", Code: "```mermaid", Tag: "ch01"},
		{Title: "Next Slide", Content: "another bullet", Tag: "ch01"},
	}
	if !reflect.DeepEqual(slides, want) {
		t.Fatalf("slides=%+v, want %+v", slides, want)
	}
}

func TestAutoSlideRange(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name     string
		chapters []distill.ProtoChapterInput
		wantMin  int
		wantMax  int
	}{
		{
			name:     "no chapters",
			chapters: nil,
			wantMin:  8, // minContentSlides(6) + 2
			wantMax:  8, // target 0 clamps to minContentSlides on both ends
		},
		{
			name:     "thin chapter clamps to floor",
			chapters: []distill.ProtoChapterInput{{Text: strings.Repeat("x", 200)}},
			wantMin:  8,
			wantMax:  8,
		},
		{
			name: "calibration chapter (~14.2K chars, 9-section zyBooks chapter)",
			// Real distilled ch01: 9 sections, ~94-page source, condenses to ~14.2K chars.
			// target = 14200/400 = 35; min = floor(35*0.85) = 29; max = ceil-ish(35*1.25) = 43.
			chapters: []distill.ProtoChapterInput{{Text: strings.Repeat("x", 14200)}},
			wantMin:  31, // 35*85/100 (int division) + 2
			wantMax:  45, // 35*125/100 + 2
		},
		{
			name: "multiple chapters sum text length",
			chapters: []distill.ProtoChapterInput{
				{Text: strings.Repeat("x", 7100)},
				{Text: strings.Repeat("x", 7100)},
			},
			wantMin: 31,
			wantMax: 45,
		},
		{
			name:     "huge chapter clamps to ceiling",
			chapters: []distill.ProtoChapterInput{{Text: strings.Repeat("x", 10_000_000)}},
			wantMin:  122, // maxContentSlides(120) + 2
			wantMax:  122,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			gotMin, gotMax := distill.AutoSlideRange(tt.chapters)
			if gotMin != tt.wantMin || gotMax != tt.wantMax {
				t.Fatalf("AutoSlideRange() = (%d, %d), want (%d, %d)", gotMin, gotMax, tt.wantMin, tt.wantMax)
			}
			if gotMin > gotMax {
				t.Fatalf("AutoSlideRange() min %d > max %d", gotMin, gotMax)
			}
		})
	}
}

func TestParseProtoDeck_FencedCodeAndNumberedLists(t *testing.T) {
	t.Parallel()

	const head = "# Deck\n\n---\n\n<!-- meta: 1 agenda -->\n# Agenda\n\n- a\n\n---\n\n<!-- meta: 2 ch01 -->\n"
	tests := []struct {
		name string
		body string
		want distill.Slide
	}{
		{
			name: "code only",
			body: "# Hello\n\n```c\n#include <stdio.h>\n\nint main(void) {\n    return 0;\n}\n```\n",
			want: distill.Slide{Title: "Hello", Code: "#include <stdio.h>\n\nint main(void) {\n    return 0;\n}", Tag: "ch01"},
		},
		{
			name: "bullets then code; code lines are not headings or bullets",
			body: "# Hello\n\n- first\n\n```sh\n# a comment\n- not a bullet\n```\n\n- second\n",
			want: distill.Slide{Title: "Hello", Content: "first\nsecond", Code: "# a comment\n- not a bullet", Tag: "ch01"},
		},
		{
			name: "two fences are joined by a blank line",
			body: "# Hello\n```c\nint a;\n```\n```c\nint b;\n```\n",
			want: distill.Slide{Title: "Hello", Code: "int a;\n\nint b;", Tag: "ch01"},
		},
		{
			name: "nested longer fence keeps inner fence as code",
			body: "# Hello\n````md\n```c\nint a;\n```\n````\n",
			want: distill.Slide{Title: "Hello", Code: "```c\nint a;\n```", Tag: "ch01"},
		},
		{
			name: "tilde fence keeps dash and hash lines as code",
			body: "# Hello\n\n~~~sh\n# a comment\n- not a bullet\n~~~\n",
			want: distill.Slide{Title: "Hello", Code: "# a comment\n- not a bullet", Tag: "ch01"},
		},
		{
			name: "tilde fence is not closed by backticks",
			body: "# Hello\n\n~~~md\n```\n- not a bullet\n```\n~~~\n",
			want: distill.Slide{Title: "Hello", Code: "```\n- not a bullet\n```", Tag: "ch01"},
		},
		{
			name: "backtick fence is not closed by tildes",
			body: "# Hello\n\n```md\n~~~\n- not a bullet\n~~~\n```\n",
			want: distill.Slide{Title: "Hello", Code: "~~~\n- not a bullet\n~~~", Tag: "ch01"},
		},
		{
			name: "tilde fence needs a closing run at least as long",
			body: "# Hello\n\n~~~~\n~~~\n- x\n~~~~\n",
			want: distill.Slide{Title: "Hello", Code: "~~~\n- x", Tag: "ch01"},
		},
		{
			name: "fence indented in a list item strips that indent from code",
			body: "# Hello\n\n- item\n  ```c\n  if (x) {\n      y();\n  }\n  ```\n",
			want: distill.Slide{Title: "Hello", Content: "item", Code: "if (x) {\n    y();\n}", Tag: "ch01"},
		},
		{
			name: "fence indent strips only up to the fence indent",
			body: "# Hello\n\n  ```c\nint a;\n    int b;\n  ```\n",
			want: distill.Slide{Title: "Hello", Code: "int a;\n  int b;", Tag: "ch01"},
		},
		{
			name: "numbered list items keep their prefix",
			body: "# Steps\n\n1. compile\n2. link\n  3) sub step\n- plain\n",
			want: distill.Slide{Title: "Steps", Content: "1. compile\n2. link\n  3) sub step\nplain", Tag: "ch01"},
		},
		{
			name: "title with inline code keeps its backticks in the parsed title",
			body: "# The `malloc` family\n\n- x\n",
			want: distill.Slide{Title: "The `malloc` family", Content: "x", Tag: "ch01"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			_, _, slides, err := distill.ParseProtoDeck(head + tt.body)
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if len(slides) != 1 || slides[0] != tt.want {
				t.Fatalf("got %+v, want %+v", slides, tt.want)
			}
		})
	}
}

func TestParseProtoDeck_UnclosedFenceAtEndOfSlide(t *testing.T) {
	t.Parallel()

	const head = "# Deck\n\n---\n\n<!-- meta: 1 agenda -->\n# Agenda\n\n- a\n\n---\n\n<!-- meta: 2 ch01 -->\n"
	tests := []struct {
		name string
		body string
	}{
		{name: "backtick fence", body: "# Hello\n\n```c\nint a;\n"},
		{name: "tilde fence", body: "# Hello\n\n~~~c\nint a;\n"},
		{name: "tilde fence closed only by backticks", body: "# Hello\n\n~~~c\nint a;\n```\n"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			_, _, _, err := distill.ParseProtoDeck(head + tt.body)
			if err == nil || !strings.Contains(err.Error(), "unterminated fenced code block") {
				t.Fatalf("err = %v, want unterminated fenced code block error", err)
			}
		})
	}
}
