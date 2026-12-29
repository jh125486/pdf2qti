package itembank

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"sort"
	"strings"
	"time"
)

// VerifyRequest asks for a read-only comparison of a live Item Bank with the
// QTI package it was imported from.
type VerifyRequest struct {
	BaseURL          string
	BrowserURL       string
	ChromeProfileDir string
	Username         string
	Password         string
	CourseID         string
	// BankName is the exact bank name. BankID, when known (right after an
	// import), skips the search and opens the bank directly.
	BankName string
	BankID   string
	Package  string
	// Append says the bank may hold questions beyond the package (an import
	// with --on-existing=append): live-only questions are then not differences.
	Append bool
	// ExpectedQuestions, when positive, is the number of question items the
	// import counted in the package; reading a different number fails.
	ExpectedQuestions int
	// Timeout bounds the whole run. Zero keeps the automatic budget.
	Timeout time.Duration
}

// VerifyResult is the outcome of a verification.
type VerifyResult struct {
	BankURL          string
	BankID           string
	PackageQuestions int
	LiveQuestions    int
	Differences      []Difference
	// Warnings list what could not be verified (the key and choices of short
	// answer, essay, matching and numeric questions); they are not differences.
	Warnings []string
}

// Err is nil when the live bank matches the package, otherwise a *VerifyError
// listing every difference.
func (r VerifyResult) Err() error { //nolint:gocritic // a small read-only result; callers use value literals
	if len(r.Differences) == 0 {
		return nil
	}
	return &VerifyError{Result: r}
}

// Verifier reads a bank from Canvas (changing nothing) and compares it with a
// QTI package.
type Verifier interface {
	VerifyBank(context.Context, *VerifyRequest) (VerifyResult, error)
}

// VerifyError is returned for a bank that does not match its package.
type VerifyError struct{ Result VerifyResult }

// Error lists every difference, one per line.
func (e *VerifyError) Error() string {
	var b strings.Builder
	fmt.Fprintf(&b, "the live Item Bank differs from the package in %d place(s) (package: %d questions, live: %d questions)", len(e.Result.Differences), e.Result.PackageQuestions, e.Result.LiveQuestions)
	if e.Result.BankURL != "" {
		fmt.Fprintf(&b, " at %s", e.Result.BankURL)
	}
	for _, d := range e.Result.Differences {
		b.WriteString("\n  - ")
		b.WriteString(d.String())
	}
	return b.String()
}

// DifferenceKind classifies a Difference.
type DifferenceKind string

const (
	// DiffMissing is a package question with no live counterpart.
	DiffMissing DifferenceKind = "missing from Canvas"
	// DiffExtra is a live question the package does not have.
	DiffExtra DifferenceKind = "only in Canvas"
	// DiffStem is a live question whose stem differs from its package question.
	DiffStem DifferenceKind = "stem differs"
	// DiffType is a live question of another type.
	DiffType DifferenceKind = "type differs"
	// DiffChoices is a live question whose choices differ.
	DiffChoices DifferenceKind = "choices differ"
	// DiffKey is a live question with another answer key.
	DiffKey DifferenceKind = "answer key differs"
)

// Difference is one mismatch. Number is the package question's position (0 for
// a question only in Canvas).
type Difference struct {
	Number int
	Kind   DifferenceKind
	Detail string
}

// String renders the difference for a person.
func (d Difference) String() string {
	who := "live-only question"
	if d.Number > 0 {
		who = fmt.Sprintf("package question %d", d.Number)
	}
	return fmt.Sprintf("%s: %s: %s", who, d.Kind, d.Detail)
}

// liveEntryPage is one response of the bank-entries search the Canvas page makes
// when a bank is opened.
type liveEntryPage struct {
	Total   int         `json:"total"`
	Entries []liveEntry `json:"entries"`
}

type liveEntry struct {
	EntryType string `json:"entry_type"`
	Entry     struct {
		ItemBody         string `json:"item_body"`
		Title            string `json:"title"`
		UserResponseType string `json:"user_response_type"`
		// InteractionType names the question's kind more finely than
		// UserResponseType (an ordering question is not told apart by it).
		InteractionType string `json:"interaction_type_slug"`
		// Interaction is kept raw: its shape depends on the question type, so
		// it is decoded only for the types whose choices are read back.
		Interaction json.RawMessage `json:"interaction_data"`
		Scoring     struct {
			Value json.RawMessage `json:"value"`
		} `json:"scoring_data"`
	} `json:"entry"`
}

