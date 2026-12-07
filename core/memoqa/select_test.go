package memoqa

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

// The three fixed memos mirror the acceptance scenario: two Space-audience
// decisions readable by both members and one author-only private memo.
const (
	fixtureDecisionOne = "上周产品评审决定：下个版本优先交付离线模式，负责人是 Alice。"
	fixtureDecisionTwo = "上周运维复盘决定：数据库迁移安排在周六凌晨，并准备回滚预案。"
	fixturePrivateHR   = "上周人事决定：Bob 加入平台组，薪酬信息保密。"
)

func fixtureSources() []Source {
	return []Source{
		{MemoID: 101, MemoUID: "memo-one", Content: fixtureDecisionOne, CreatedTs: 3000},
		{MemoID: 102, MemoUID: "memo-two", Content: fixtureDecisionTwo, CreatedTs: 2000},
		{MemoID: 103, MemoUID: "memo-private", Content: fixturePrivateHR, CreatedTs: 1000},
	}
}

func sourceContentByID(sources []Source, id int32) string {
	for _, s := range sources {
		if s.MemoID == id {
			return s.Content
		}
	}
	return ""
}

func TestSelectRanksChineseDecisionsAndKeepsRuneOffsets(t *testing.T) {
	sources := fixtureSources()
	sel := Select("上周决定了什么", sources, SelectOptions{})
	require.Len(t, sel.Included, 3)
	require.False(t, sel.Truncated)
	require.Equal(t, 3, sel.MatchedWindows)
	require.Equal(t, DefaultBudgetChars, sel.BudgetChars)

	// Every fragment carries offsets that reproduce its text in the source.
	for _, f := range sel.Included {
		original := sourceContentByID(sources, f.MemoID)
		require.Equal(t, f.Text, RuneSlice(original, f.Start, f.End), "fragment %d offsets must reproduce text", f.MemoID)
		require.Equal(t, f.Label, int(f.Label))
	}

	// All three decisions share the query terms 上周/决定, so every memo is covered.
	ids := []int32{sel.Included[0].MemoID, sel.Included[1].MemoID, sel.Included[2].MemoID}
	require.ElementsMatch(t, []int32{101, 102, 103}, ids)
}

func TestSelectAppliesBudgetAndReportsTruncation(t *testing.T) {
	sel := Select("上周决定", fixtureSources(), SelectOptions{BudgetChars: 40})
	require.True(t, sel.Truncated, "a 40-rune budget cannot hold three ~25-rune fragments")
	require.NotEmpty(t, sel.Included)

	used := 0
	for _, f := range sel.Included {
		used += len([]rune(f.Text))
	}
	require.LessOrEqual(t, used, 40)
	// Equal-score ties break by memo id, so memo 101 ranks first.
	require.Equal(t, int32(101), sel.Included[0].MemoID)
}

func TestSelectCapsFragments(t *testing.T) {
	sources := make([]Source, 0, 20)
	for i := range 20 {
		sources = append(sources, Source{
			MemoID:  int32(1000 + i),
			MemoUID: "u",
			Content: "上周决定事项编号 " + string(rune('a'+i%26)) + " 与离线迁移",
		})
	}
	sel := Select("上周决定 离线", sources, SelectOptions{MaxFragments: 3, BudgetChars: 100000})
	require.Len(t, sel.Included, 3)
	require.True(t, sel.Truncated)
}

func TestSelectNoMatchReturnsEmpty(t *testing.T) {
	sel := Select("quantum entanglement", fixtureSources(), SelectOptions{})
	require.Empty(t, sel.Included)
	require.False(t, sel.Truncated)
	require.Equal(t, 3, sel.ScannedMemos)
}

func TestSelectIsDeterministic(t *testing.T) {
	first := Select("上周决定", fixtureSources(), SelectOptions{})
	for range 5 {
		again := Select("上周决定", fixtureSources(), SelectOptions{})
		require.Equal(t, first.Included, again.Included)
	}
}

func TestWindowingSplitsLongParagraphAtSentenceBoundary(t *testing.T) {
	content := "第一句决定内容。" + "第二句" + strings.Repeat("呀", 500) + "。结尾。"
	spans := splitWindows(content, 100)
	require.Greater(t, len(spans), 1)
	for _, span := range spans {
		require.LessOrEqual(t, len([]rune(span.text)), 100)
		require.Equal(t, span.text, RuneSlice(content, span.start, span.end))
	}
}

func TestNormalizeQuestionBoundsLength(t *testing.T) {
	require.Equal(t, "你好", NormalizeQuestion("  你好 \n"))
	long := strings.Repeat("问", MaxQuestionRunes+50)
	got := NormalizeQuestion(long)
	require.Equal(t, MaxQuestionRunes, len([]rune(got)))
}
