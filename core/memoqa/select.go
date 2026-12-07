package memoqa

import (
	"cmp"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"
)

// SelectOptions tunes candidate selection. Zero values fall back to defaults.
type SelectOptions struct {
	// BudgetChars bounds the total rune length of Included fragment text.
	BudgetChars int
	// WindowChars is the target maximum rune length of one window.
	WindowChars int
	// MaxFragments caps the number of included fragments.
	MaxFragments int
}

// Select windows the authorized sources, ranks windows by lexical overlap with
// the question, and packs the ranked windows into the character budget. The
// returned fragments carry exact rune offsets into their source content and
// are labeled 1..N in the order they are rendered to the model.
//
// Selection is deterministic: equal scores break by memo ID and window start.
func Select(question string, sources []Source, opts SelectOptions) Selection {
	budget := opts.BudgetChars
	if budget <= 0 {
		budget = DefaultBudgetChars
	}
	window := opts.WindowChars
	if window <= 0 {
		window = DefaultWindowChars
	}
	maxFragments := opts.MaxFragments
	if maxFragments <= 0 {
		maxFragments = DefaultMaxFragments
	}

	terms := tokenizeQuery(question)
	sel := Selection{BudgetChars: budget, ScannedMemos: len(sources)}

	type scoredWindow struct {
		frag  Fragment
		score float64
	}
	var windows []scoredWindow
	for _, src := range sources {
		for _, w := range splitWindows(src.Content, window) {
			if len(terms.cjkBigrams) == 0 && len(terms.words) == 0 {
				continue
			}
			score := scoreWindow(strings.ToLower(w.text), terms)
			if score <= 0 {
				continue
			}
			sel.MatchedWindows++
			windows = append(windows, scoredWindow{
				frag: Fragment{
					MemoID:  src.MemoID,
					MemoUID: src.MemoUID,
					Start:   w.start,
					End:     w.end,
					Text:    w.text,
				},
				score: score,
			})
		}
	}

	slices.SortStableFunc(windows, func(a, b scoredWindow) int {
		if a.score != b.score {
			return cmp.Compare(b.score, a.score) // higher score first
		}
		if a.frag.MemoID != b.frag.MemoID {
			return cmp.Compare(a.frag.MemoID, b.frag.MemoID)
		}
		return cmp.Compare(a.frag.Start, b.frag.Start)
	})

	used := 0
	for _, w := range windows {
		textLen := utf8.RuneCountInString(w.frag.Text)
		if len(sel.Included) >= maxFragments || used+textLen > budget {
			sel.Truncated = true
			continue
		}
		w.frag.Label = len(sel.Included) + 1
		sel.Included = append(sel.Included, w.frag)
		used += textLen
	}
	return sel
}

type windowSpan struct {
	start int // rune offset, inclusive
	end   int // rune offset, exclusive
	text  string
}

// splitWindows divides content into windows of at most maxRunes runes while
// keeping exact offsets. Paragraph breaks are preferred; a long paragraph is
// broken at sentence punctuation when possible, otherwise hard-cut.
func splitWindows(content string, maxRunes int) []windowSpan {
	if content == "" {
		return nil
	}
	runes := []rune(content)
	if len(runes) <= maxRunes {
		return []windowSpan{{start: 0, end: len(runes), text: content}}
	}

	var spans []windowSpan
	// Start offsets are tracked in rune indices. Paragraphs are split on '\n'
	// but the newline itself stays in the preceding window text.
	paraStart := 0
	for i := 0; i <= len(runes); i++ {
		if i == len(runes) || runes[i] == '\n' {
			paragraph := runes[paraStart:i]
			if len(paragraph) > 0 {
				spans = append(spans, splitLongParagraph(paragraph, paraStart, maxRunes)...)
			}
			if i < len(runes) {
				// Consume the newline as part of the gap: next paragraph starts after it.
				paraStart = i + 1
			}
		}
	}
	return spans
}