type liveChoice struct {
	ID       string `json:"id"`
	Position int    `json:"position"`
	ItemBody string `json:"item_body"`
}

// liveChoices decodes the choices of a choice question's interaction data.
// Absent or null interaction data or choices are no choices; any other shape
// than an array of choices (Canvas sends an object keyed by id for ordering
// questions) is an error.
func liveChoices(interaction json.RawMessage) ([]liveChoice, error) {
	var data struct {
		Choices json.RawMessage `json:"choices"`
	}
	if err := json.Unmarshal(interaction, &data); err != nil && len(interaction) > 0 {
		return nil, err
	}
	var choices []liveChoice
	if len(data.Choices) > 0 {
		if err := json.Unmarshal(data.Choices, &choices); err != nil {
			return nil, err
		}
	}
	return choices, nil
}

// parseLiveEntryPage decodes one response of the bank-entries search.
func parseLiveEntryPage(body []byte) (liveEntryPage, error) {
	var page liveEntryPage
	if err := json.Unmarshal(body, &page); err != nil {
		return liveEntryPage{}, fmt.Errorf("decode the bank entries Canvas returned: %w", err)
	}
	return page, nil
}

// liveQuestion reduces a live entry to a Question.
func liveQuestion(e *liveEntry) Question {
	q := Question{Stem: NormalizeHTML(e.Entry.ItemBody)}
	if e.EntryType != "Item" {
		q.Kind, q.Other = KindOther, "entry of type "+e.EntryType
		return q
	}
	if strings.EqualFold(e.Entry.InteractionType, "ordering") {
		q.Kind, q.Other = KindOther, "question type Ordering"
		return q
	}
	switch e.Entry.UserResponseType {
	case "Boolean":
		// A null or missing value must not read as false.
		var value *bool
		if err := json.Unmarshal(e.Entry.Scoring.Value, &value); err != nil || value == nil {
			q.Kind, q.Other, q.Unreadable = KindOther, "true/false question without a readable answer", true
			return q
		}
		q.Kind = KindTrueFalse
		q.Correct = []string{fmt.Sprint(*value)}
	case "Uuid", "MultipleUuid":
		live, err := liveChoices(e.Entry.Interaction)
		if err != nil {
			q.Kind, q.Other, q.Unreadable = KindOther, "choice question whose choices could not be read", true
			return q
		}
		choiceText := make(map[string]string, len(live))
		choices := slices.Clone(live)
		sort.SliceStable(choices, func(i, j int) bool { return choices[i].Position < choices[j].Position })
		for _, c := range choices {
			n := NormalizeHTML(c.ItemBody)
			choiceText[c.ID] = n
			q.Choices = append(q.Choices, n)
		}
		q.Kind = KindSingle
		var ids []string
		if e.Entry.UserResponseType == "MultipleUuid" {
			q.Kind = KindMultiple
			_ = json.Unmarshal(e.Entry.Scoring.Value, &ids)
		} else {
			var id string
			_ = json.Unmarshal(e.Entry.Scoring.Value, &id)
			ids = []string{id}
		}
		for _, id := range ids {
			if t, ok := choiceText[id]; ok {
				q.Correct = append(q.Correct, t)
			} else {
				q.Correct = append(q.Correct, "(unknown choice "+id+")")
			}
		}
		slices.Sort(q.Correct)
		if q.Kind == KindSingle && isTrueFalseChoices(q.Choices) {
			q.Kind, q.Choices = KindTrueFalse, nil
			for i, c := range q.Correct {
				q.Correct[i] = strings.ToLower(c)
			}
		}
	default:
		q.Kind, q.Other = KindOther, "question type "+e.Entry.UserResponseType
	}
	return q
}

// Compare lists every difference between the package's questions and the live
// bank's. Questions are matched by normalized stem, duplicate stems as a
// multiset; a package question whose stem has no exact live match is paired
// with the closest remaining live stem (so lost text is reported with both
// texts) before it is called missing. With appendMode the live bank may hold
// more than the package.
func Compare(pkg, live []Question, appendMode bool) (diffs []Difference, warnings []string) {
	paired := pairQuestions(pkg, live)
	usedLive := make([]bool, len(live))
	for i := range pkg {
		q := &pkg[i]
		if paired[i] >= 0 {
			usedLive[paired[i]] = true
		}
		switch {
		case q.Kind == KindOther && paired[i] >= 0:
			// Short answer, essay, matching and numeric questions: the stem
			// must match, but the key and choices cannot be read back.
			diffs = append(diffs, otherQuestionDifferences(q, &live[paired[i]])...)
			warnings = append(warnings, fmt.Sprintf("question %d (%s): key/choices not verified", q.Number, q.Other))
		case paired[i] < 0:
			diffs = append(diffs, Difference{q.Number, DiffMissing, fmt.Sprintf("no live question matches stem %q", q.Stem)})
		default:
			diffs = append(diffs, questionDifferenceList(q, &live[paired[i]])...)
		}
	}
	if !appendMode {
		for j := range live {
			if !usedLive[j] {
				diffs = append(diffs, Difference{0, DiffExtra, fmt.Sprintf("stem %q", live[j].Stem)})
			}
		}
	}
	return diffs, warnings
}

