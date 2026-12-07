package memoqa

import (
	"context"
	"strconv"
	"strings"
	"unicode/utf8"
)

// maxMarkerRunes bounds how long a bracketed candidate may stay buffered
// before it is treated as ordinary prose. Citation markers are short.
const maxMarkerRunes = 128

type markerKind int

const (
	markerNone markerKind = iota
	markerOrdinal
	markerRange
	markerMalformed
)

// markerRef is a parsed citation marker.
type markerRef struct {
	kind    markerKind
	raw     string // the full marker including brackets, as emitted
	inner   string // bracket content without brackets
	ordinal int
	memoID  int32
	start   int
	end     int
}

// Guard consumes model delta chunks and emits guarded events. Plain text is
// forwarded as EventDelta; recognized citation markers are resolved through
// the CitationResolver. Valid markers are forwarded verbatim and followed by
// an EventCitation; invalid markers are withheld and produce EventRejection.
//
// The parser is incremental: a marker split across delta chunks is assembled
// before it is validated, so no partial reference can leak through.
type Guard struct {
	resolver CitationResolver
	emit     Emit

	// bracket holds an unmatched '[' and everything accumulated until ']'.
	bracket strings.Builder
	inside  bool

	rejected int
	accepted int
}

// NewGuard builds a Guard that sends events to emit.
func NewGuard(resolver CitationResolver, emit Emit) *Guard {
	return &Guard{resolver: resolver, emit: emit}
}

// Rejected returns the number of markers refused so far.
func (g *Guard) Rejected() int { return g.rejected }

// Accepted returns the number of markers validated so far.
func (g *Guard) Accepted() int { return g.accepted }

// Feed processes one streamed text chunk.
func (g *Guard) Feed(ctx context.Context, chunk string) {
	if chunk == "" {
		return
	}
	if g.inside {
		g.bracket.WriteString(chunk)
		g.processBracket(ctx)
		return
	}
	g.scanNormal(ctx, chunk)
}

// Flush releases any unterminated bracket as literal text. Called after the
// model stream ends.
func (g *Guard) Flush() {
	if !g.inside {
		return
	}
	g.inside = false
	g.emit(Event{Kind: EventDelta, Delta: g.bracket.String()})
	g.bracket.Reset()
}

// scanNormal scans a chunk that starts outside a bracket.
func (g *Guard) scanNormal(ctx context.Context, s string) {
	for s != "" {
		open := strings.IndexByte(s, '[')
		if open < 0 {
			g.emit(Event{Kind: EventDelta, Delta: s})
			return
		}
		if open > 0 {
			g.emit(Event{Kind: EventDelta, Delta: s[:open]})
		}
		rest := s[open+1:]
		closeIdx := strings.IndexByte(rest, ']')
		if closeIdx < 0 {
			// No closing bracket yet: buffer the candidate and wait for more.
			g.inside = true
			g.bracket.Reset()
			g.bracket.WriteByte('[')
			g.bracket.WriteString(rest)
			if utf8.RuneCountInString(g.bracket.String()) > maxMarkerRunes {
				g.giveUpBracket()
			}
			return
		}
		raw := s[open : open+1+closeIdx+1]
		inner := rest[:closeIdx]
		g.handleMarker(ctx, parseMarker(inner, raw))
		s = s[open+1+closeIdx+1:]
	}
}

// processBracket continues a bracket candidate started in an earlier chunk.
func (g *Guard) processBracket(ctx context.Context) {
	full := g.bracket.String()
	closeIdx := strings.IndexByte(full, ']')
	if closeIdx < 0 {
		if utf8.RuneCountInString(full) > maxMarkerRunes || strings.ContainsRune(full, '\n') {
			g.giveUpBracket()
		}
		return
	}
	raw := full[:closeIdx+1]
	inner := full[1:closeIdx]
	g.inside = false
	g.bracket.Reset()
	g.handleMarker(ctx, parseMarker(inner, raw))
	// Text after the closing bracket may already have arrived in the same buffer.
	if tail := full[closeIdx+1:]; tail != "" {
		g.scanNormal(ctx, tail)
	}
}

