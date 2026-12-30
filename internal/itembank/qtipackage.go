package itembank

import (
	"archive/zip"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
)

// QuestionKind is the type of a question as verify-bank compares it.
type QuestionKind string

const (
	// KindSingle is a multiple-choice question with one correct choice.
	KindSingle QuestionKind = "multiple choice"
	// KindMultiple is a multiple-answer question.
	KindMultiple QuestionKind = "multiple answer"
	// KindTrueFalse is a true/false question, whether Canvas stores it as a
	// Boolean or as a two-choice question of True and False.
	KindTrueFalse QuestionKind = "true/false"
	// KindOther is anything verify-bank cannot compare (short answer, essay,
	// matching, numeric); Question.Other says what it is.
	KindOther QuestionKind = "other"
)

// Question is one question reduced to what verify-bank compares. Texts are
// NormalizeHTML output.
type Question struct {
	// Number is the 1-based position in the QTI package (0 for a live question).
	Number int
	Kind   QuestionKind
	// Other names the unsupported type when Kind is KindOther.
	Other string
	// Unreadable marks a live question of a supported type whose key or choices
	// came back in a form that could not be read; it is Kind KindOther, but a
	// difference when paired with a package question of an unsupported type.
	Unreadable bool
	Stem       string
	Choices    []string
	// Correct holds the correct choices' texts (for true/false, "true" or
	// "false"), sorted.
	Correct []string
}

// Package is the part of a QTI package verify-bank reads.
type Package struct {
	Title     string
	Questions []Question
}

type qtiXMLItem struct {
	Ident        string `xml:"ident,attr"`
	Presentation struct {
		Stem string `xml:"material>mattext"`
		Lids []struct {
			Cardinality string `xml:"rcardinality,attr"`
			// Prompt is the left side of a matching pair; choice questions have
			// none.
			Prompt  string `xml:"material>mattext"`
			Choices []struct {
				Ident string `xml:"ident,attr"`
				Text  string `xml:"material>mattext"`
			} `xml:"render_choice>response_label"`
		} `xml:"response_lid"`
		Strings []struct{} `xml:"response_str"`
		Numbers []struct{} `xml:"response_num"`
	} `xml:"presentation"`
	Conditions []qtiCondition `xml:"resprocessing>respcondition"`
}

// qtiCondition is a <respcondition>: the answers it matches and what they score.
type qtiCondition struct {
	Equals    []string `xml:"conditionvar>varequal"`
	AndEquals []string `xml:"conditionvar>and>varequal"`
	Scores    []struct {
		Action string `xml:"action,attr"`
		Value  string `xml:",chardata"`
	} `xml:"setvar"`
}

// scores reports whether the condition awards points. A rule that is not a plain
// number set or added is refused, because the key could then not be known.
func (c *qtiCondition) scores() (bool, error) {
	awards := false
	for _, s := range c.Scores {
		value, err := strconv.ParseFloat(strings.TrimSpace(s.Value), 64)
		action := strings.ToLower(s.Action)
		if err != nil || (action != "" && action != "set" && action != "add") {
			return false, fmt.Errorf("unsupported scoring rule %q %q", s.Action, strings.TrimSpace(s.Value))
		}
		awards = awards || value > 0
	}
	return awards, nil
}

// ReadPackage reads the questions of a QTI 1.2 ZIP: the single assessment its
// manifest names, in document order.
func ReadPackage(path string) (*Package, error) {
	zr, err := zip.OpenReader(path)
	if err != nil {
		return nil, fmt.Errorf("open package %q: %w", path, err)
	}
	defer zr.Close()
	files := make(map[string]*zip.File, len(zr.File))
	for _, f := range zr.File {
		files[f.Name] = f
	}
	var manifest struct {
		Resources []struct {
			Type string `xml:"type,attr"`
			File struct {
				Href string `xml:"href,attr"`
			} `xml:"file"`
		} `xml:"resources>resource"`
	}
	if err := decodeZipXML(files, "imsmanifest.xml", &manifest); err != nil {
		return nil, fmt.Errorf("package %q: %w", path, err)
	}
	href := ""
	for _, r := range manifest.Resources {
		if r.Type != "imsqti_xmlv1p2" {
			continue
		}
		if href != "" {
			return nil, fmt.Errorf("package %q has multiple QTI 1.2 resources", path)
		}
		href = r.File.Href
	}
	if href == "" || filepath.Base(href) != href {
		return nil, fmt.Errorf("package %q has no root-level QTI 1.2 assessment", path)
	}
	var assessment struct {
		Assessment struct {
			Title    string       `xml:"title,attr"`
			Sections []qtiSection `xml:"section"`
		} `xml:"assessment"`
	}
	if err := decodeZipXML(files, href, &assessment); err != nil {
		return nil, fmt.Errorf("package %q: %w", path, err)
	}
	pkg := &Package{Title: strings.TrimSpace(assessment.Assessment.Title)}
	for i := range assessment.Assessment.Sections {
		for _, item := range assessment.Assessment.Sections[i].items() {
			number := len(pkg.Questions) + 1
			q, err := packageQuestion(number, item)
			if err != nil {
				return nil, fmt.Errorf("package %q question %d: %w", path, number, err)
			}
			pkg.Questions = append(pkg.Questions, q)
		}
	}
	// Every <item> anywhere in the assessment is a question the import counts, so
	// a different number here means this reader skipped some.
	counted, err := countItems(files, href)
	if err != nil {
		return nil, fmt.Errorf("package %q: %w", path, err)
	}
	if counted != len(pkg.Questions) {
		return nil, fmt.Errorf("package %q holds %d question items but %d were read; verify-bank cannot compare them", path, counted, len(pkg.Questions))
	}
	return pkg, nil
}