// otherQuestionDifferences compares a question of a type verify-bank cannot read
// back: its stem and that the live question is of such a type too.
func otherQuestionDifferences(pkg, live *Question) []Difference {
	var diffs []Difference
	if pkg.Stem != live.Stem {
		diffs = append(diffs, Difference{pkg.Number, DiffStem, fmt.Sprintf("package stem %q, live stem %q", pkg.Stem, live.Stem)})
	}
	if live.Kind != KindOther || live.Unreadable {
		diffs = append(diffs, Difference{pkg.Number, DiffType, fmt.Sprintf("package %s, live %s", describeKind(pkg), describeKind(live))})
	}
	return diffs
}

// pairing tracks which package question is paired with which live question.
type pairing struct {
	pkg, live []Question
	paired    []int // per package question: the live index, or -1
	usedLive  []bool
}

func (p *pairing) take(i, j int) { p.paired[i], p.usedLive[j] = j, true }

// pairQuestions pairs each package question with a live one (its index, or -1),
// each live question at most once: identical questions first (so duplicate
// stems match as a multiset), then the same stem with something else
// different, then the closest remaining stems.
func pairQuestions(pkg, live []Question) []int {
	p := &pairing{pkg: pkg, live: live, paired: make([]int, len(pkg)), usedLive: make([]bool, len(live))}
	for i := range p.paired {
		p.paired[i] = -1
	}
	p.pairIdentical()
	p.pairSameStem()
	p.pairClosestStem()
	return p.paired
}

func (p *pairing) pairIdentical() {
	for i := range p.pkg {
		for j := range p.live {
			if !p.usedLive[j] && sameQuestion(&p.pkg[i], &p.live[j]) {
				p.take(i, j)
				break
			}
		}
	}
}

func (p *pairing) pairSameStem() {
	for i := range p.pkg {
		if p.paired[i] >= 0 {
			continue
		}
		best, bestScore := -1, -1
		for j := range p.live {
			if p.usedLive[j] || p.live[j].Stem != p.pkg[i].Stem {
				continue
			}
			if score := 4 - len(questionDifferences(&p.pkg[i], &p.live[j])); score > bestScore {
				best, bestScore = j, score
			}
		}
		if best >= 0 {
			p.take(i, best)
		}
	}
}

func (p *pairing) pairClosestStem() {
	type candidate struct {
		pkg, live int
		score     float64
	}
	var candidates []candidate
	live := make([]*stemProfile, len(p.live))
	for j := range p.live {
		if !p.usedLive[j] {
			live[j] = newStemProfile(p.live[j].Stem)
		}
	}
	for i := range p.pkg {
		if p.paired[i] >= 0 {
			continue
		}
		stem := newStemProfile(p.pkg[i].Stem)
		for j := range p.live {
			if p.usedLive[j] {
				continue
			}
			if score := stem.similarity(live[j]); score >= minStemSimilarity {
				candidates = append(candidates, candidate{i, j, score})
			}
		}
	}
	sort.SliceStable(candidates, func(a, b int) bool { return candidates[a].score > candidates[b].score })
	for _, c := range candidates {
		if p.paired[c.pkg] < 0 && !p.usedLive[c.live] {
			p.take(c.pkg, c.live)
		}
	}
}

// minStemSimilarity is the least similarity (Dice coefficient over character
// pairs) for a live stem to count as the damaged copy of a package stem.
const minStemSimilarity = 0.6

func sameQuestion(a, b *Question) bool {
	return len(questionDifferences(a, b)) == 0 && a.Stem == b.Stem
}