func (g *Guard) giveUpBracket() {
	g.inside = false
	g.emit(Event{Kind: EventDelta, Delta: g.bracket.String()})
	g.bracket.Reset()
}

// handleMarker resolves one complete bracket and emits the outcome.
func (g *Guard) handleMarker(ctx context.Context, m markerRef) {
	switch m.kind {
	case markerOrdinal:
		cit, rej := g.resolver.ResolveOrdinal(ctx, m.ordinal)
		if rej != nil {
			g.reject(*rej, m.raw)
			return
		}
		cit.Ref = strconv.Itoa(m.ordinal)
		g.accept(cit, m.raw)
	case markerRange:
		cit, rej := g.resolver.ResolveRange(ctx, m.memoID, m.start, m.end)
		if rej != nil {
			g.reject(*rej, m.raw)
			return
		}
		cit.Ref = m.inner
		g.accept(cit, m.raw)
	case markerMalformed:
		g.reject(Rejection{
			Reason: ReasonMalformedRef,
			Detail: "citation marker does not match [n] or [memo:id:start-end]",
		}, m.raw)
	default:
		// An ordinary bracket (e.g. [note]) is prose, not a citation attempt.
		g.emit(Event{Kind: EventDelta, Delta: m.raw})
	}
}

func (g *Guard) accept(cit Citation, rawMarker string) {
	g.accepted++
	// Keep the marker in the answer text as the inline anchor, then deliver
	// the structured citation with authoritative memo id and positions.
	g.emit(Event{Kind: EventDelta, Delta: rawMarker})
	c := cit
	g.emit(Event{Kind: EventCitation, Citation: &c})
}

func (g *Guard) reject(rej Rejection, rawMarker string) {
	g.rejected++
	r := rej
	// The rejection names exactly what the model emitted, brackets included.
	if rawMarker != "" {
		r.Ref = rawMarker
	} else if r.Ref == "" {
		r.Ref = "?"
	}
	g.emit(Event{Kind: EventRejection, Rejection: &r})
}

// parseMarker classifies the content between brackets. It accepts a bare
// positive integer (ordinal) or the explicit memo position form.
func parseMarker(inner, raw string) markerRef {
	trimmed := strings.TrimSpace(inner)
	m := markerRef{raw: raw, inner: inner}
	if trimmed == "" {
		m.kind = markerNone
		return m
	}
	if isAllDigits(trimmed) {
		n, _ := strconv.Atoi(trimmed)
		m.kind = markerOrdinal
		m.ordinal = n
		return m
	}
	if strings.HasPrefix(trimmed, "memo:") {
		if parsed, ok := parseMemoRange(trimmed); ok {
			parsed.raw = raw
			parsed.inner = inner
			return parsed
		}
		m.kind = markerMalformed
		return m
	}
	m.kind = markerNone
	return m
}

// parseMemoRange parses "memo:<id>:<start>-<end>" with non-negative offsets.
func parseMemoRange(inner string) (markerRef, bool) {
	rest := strings.TrimPrefix(inner, "memo:")
	parts := strings.Split(rest, ":")
	if len(parts) != 2 {
		return markerRef{}, false
	}
	id, err := strconv.ParseInt(strings.TrimSpace(parts[0]), 10, 32)
	if err != nil || id <= 0 {
		return markerRef{}, false
	}
	rangeParts := strings.Split(parts[1], "-")
	if len(rangeParts) != 2 {
		return markerRef{}, false
	}
	start, err := strconv.Atoi(strings.TrimSpace(rangeParts[0]))
	if err != nil || start < 0 {
		return markerRef{}, false
	}
	end, err := strconv.Atoi(strings.TrimSpace(rangeParts[1]))
	if err != nil || end <= start {
		return markerRef{}, false
	}
	return markerRef{
		kind:   markerRange,
		inner:  inner,
		memoID: int32(id),
		start:  start,
		end:    end,
	}, true
}

func isAllDigits(s string) bool {
	if s == "" {
		return false
	}
	for _, r := range s {
		if r < '0' || r > '9' {
			return false
		}
	}
	return true
}
