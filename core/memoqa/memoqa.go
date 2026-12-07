// Package memoqa implements the bounded, permission-scoped question-answering
// pipeline over Memos: lexical relevance selection with a context budget,
// prompt construction over authoritative fragments, and a streaming citation
// guard that only delivers references bound to the caller's authorized
// fragment set.
//
// The package has no HTTP and no SQL: the server layer resolves the viewer's
// readable memos and supplies a CitationResolver that re-checks access at
// citation time. The model wire call is supplied through the Streamer seam, so
// the whole guard can be exercised with a recorded stream in tests.
package memoqa

import (
	"context"
)

// DefaultBudgetChars is the default upper bound on the total length of the
// fragments sent to the model, measured in Unicode code points.
const DefaultBudgetChars = 12000

// DefaultWindowChars is the target maximum length of one fragment window, in
// runes. Windows are split on paragraph and sentence boundaries where possible.
const DefaultWindowChars = 420

// DefaultMaxFragments caps how many windows are offered to the model even when
// the character budget would admit more.
const DefaultMaxFragments = 12

// MaxQuestionRunes bounds the accepted question length.
const MaxQuestionRunes = 2000

// Citation rejection reasons returned in Rejection.Reason.
const (
	// ReasonUnknownRef means the marker does not identify any offered fragment
	// or any memo the pipeline knows about.
	ReasonUnknownRef = "unknown_ref"
	// ReasonAccessRevoked means the referenced memo exists but the viewer may
	// no longer read it at validation time.
	ReasonAccessRevoked = "access_revoked"
	// ReasonMalformedRef means a citation-shaped marker could not be parsed.
	ReasonMalformedRef = "malformed_ref"
)

// Notice codes emitted as non-answer events.
const (
	// NoticeContextTruncated says ranked fragments were cut by the budget/cap.
	NoticeContextTruncated = "CONTEXT_TRUNCATED"
	// NoticeNoRelevantMemos says no authorized fragment matched the question.
	NoticeNoRelevantMemos = "NO_RELEVANT_MEMOS"
)

// Source is one authorized memo as seen by the selector. The server builds it
// only after applying the viewer's read permission and the Space scope.
type Source struct {
	// MemoID is the memo's stable internal ID.
	MemoID int32
	// MemoUID is the memo's public identifier.
	MemoUID string
	// Content is the memo's full Markdown content. Offsets are rune offsets into it.
	Content string
	// CreatedTs orders ties deterministically (newer first is applied by caller).
	CreatedTs int64
}

// Fragment is one relevant window of a Source with exact original positions.
type Fragment struct {
	// Label is the 1-based marker number rendered in the prompt and used by the
	// ordinal citation grammar. It is assigned after budget packing in label order.
	Label int
	// MemoID and MemoUID identify the source memo.
	MemoID  int32
	MemoUID string
	// Start and End are zero-based, half-open rune offsets into Source.Content.
	Start int
	End   int
	// Text is Source.Content[Start:End], the exact original fragment text.
	Text string
	// Score is the lexical relevance score used for ranking.
	Score float64
}

// Selection is the bounded candidate set handed to the model.
type Selection struct {
	// Included are the fragments offered to the model, in prompt/label order
	// (ranked most relevant first, then budget-packed).
	Included []Fragment
	// ScannedMemos is the number of authorized Space memos considered.
	ScannedMemos int
	// MatchedWindows is the number of windows with a positive relevance score.
	MatchedWindows int
	// BudgetChars is the effective character budget used for packing.
	BudgetChars int
	// Truncated reports that at least one relevant window was dropped because
	// of the character budget or the fragment cap.
	Truncated bool
}

// Citation is a validated reference to an exact source span.
type Citation struct {
	// Ref is the marker label as emitted by the model (without surrounding brackets).
	Ref string
	// MemoID is the cited memo's stable internal ID.
	MemoID int32
	// MemoUID is the cited memo's public identifier.
	MemoUID string
	// Start and End are zero-based, half-open rune offsets in the memo content.
	Start int
	End   int
	// Quote is the exact cited span text.
	Quote string
}

// Rejection describes a model citation that the guard refused to deliver.
type Rejection struct {
	// Ref is the marker text the model emitted.
	Ref string
	// Reason is one of the Reason* constants.
	Reason string
	// Detail is a short safe explanation without memo content.
	Detail string
}

// EventKind identifies the kind of a streamed guard event.
type EventKind int

const (
	// EventDelta carries sanitized answer text in Event.Delta.
	EventDelta EventKind = iota
	// EventCitation carries a validated Citation in Event.Citation.
	EventCitation
	// EventRejection carries a refused citation in Event.Rejection.
	EventRejection
)

// Event is one guard output. The transport layer maps it to its proto frame.
type Event struct {
	Kind      EventKind
	Delta     string
	Citation  *Citation
	Rejection *Rejection
}

// Emit receives a guard event. Implementations must be safe for serial use; the
// engine feeds the model stream sequentially.
type Emit func(Event)

// CitationResolver binds a model-emitted marker to an authorized source span.
// Implementations must fail closed: an unresolved reference is a rejection,
// never a citation. The server implementation re-checks read access live.
type CitationResolver interface {
	// ResolveOrdinal resolves a numeric marker ([n]) against the offered labels.
	ResolveOrdinal(ctx context.Context, label int) (Citation, *Rejection)
	// ResolveRange resolves an explicit [memo:ID:START-END] marker.
	ResolveRange(ctx context.Context, memoID int32, start, end int) (Citation, *Rejection)
}

// Streamer produces the model's answer text as a stream of delta chunks. The
// provider layer implements it over the configured chat model; tests supply a
// scripted recording.
type Streamer interface {
	StreamChat(ctx context.Context, systemInstruction, userPrompt string, onDelta func(string)) error
}
