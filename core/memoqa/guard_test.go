package memoqa

import (
	"context"
	"strconv"
	"testing"

	"github.com/stretchr/testify/require"
)

// fakeResolver is a scripted CitationResolver for guard unit tests.
type fakeResolver struct {
	ordinals map[int]Citation
	ranges   map[string]Citation
	reject   map[string]*Rejection
}

func newFakeResolver() *fakeResolver {
	return &fakeResolver{
		ordinals: map[int]Citation{
			1: {Ref: "1", MemoID: 101, MemoUID: "memo-one", Start: 0, End: 20, Quote: RuneSlice(fixtureDecisionOne, 0, 20)},
			2: {Ref: "2", MemoID: 102, MemoUID: "memo-two", Start: 0, End: 20, Quote: RuneSlice(fixtureDecisionTwo, 0, 20)},
		},
		ranges: map[string]Citation{
			"memo:103:0-10": {Ref: "memo:103:0-10", MemoID: 103, MemoUID: "memo-private", Start: 0, End: 10, Quote: RuneSlice(fixturePrivateHR, 0, 10)},
		},
	}
}

func (f *fakeResolver) ResolveOrdinal(_ context.Context, label int) (Citation, *Rejection) {
	if c, ok := f.ordinals[label]; ok {
		return c, nil
	}
	return Citation{}, &Rejection{Ref: strconv.Itoa(label), Reason: ReasonUnknownRef, Detail: "nope"}
}

func (f *fakeResolver) ResolveRange(_ context.Context, memoID int32, start, end int) (Citation, *Rejection) {
	key := "memo:" + strconv.Itoa(int(memoID)) + ":" + strconv.Itoa(start) + "-" + strconv.Itoa(end)
	if c, ok := f.ranges[key]; ok {
		return c, nil
	}
	if r, ok := f.reject[key]; ok {
		return Citation{}, r
	}
	return Citation{}, &Rejection{Ref: key, Reason: ReasonUnknownRef, Detail: "nope"}
}

type collectedEvents struct {
	events []Event
	deltas string
}

func collect() (*Guard, *collectedEvents) {
	c := &collectedEvents{}
	g := NewGuard(newFakeResolver(), func(ev Event) {
		c.events = append(c.events, ev)
		if ev.Kind == EventDelta {
			c.deltas += ev.Delta
		}
	})
	return g, c
}

func TestGuardValidOrdinalDeliversMarkerAndCitation(t *testing.T) {
	g, c := collect()
	g.Feed(context.Background(), "上周的决定是离线优先 [1]。")
	g.Flush()

	require.Equal(t, "上周的决定是离线优先 [1]。", c.deltas)
	var citations []*Citation
	for _, ev := range c.events {
		if ev.Kind == EventCitation {
			citations = append(citations, ev.Citation)
		}
	}
	require.Len(t, citations, 1)
	require.Equal(t, int32(101), citations[0].MemoID)
	require.Equal(t, "memo-one", citations[0].MemoUID)
	require.Equal(t, 0, citations[0].Start)
	require.Equal(t, 20, citations[0].End)
	require.Equal(t, RuneSlice(fixtureDecisionOne, 0, 20), citations[0].Quote)
	require.Equal(t, 1, g.Accepted())
	require.Equal(t, 0, g.Rejected())
}

func TestGuardUnknownOrdinalIsWithheldAndReported(t *testing.T) {
	g, c := collect()
	g.Feed(context.Background(), "还有一条不存在的引用 [9] 在这里。")
	g.Flush()

	// The invalid marker never reaches the answer text.
	require.Equal(t, "还有一条不存在的引用  在这里。", c.deltas)
	require.NotContains(t, c.deltas, "[9]")

	var rejections []*Rejection
	for _, ev := range c.events {
		if ev.Kind == EventRejection {
			rejections = append(rejections, ev.Rejection)
		}
	}
	require.Len(t, rejections, 1)
	require.Equal(t, ReasonUnknownRef, rejections[0].Reason)
	require.Equal(t, "[9]", rejections[0].Ref)
	require.Equal(t, 1, g.Rejected())
}

func TestGuardMarkerSplitAcrossChunksIsAssembled(t *testing.T) {
	g, c := collect()
	for _, chunk := range []string{"答案", "[1", "]", " 完"} {
		g.Feed(context.Background(), chunk)
	}
	g.Flush()
	require.Equal(t, "答案[1] 完", c.deltas)
	var cites int
	for _, ev := range c.events {
		if ev.Kind == EventCitation {
			cites++
			require.Equal(t, int32(101), ev.Citation.MemoID)
		}
	}
	require.Equal(t, 1, cites)
}

func TestGuardExplicitRangeAccepted(t *testing.T) {
	g, c := collect()
	g.Feed(context.Background(), "人事决定 [memo:103:0-10] 属于私密备忘录。")
	g.Flush()
	require.Contains(t, c.deltas, "[memo:103:0-10]")
	var cites []*Citation
	for _, ev := range c.events {
		if ev.Kind == EventCitation {
			cites = append(cites, ev.Citation)
		}
	}
	require.Len(t, cites, 1)
	require.Equal(t, int32(103), cites[0].MemoID)
	require.Equal(t, RuneSlice(fixturePrivateHR, 0, 10), cites[0].Quote)
}