// qtiSection is a <section>: its items and nested sections, in document order.
type qtiSection struct {
	children []qtiSectionChild
}

type qtiSectionChild struct {
	item    *qtiXMLItem
	section *qtiSection
}

// UnmarshalXML reads the section's <item> and nested <section> children in the
// order they appear.
func (s *qtiSection) UnmarshalXML(d *xml.Decoder, _ xml.StartElement) error {
	for {
		tok, err := d.Token()
		if err != nil {
			return err
		}
		switch t := tok.(type) {
		case xml.StartElement:
			switch t.Name.Local {
			case "item":
				var item qtiXMLItem
				if err := d.DecodeElement(&item, &t); err != nil {
					return err
				}
				s.children = append(s.children, qtiSectionChild{item: &item})
			case "section":
				var sub qtiSection
				if err := d.DecodeElement(&sub, &t); err != nil {
					return err
				}
				s.children = append(s.children, qtiSectionChild{section: &sub})
			default:
				if err := d.Skip(); err != nil {
					return err
				}
			}
		case xml.EndElement:
			return nil
		}
	}
}

// items returns the section's items, nested sections included, in order.
func (s *qtiSection) items() []*qtiXMLItem {
	var out []*qtiXMLItem
	for _, c := range s.children {
		switch {
		case c.item != nil:
			out = append(out, c.item)
		case c.section != nil:
			out = append(out, c.section.items()...)
		}
	}
	return out
}

// countItems counts every <item> element in the named assessment file, the way
// the import command does.
func countItems(files map[string]*zip.File, name string) (int, error) {
	f := files[name]
	if f == nil {
		return 0, fmt.Errorf("lacks %s", name)
	}
	r, err := f.Open()
	if err != nil {
		return 0, fmt.Errorf("read %s: %w", name, err)
	}
	defer r.Close()
	dec := xml.NewDecoder(r)
	n := 0
	for {
		tok, err := dec.Token()
		if errors.Is(err, io.EOF) {
			return n, nil
		}
		if err != nil {
			return 0, fmt.Errorf("parse %s: %w", name, err)
		}
		if start, ok := tok.(xml.StartElement); ok && start.Name.Local == "item" {
			n++
		}
	}
}

func decodeZipXML(files map[string]*zip.File, name string, into any) error {
	f := files[name]
	if f == nil {
		return fmt.Errorf("lacks %s", name)
	}
	r, err := f.Open()
	if err != nil {
		return fmt.Errorf("read %s: %w", name, err)
	}
	defer r.Close()
	data, err := io.ReadAll(r)
	if err != nil {
		return fmt.Errorf("read %s: %w", name, err)
	}
	if err := xml.Unmarshal(data, into); err != nil {
		return fmt.Errorf("parse %s: %w", name, err)
	}
	return nil
}

// unsupportedType names a question type verify-bank cannot compare, or returns ""
// for a question with one set of choices.
func (item *qtiXMLItem) unsupportedType() string {
	p := &item.Presentation
	switch {
	case len(p.Lids) > 1, len(p.Lids) == 1 && strings.TrimSpace(p.Lids[0].Prompt) != "":
		return "matching"
	case len(p.Lids) == 1 && strings.EqualFold(p.Lids[0].Cardinality, "Ordered"):
		return "ordering"
	case len(p.Strings) > 0:
		return "short answer or essay"
	case len(p.Numbers) > 0:
		return "numeric"
	case len(p.Lids) == 0:
		return "no answer choices"
	default:
		return ""
	}
}

// correctIdents returns the choices that some condition awards points for.
// Feedback and wrong answers worth nothing are not among them.
func (item *qtiXMLItem) correctIdents() (map[string]bool, error) {
	correct := map[string]bool{}
	for i := range item.Conditions {
		cond := &item.Conditions[i]
		awards, err := cond.scores()
		if err != nil {
			return nil, err
		}
		if !awards {
			continue
		}
		for _, v := range append(slices.Clone(cond.Equals), cond.AndEquals...) {
			correct[strings.TrimSpace(v)] = true
		}
	}
	return correct, nil
}

func packageQuestion(number int, item *qtiXMLItem) (Question, error) {
	q := Question{Number: number, Stem: NormalizePackageHTML(item.Presentation.Stem)}
	if other := item.unsupportedType(); other != "" {
		q.Kind, q.Other = KindOther, other
		return q, nil
	}
	lid := item.Presentation.Lids[0]
	text := make(map[string]string, len(lid.Choices))
	for _, c := range lid.Choices {
		n := NormalizePackageHTML(c.Text)
		text[c.Ident] = n
		q.Choices = append(q.Choices, n)
	}
	wanted, err := item.correctIdents()
	if err != nil {
		return Question{}, err
	}
	for _, c := range lid.Choices {
		if wanted[c.Ident] {
			q.Correct = append(q.Correct, text[c.Ident])
		}
	}
	slices.Sort(q.Correct)
	q.Kind = KindSingle
	if strings.EqualFold(lid.Cardinality, "Multiple") {
		q.Kind = KindMultiple
	}
	if q.Kind == KindSingle && isTrueFalseChoices(q.Choices) {
		q.Kind = KindTrueFalse
		q.Choices = nil
		for i, c := range q.Correct {
			q.Correct[i] = strings.ToLower(c)
		}
	}
	return q, nil
}

// isTrueFalseChoices reports whether choices are exactly True and False.
func isTrueFalseChoices(choices []string) bool {
	if len(choices) != 2 {
		return false
	}
	a, b := strings.ToLower(choices[0]), strings.ToLower(choices[1])
	return (a == "true" && b == "false") || (a == "false" && b == "true")
}