// questionDifferences returns the kinds that differ between two paired
// questions, besides the stem.
func questionDifferences(pkg, live *Question) []DifferenceKind {
	var kinds []DifferenceKind
	if pkg.Kind == KindOther && live.Unreadable {
		return []DifferenceKind{DiffType}
	}
	if pkg.Kind == KindOther && live.Kind == KindOther {
		// Only the stem is compared (see otherQuestionDifferences).
		return nil
	}
	if pkg.Kind != live.Kind {
		kinds = append(kinds, DiffType)
	}
	if !sameMultiset(pkg.Choices, live.Choices) {
		kinds = append(kinds, DiffChoices)
	}
	if !sameMultiset(pkg.Correct, live.Correct) {
		kinds = append(kinds, DiffKey)
	}
	return kinds
}

func questionDifferenceList(pkg, live *Question) []Difference {
	var diffs []Difference
	if pkg.Stem != live.Stem {
		diffs = append(diffs, Difference{pkg.Number, DiffStem, fmt.Sprintf("package stem %q, live stem %q", pkg.Stem, live.Stem)})
	}
	if pkg.Kind != live.Kind {
		diffs = append(diffs, Difference{pkg.Number, DiffType, fmt.Sprintf("package %s, live %s", describeKind(pkg), describeKind(live))})
	}
	if !sameMultiset(pkg.Choices, live.Choices) {
		packageOnly, liveOnly := multisetDifference(pkg.Choices, live.Choices)
		diffs = append(diffs, Difference{pkg.Number, DiffChoices, fmt.Sprintf("only in the package %s; only live %s", quoteList(packageOnly), quoteList(liveOnly))})
	}
	if !sameMultiset(pkg.Correct, live.Correct) {
		diffs = append(diffs, Difference{pkg.Number, DiffKey, fmt.Sprintf("package marks %s correct, live marks %s", quoteList(pkg.Correct), quoteList(live.Correct))})
	}
	return diffs
}

func describeKind(q *Question) string {
	if q.Kind == KindOther {
		return q.Other
	}
	return string(q.Kind)
}

func sameMultiset(a, b []string) bool {
	x, y := slices.Clone(a), slices.Clone(b)
	slices.Sort(x)
	slices.Sort(y)
	return slices.Equal(x, y)
}

// multisetDifference returns the elements only in a and only in b.
func multisetDifference(a, b []string) (onlyA, onlyB []string) {
	left := map[string]int{}
	for _, s := range b {
		left[s]++
	}
	for _, s := range a {
		if left[s] > 0 {
			left[s]--
			continue
		}
		onlyA = append(onlyA, s)
	}
	right := map[string]int{}
	for _, s := range a {
		right[s]++
	}
	for _, s := range b {
		if right[s] > 0 {
			right[s]--
			continue
		}
		onlyB = append(onlyB, s)
	}
	return onlyA, onlyB
}

func quoteList(items []string) string {
	if len(items) == 0 {
		return "none"
	}
	quoted := make([]string, len(items))
	for i, s := range items {
		quoted[i] = fmt.Sprintf("%q", s)
	}
	return "[" + strings.Join(quoted, ", ") + "]"
}

// stemProfile is a stem's character pairs, counted once and compared often.
type stemProfile struct {
	text   string
	counts map[[2]rune]int
	total  int
}

func newStemProfile(text string) *stemProfile {
	all := pairs([]rune(text))
	p := &stemProfile{text: text, counts: make(map[[2]rune]int, len(all)), total: len(all)}
	for _, pair := range all {
		p.counts[pair]++
	}
	return p
}

// similarity is the Dice coefficient of the character pairs of the two stems (1
// for identical text, 0 for none in common).
func (p *stemProfile) similarity(q *stemProfile) float64 {
	if p.text == q.text {
		return 1
	}
	if p.total+q.total == 0 {
		return 0
	}
	common := 0
	for pair, n := range p.counts {
		common += min(n, q.counts[pair])
	}
	return 2 * float64(common) / float64(p.total+q.total)
}

func pairs(r []rune) [][2]rune {
	if len(r) < 2 {
		return nil
	}
	out := make([][2]rune, 0, len(r)-1)
	for i := 0; i+1 < len(r); i++ {
		out = append(out, [2]rune{r[i], r[i+1]})
	}
	return out
}

// ParseBankEntries decodes one response of Canvas's bank-entries search into
// the page's questions and the bank's total question count.
func ParseBankEntries(body []byte) (total int, questions []Question, err error) {
	page, err := parseLiveEntryPage(body)
	if err != nil {
		return 0, nil, err
	}
	for i := range page.Entries {
		questions = append(questions, liveQuestion(&page.Entries[i]))
	}
	return page.Total, questions, nil
}