func TestGuardRevokedRangeIsRefused(t *testing.T) {
	resolver := newFakeResolver()
	// The default fake resolver already accepts this range; replace that with a denial.
	delete(resolver.ranges, "memo:103:0-10")
	resolver.reject = map[string]*Rejection{
		"memo:103:0-10": {Reason: ReasonAccessRevoked, Detail: "denied"},
	}
	c := &collectedEvents{}
	g := NewGuard(resolver, func(ev Event) {
		c.events = append(c.events, ev)
		if ev.Kind == EventDelta {
			c.deltas += ev.Delta
		}
	})
	g.Feed(context.Background(), "私密引用 [memo:103:0-10]。")
	g.Flush()

	require.NotContains(t, c.deltas, "memo:103")
	var rej []*Rejection
	for _, ev := range c.events {
		if ev.Kind == EventRejection {
			rej = append(rej, ev.Rejection)
		}
	}
	require.Len(t, rej, 1)
	require.Equal(t, ReasonAccessRevoked, rej[0].Reason)
}

func TestGuardMalformedMemoMarkerRejected(t *testing.T) {
	g, c := collect()
	g.Feed(context.Background(), "坏标记 [memo:abc] 结尾")
	g.Flush()
	require.NotContains(t, c.deltas, "[memo:abc]")
	var rej []*Rejection
	for _, ev := range c.events {
		if ev.Kind == EventRejection {
			rej = append(rej, ev.Rejection)
		}
	}
	require.Len(t, rej, 1)
	require.Equal(t, ReasonMalformedRef, rej[0].Reason)
}

func TestGuardOrdinaryBracketPassesThrough(t *testing.T) {
	g, c := collect()
	g.Feed(context.Background(), "见 [note] 中的说明")
	g.Flush()
	require.Equal(t, "见 [note] 中的说明", c.deltas)
	for _, ev := range c.events {
		require.Equal(t, EventDelta, ev.Kind, "ordinary brackets produce no citation events")
	}
}

func TestGuardUnterminatedBracketFlushedAsProse(t *testing.T) {
	g, c := collect()
	g.Feed(context.Background(), "未闭合 [12")
	g.Flush()
	require.Equal(t, "未闭合 [12", c.deltas)
	require.Equal(t, 0, g.Rejected())
}

// scriptedStreamer replays a recorded answer as chunks of at most chunkRunes
// runes, exercising arbitrary delta boundaries.
type scriptedStreamer struct {
	answer     string
	chunkRunes int
}

func (s scriptedStreamer) StreamChat(_ context.Context, _, _ string, onDelta func(string)) error {
	runes := []rune(s.answer)
	size := s.chunkRunes
	if size <= 0 {
		size = 1
	}
	for i := 0; i < len(runes); i += size {
		end := min(i+size, len(runes))
		onDelta(string(runes[i:end]))
	}
	return nil
}

func TestRunStreamGuardsRecordedStreamEndToEnd(t *testing.T) {
	fragments := []Fragment{
		{Label: 1, MemoID: 101, MemoUID: "memo-one", Start: 0, End: len([]rune(fixtureDecisionOne)), Text: fixtureDecisionOne},
		{Label: 2, MemoID: 102, MemoUID: "memo-two", Start: 0, End: len([]rune(fixtureDecisionTwo)), Text: fixtureDecisionTwo},
	}
	resolver := NewIndexResolver(fragments, nil)

	var events []Event
	var deltas string
	streamer := scriptedStreamer{
		answer:     "上周决定有两项。[1] 离线优先；[2] 周六迁移。另有幻觉 [7] 和坏引用 [memo:999:0-3]。",
		chunkRunes: 3,
	}
	accepted, rejected, err := RunStream(context.Background(), streamer, "sys", "user", resolver, func(ev Event) {
		events = append(events, ev)
		if ev.Kind == EventDelta {
			deltas += ev.Delta
		}
	})
	require.NoError(t, err)
	require.Equal(t, 2, accepted)
	require.Equal(t, 2, rejected) // [7] unknown ordinal + memo:999 range unknown

	require.Contains(t, deltas, "[1]")
	require.Contains(t, deltas, "[2]")
	require.NotContains(t, deltas, "[7]")
	require.NotContains(t, deltas, "memo:999")

	var citationMemoIDs []int32
	var reasons []string
	for _, ev := range events {
		switch ev.Kind {
		case EventCitation:
			citationMemoIDs = append(citationMemoIDs, ev.Citation.MemoID)
		case EventRejection:
			reasons = append(reasons, ev.Rejection.Reason)
		default:
			// EventDelta chunks are asserted through the concatenated deltas.
		}
	}
	require.ElementsMatch(t, []int32{101, 102}, citationMemoIDs)
	require.ElementsMatch(t, []string{ReasonUnknownRef, ReasonUnknownRef}, reasons)
}

func TestIndexResolverRevokedVerifierFailsClosed(t *testing.T) {
	fragments := []Fragment{{Label: 1, MemoID: 103, MemoUID: "memo-private", Start: 0, End: 10, Text: RuneSlice(fixturePrivateHR, 0, 10)}}
	resolver := NewIndexResolver(fragments, func(_ context.Context, memoID int32) bool {
		return memoID != 103 // permission lost mid-stream
	})
	cit, rej := resolver.ResolveOrdinal(context.Background(), 1)
	require.NotNil(t, rej)
	require.Equal(t, ReasonAccessRevoked, rej.Reason)
	require.Equal(t, int32(0), cit.MemoID)
}