// splitLongParagraph cuts a paragraph longer than maxRunes into bounded spans,
// preferring a sentence boundary near the limit. base is the paragraph's rune
// offset in the whole content.
func splitLongParagraph(paragraph []rune, base, maxRunes int) []windowSpan {
	var spans []windowSpan
	pos := 0
	for pos < len(paragraph) {
		remaining := len(paragraph) - pos
		if remaining <= maxRunes {
			spans = append(spans, windowSpan{
				start: base + pos,
				end:   base + len(paragraph),
				text:  string(paragraph[pos:]),
			})
			break
		}
		cut := pos + maxRunes
		if boundary := lastSentenceBoundary(paragraph[pos:cut]); boundary > 0 {
			cut = pos + boundary
		}
		spans = append(spans, windowSpan{
			start: base + pos,
			end:   base + cut,
			text:  string(paragraph[pos:cut]),
		})
		pos = cut
	}
	return spans
}

// lastSentenceBoundary returns the offset within window (0..len(window)) of a
// preferred cut immediately after sentence-ending punctuation, or 0 when none.
func lastSentenceBoundary(window []rune) int {
	for i := len(window) - 1; i >= max(1, len(window)/2); i-- {
		r := window[i-1]
		if r == '。' || r == '！' || r == '？' || r == '.' || r == '!' || r == '?' || r == '；' || r == ';' {
			return i
		}
	}
	return 0
}

// queryTerms is the set of matching terms extracted from a question: CJK
// overlapping bigrams (plus short Han runs) and lowercased Latin/digit words.
type queryTerms struct {
	cjkBigrams []string
	words      []string
}

func tokenizeQuery(question string) queryTerms {
	q := queryTerms{}
	lower := strings.ToLower(question)
	var hanRun []rune
	flushHan := func() {
		if len(hanRun) == 0 {
			return
		}
		if len(hanRun) == 1 {
			q.cjkBigrams = append(q.cjkBigrams, string(hanRun))
		} else {
			for i := 0; i+1 < len(hanRun); i++ {
				q.cjkBigrams = append(q.cjkBigrams, string(hanRun[i:i+2]))
			}
		}
		hanRun = nil
	}
	var word strings.Builder
	flushWord := func() {
		if word.Len() >= 2 {
			q.words = append(q.words, word.String())
		}
		word.Reset()
	}
	for _, r := range lower {
		switch {
		case isHan(r):
			flushWord()
			hanRun = append(hanRun, r)
		case unicode.IsLetter(r) || unicode.IsDigit(r):
			flushHan()
			word.WriteRune(r)
		default:
			flushHan()
			flushWord()
		}
	}
	flushHan()
	flushWord()
	return q
}

func isHan(r rune) bool {
	return unicode.Is(unicode.Han, r)
}

// scoreWindow sums term occurrences; CJK bigrams are weighted like word matches
// and distinct-term coverage adds a small bonus so a window touching more of
// the question ranks above one repeating a single term.
func scoreWindow(lowerText string, terms queryTerms) float64 {
	score := 0.0
	matched := 0
	for _, term := range terms.cjkBigrams {
		if n := strings.Count(lowerText, term); n > 0 {
			score += float64(n)
			matched++
		}
	}
	for _, term := range terms.words {
		if n := strings.Count(lowerText, term); n > 0 {
			score += 1.5 * float64(n)
			matched++
		}
	}
	if matched > 1 {
		score += float64(matched-1) * 0.25
	}
	return score
}

// RuneSlice returns content[start:end] indexed by Unicode code points. Offsets
// outside the string are clamped to valid bounds.
func RuneSlice(content string, start, end int) string {
	runes := []rune(content)
	if start < 0 {
		start = 0
	}
	if end > len(runes) || end < start {
		end = len(runes)
	}
	if start > len(runes) {
		return ""
	}
	return string(runes[start:end])
}
