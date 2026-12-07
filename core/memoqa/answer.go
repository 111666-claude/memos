package memoqa

import (
	"context"
	"strings"
	"unicode/utf8"
)

// RunStream sends the rendered prompt to the streamer and pipes every delta
// through the citation guard. It flushes a trailing partial marker after the
// stream ends. The returned counters summarize accepted and rejected markers.
// A streamer error is returned unchanged so the transport layer can classify it.
func RunStream(ctx context.Context, streamer Streamer, system, user string, resolver CitationResolver, emit Emit) (accepted, rejected int, err error) {
	guard := NewGuard(resolver, emit)
	err = streamer.StreamChat(ctx, system, user, func(delta string) {
		guard.Feed(ctx, delta)
	})
	// Flush even when the stream errored so buffered prose is not lost; the
	// caller still receives the error and terminates the RPC.
	guard.Flush()
	return guard.Accepted(), guard.Rejected(), err
}

// NormalizeQuestion trims and bounds the question. An empty result means the
// caller should reject the request as InvalidArgument.
func NormalizeQuestion(question string) string {
	trimmed := strings.TrimSpace(question)
	if utf8.RuneCountInString(trimmed) > MaxQuestionRunes {
		trimmed = string([]rune(trimmed)[:MaxQuestionRunes])
	}
	return trimmed
}
