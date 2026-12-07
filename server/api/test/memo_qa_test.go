package test

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"connectrpc.com/connect"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/encoding/protojson"

	apipb "github.com/usememos/memos/proto/gen/api"
	"github.com/usememos/memos/proto/gen/api/apiconnect"
	storepb "github.com/usememos/memos/proto/gen/store"
	"github.com/usememos/memos/server/auth"
	"github.com/usememos/memos/store"
)

// qaFakeStream collects AnswerMemoQuestion events for direct service calls,
// implementing the generated grpc.ServerStreamingServer interface.
type qaFakeStream struct {
	ctx    context.Context
	mu     sync.Mutex
	events []*apipb.AnswerMemoQuestionEvent
}

func (f *qaFakeStream) Send(event *apipb.AnswerMemoQuestionEvent) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.events = append(f.events, event)
	return nil
}

func (*qaFakeStream) SetHeader(metadata.MD) error  { return nil }
func (*qaFakeStream) SendHeader(metadata.MD) error { return nil }
func (*qaFakeStream) SetTrailer(metadata.MD)       {}
func (f *qaFakeStream) Context() context.Context   { return f.ctx }
func (*qaFakeStream) SendMsg(any) error            { return nil }
func (*qaFakeStream) RecvMsg(any) error            { return nil }

func (f *qaFakeStream) snapshot() []*apipb.AnswerMemoQuestionEvent {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := make([]*apipb.AnswerMemoQuestionEvent, len(f.events))
	copy(out, f.events)
	return out
}

func (f *qaFakeStream) answerText() string {
	var b strings.Builder
	for _, ev := range f.snapshot() {
		if d := ev.GetAnswerDelta(); d != "" {
			b.WriteString(d)
		}
	}
	return b.String()
}

func (f *qaFakeStream) citations() []*apipb.MemoCitation {
	var out []*apipb.MemoCitation
	for _, ev := range f.snapshot() {
		if c := ev.GetCitation(); c != nil {
			out = append(out, c)
		}
	}
	return out
}

func (f *qaFakeStream) rejections() []*apipb.CitationRejection {
	var out []*apipb.CitationRejection
	for _, ev := range f.snapshot() {
		if r := ev.GetCitationRejected(); r != nil {
			out = append(out, r)
		}
	}
	return out
}

func (f *qaFakeStream) notices() []*apipb.MemoQANotice {
	var out []*apipb.MemoQANotice
	for _, ev := range f.snapshot() {
		if n := ev.GetNotice(); n != nil {
			out = append(out, n)
		}
	}
	return out
}

func (f *qaFakeStream) done() *apipb.AnswerMemoQuestionDone {
	for _, ev := range f.snapshot() {
		if d := ev.GetDone(); d != nil {
			return d
		}
	}
	return nil
}

// The three fixed memos of the acceptance scenario: two Space-audience
// decisions readable by both members and Alice's author-only private memo.
const (
	qaProductDecision = "上周产品评审决定：下个版本优先交付离线模式，负责人是 Alice。"
	qaOpsDecision     = "上周运维复盘决定：数据库迁移安排在周六凌晨，并准备回滚预案。"
	qaPrivateHR       = "上周人事决定：Bob 加入平台组，薪酬信息保密。"

	qaSecretPhrase = "薪酬信息保密"
)

type qaWorld struct {
	t        *testing.T
	ts       *TestService
	ctx      context.Context
	alice    *store.User
	bob      *store.User
	aliceCtx context.Context
	bobCtx   context.Context
	space    *store.Space
	memo1    *store.Memo
	memo2    *store.Memo
	memo3    *store.Memo
}

func newQAWorld(t *testing.T) *qaWorld {
	t.Helper()
	ctx := context.Background()
	ts := NewTestService(t)
	t.Cleanup(ts.Cleanup)

	alice, err := ts.CreateRegularUser(ctx, "qa-alice")
	require.NoError(t, err)
	bob, err := ts.CreateRegularUser(ctx, "qa-bob")
	require.NoError(t, err)

	space, err := ts.Store.CreateSpace(ctx, &store.Space{UID: "qa-decisions-space", Title: "上周决策空间"}, alice.ID)
	require.NoError(t, err)
	_, err = ts.InviteAndAcceptSpaceMember(ctx, &store.SpaceMember{
		SpaceID: space.ID,
		UserID:  bob.ID,
		Role:    store.SpaceMemberRoleUser,
	}, alice.ID)
	require.NoError(t, err)

	create := func(uid, content string, visibility store.Visibility) *store.Memo {
		memo, err := ts.Store.CreateMemo(ctx, &store.Memo{
			UID:        uid,
			CreatorID:  alice.ID,
			Content:    content,
			Visibility: visibility,
			RowStatus:  store.Normal,
			SpaceID:    &space.ID,
		})
		require.NoError(t, err)
		return memo
	}
	memo1 := create("qa-decision-product", qaProductDecision, store.SpaceAudience)
	memo2 := create("qa-decision-ops", qaOpsDecision, store.SpaceAudience)
	memo3 := create("qa-private-hr", qaPrivateHR, store.Private)

	return &qaWorld{
		t: t, ts: ts, ctx: ctx, alice: alice, bob: bob,
		aliceCtx: ts.CreateUserContext(ctx, alice.ID),
		bobCtx:   ts.CreateUserContext(ctx, bob.ID),
		space:    space, memo1: memo1, memo2: memo2, memo3: memo3,
	}
}

// upsertQAISetting points the instance text-generation provider at endpoint.
func (w *qaWorld) upsertQAISetting(endpoint string) {
	w.t.Helper()
	_, err := w.ts.Store.UpsertInstanceSetting(w.ctx, &storepb.InstanceSetting{
		Key: storepb.InstanceSettingKey_AI,
		Value: &storepb.InstanceSetting_AiSetting{AiSetting: &storepb.InstanceAISetting{
			Providers: []*storepb.AIProviderConfig{{
				Id: "openai-qa", Title: "OpenAI QA", Type: storepb.AIProviderType_OPENAI,
				Endpoint: endpoint, ApiKey: "sk-qa-recorded",
			}},
			TextGeneration: &storepb.TextGenerationConfig{ProviderId: "openai-qa", Model: "qa-recorded-model"},
		}},
	})
	require.NoError(w.t, err)
}

// writeQARecording replays answer as a recorded OpenAI SSE stream, sliced into
// tiny delta chunks so markers are split across wire events.
func writeQARecording(t *testing.T, w http.ResponseWriter, answer string) {
	t.Helper()
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.WriteHeader(http.StatusOK)
	var flusher http.Flusher
	if f, ok := w.(http.Flusher); ok {
		flusher = f
	}
	runes := []rune(answer)
	const chunkSize = 3
	for i := 0; i < len(runes); i += chunkSize {
		end := min(i+chunkSize, len(runes))
		payload, err := json.Marshal(map[string]any{
			"id":     "qa-recorded",
			"object": "chat.completion.chunk",
			"choices": []map[string]any{{
				"index":         0,
				"delta":         map[string]string{"content": string(runes[i:end])},
				"finish_reason": nil,
			}},
		})
		require.NoError(t, err)
		_, err = fmt.Fprintf(w, "data: %s\n\n", payload)
		require.NoError(t, err)
		if flusher != nil {
			flusher.Flush()
		}
	}
	_, _ = io.WriteString(w, "data: [DONE]\n\n")
	if flusher != nil {
		flusher.Flush()
	}
}

// startRecordingServer serves the fixed recording and captures the assembled
// user prompt of every request for isolation assertions.
func (w *qaWorld) startRecordingServer(answer string, capturedPrompts *[]string, capturedMu *sync.Mutex) *httptest.Server {
	w.t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		require.Equal(w.t, "/v1/chat/completions", r.URL.Path)
		require.Equal(w.t, "Bearer sk-qa-recorded", r.Header.Get("Authorization"))
		body, err := io.ReadAll(r.Body)
		require.NoError(w.t, err)
		var request map[string]any
		require.NoError(w.t, json.Unmarshal(body, &request))
		require.Equal(w.t, true, request["stream"])
		require.Equal(w.t, "qa-recorded-model", request["model"])
		if messages, ok := request["messages"].([]any); ok && len(messages) >= 2 {
			if userMsg, ok := messages[1].(map[string]any); ok {
				if prompt, ok := userMsg["content"].(string); ok {
					capturedMu.Lock()
					*capturedPrompts = append(*capturedPrompts, prompt)
					capturedMu.Unlock()
				}
			}
		}
		writeQARecording(w.t, rw, answer)
	}))
	w.t.Cleanup(srv.Close)
	w.upsertQAISetting(srv.URL)
	return srv
}

func (w *qaWorld) ask(ctx context.Context, question string, maxContextChars int32) *qaFakeStream {
	w.t.Helper()
	stream := &qaFakeStream{ctx: ctx}
	err := w.ts.Service.AnswerMemoQuestion(&apipb.AnswerMemoQuestionRequest{
		Question:        question,
		Space:           "spaces/" + w.space.UID,
		MaxContextChars: maxContextChars,
	}, stream)
	require.NoError(w.t, err)
	return stream
}

func runeLen(s string) int { return len([]rune(s)) }

func citationIDs(cits []*apipb.MemoCitation) []int32 {
	ids := make([]int32, 0, len(cits))
	for _, c := range cits {
		ids = append(ids, c.GetMemoId())
	}
	return ids
}

func rejectionReasons(rs []*apipb.CitationRejection) map[string]int {
	counts := map[string]int{}
	for _, r := range rs {
		counts[r.GetReason()]++
	}
	return counts
}

// qaRecordingAnswer is the fixed recorded model stream shared by both users.
// It cites the two shared Space memos by ordinal, Alice's private memo by an
// explicit memo/position marker, an unknown ordinal, and a ghost memo id.
func (w *qaWorld) qaRecordingAnswer() string {
	privateRange := fmt.Sprintf("memo:%d:0-%d", w.memo3.ID, runeLen(qaPrivateHR))
	return strings.Join([]string{
		"上周的决定有三项。[1] 产品侧确定下个版本优先交付离线模式。",
		"[2] 运维侧决定周六凌晨迁移数据库并准备回滚。",
		"另有一项人事安排 [" + privateRange + "]。",
		"还有一个不存在的来源 [9] 和幽灵备忘录 [memo:99999999:0-5]。",
	}, "")
}

// TestAnswerMemoQuestionCitationsAndIsolation is the acceptance scenario:
// three fixed memos, two users, one recorded model stream. It checks that
// citations carry memo id and original positions, that the private memo never
// reaches Bob's prompt or delivered citations, and that the same stream's
// reference to the private memo is refused for Bob but accepted for Alice.
func TestAnswerMemoQuestionCitationsAndIsolation(t *testing.T) {
	w := newQAWorld(t)

	var (
		prompts []string
		mu      sync.Mutex
	)
	w.startRecordingServer(w.qaRecordingAnswer(), &prompts, &mu)

	const question = "上周决定了什么？"

	// Bob is a Space member but not the author of the private memo.
	bobStream := w.ask(w.bobCtx, question, 0)
	bobDone := bobStream.done()
	require.NotNil(t, bobDone)
	require.Equal(t, int32(2), bobDone.GetCandidateMemos(), "Bob scans only the two readable Space memos")
	require.Equal(t, int32(2), bobDone.GetFragments())
	require.False(t, bobDone.GetTruncated())
	require.Equal(t, int32(3), bobDone.GetRejectedCitations())

	bobDeltas := bobStream.answerText()
	require.Contains(t, bobDeltas, "[1]")
	require.Contains(t, bobDeltas, "[2]")
	require.NotContains(t, bobDeltas, fmt.Sprintf("memo:%d", w.memo3.ID), "Bob's answer must not deliver the private-memo marker")
	require.NotContains(t, bobDeltas, "[9]")
	require.NotContains(t, bobDeltas, "99999999")

	bobCitations := bobStream.citations()
	require.ElementsMatch(t, []int32{w.memo1.ID, w.memo2.ID}, citationIDs(bobCitations))
	for _, c := range bobCitations {
		require.True(t, strings.HasPrefix(c.GetMemo(), "memos/"), c.GetMemo())
		require.Equal(t, int32(0), c.GetStart())
		require.Greater(t, c.GetEnd(), int32(0))
		require.NotEmpty(t, c.GetQuote())
	}
	// Exact source positions and quotes for the two fixed shared memos.
	byID := map[int32]*apipb.MemoCitation{}
	for _, c := range bobCitations {
		byID[c.GetMemoId()] = c
	}
	require.Equal(t, qaProductDecision, byID[w.memo1.ID].GetQuote())
	require.Equal(t, int32(runeLen(qaProductDecision)), byID[w.memo1.ID].GetEnd())
	require.Equal(t, "memos/"+w.memo1.UID, byID[w.memo1.ID].GetMemo())
	require.Equal(t, qaOpsDecision, byID[w.memo2.ID].GetQuote())
	require.Equal(t, int32(runeLen(qaOpsDecision)), byID[w.memo2.ID].GetEnd())

	bobRejections := bobStream.rejections()
	require.Equal(t, map[string]int{"access_revoked": 1, "unknown_ref": 2}, rejectionReasons(bobRejections))
	var sawRevokedPrivate, sawUnknownOrdinal, sawUnknownGhost bool
	for _, r := range bobRejections {
		switch {
		case strings.Contains(r.GetRef(), fmt.Sprintf("memo:%d:", w.memo3.ID)):
			sawRevokedPrivate = true
			require.Equal(t, "access_revoked", r.GetReason())
		case r.GetRef() == "[9]":
			sawUnknownOrdinal = true
			require.Equal(t, "unknown_ref", r.GetReason())
		case strings.Contains(r.GetRef(), "99999999"):
			sawUnknownGhost = true
			require.Equal(t, "unknown_ref", r.GetReason())
		default:
			// Any other rejection is asserted by the exact reason-count map above.
		}
	}
	require.True(t, sawRevokedPrivate, "the private memo reference must be rejected as access_revoked for Bob")
	require.True(t, sawUnknownOrdinal)
	require.True(t, sawUnknownGhost)

	// The recorded Bob request body proves retrieval-side isolation: the
	// private memo text and UID never left the server for Bob's model call.
	mu.Lock()
	require.Len(t, prompts, 1, "Bob's call is the first recorded request")
	bobPrompt := prompts[0]
	mu.Unlock()
	require.Contains(t, bobPrompt, qaProductDecision)
	require.Contains(t, bobPrompt, qaOpsDecision)
	require.NotContains(t, bobPrompt, qaSecretPhrase)
	require.NotContains(t, bobPrompt, w.memo3.UID)

	// Alice owns the private memo, so the identical recording validates it.
	aliceStream := w.ask(w.aliceCtx, question, 0)
	aliceDone := aliceStream.done()
	require.NotNil(t, aliceDone)
	require.Equal(t, int32(3), aliceDone.GetCandidateMemos())
	require.Equal(t, int32(3), aliceDone.GetFragments())
	require.Equal(t, int32(2), aliceDone.GetRejectedCitations())

	aliceCitations := aliceStream.citations()
	require.ElementsMatch(t, []int32{w.memo1.ID, w.memo2.ID, w.memo3.ID}, citationIDs(aliceCitations))
	aliceByID := map[int32]*apipb.MemoCitation{}
	for _, c := range aliceCitations {
		aliceByID[c.GetMemoId()] = c
	}
	privateCitation := aliceByID[w.memo3.ID]
	require.NotNil(t, privateCitation)
	require.Equal(t, "memos/"+w.memo3.UID, privateCitation.GetMemo())
	require.Equal(t, int32(0), privateCitation.GetStart())
	require.Equal(t, int32(runeLen(qaPrivateHR)), privateCitation.GetEnd())
	require.Equal(t, qaPrivateHR, privateCitation.GetQuote())
	require.Contains(t, aliceStream.answerText(), fmt.Sprintf("memo:%d:0-%d", w.memo3.ID, runeLen(qaPrivateHR)))

	for _, r := range aliceStream.rejections() {
		require.NotEqual(t, "access_revoked", r.GetReason(), "Alice may read her own private memo")
	}

	mu.Lock()
	require.Len(t, prompts, 2, "one recorded call per user")
	alicePrompt := prompts[1]
	mu.Unlock()
	require.Contains(t, alicePrompt, qaSecretPhrase)
	require.Contains(t, alicePrompt, w.memo3.UID)
}

// TestAnswerMemoQuestionValidationAndAuth pins the request gates.
func TestAnswerMemoQuestionValidationAndAuth(t *testing.T) {
	w := newQAWorld(t)
	stream := &qaFakeStream{ctx: context.Background()}
	err := w.ts.Service.AnswerMemoQuestion(&apipb.AnswerMemoQuestionRequest{
		Question: "anything", Space: "spaces/" + w.space.UID,
	}, stream)
	require.Equal(t, codes.Unauthenticated, status.Code(err))

	cases := []struct {
		name     string
		req      *apipb.AnswerMemoQuestionRequest
		wantCode codes.Code
	}{
		{"empty question", &apipb.AnswerMemoQuestionRequest{Question: "   ", Space: "spaces/" + w.space.UID}, codes.InvalidArgument},
		{"question too long", &apipb.AnswerMemoQuestionRequest{Question: strings.Repeat("问", 2001), Space: "spaces/" + w.space.UID}, codes.InvalidArgument},
		{"missing space", &apipb.AnswerMemoQuestionRequest{Question: "上周决定"}, codes.InvalidArgument},
		{"unknown space", &apipb.AnswerMemoQuestionRequest{Question: "上周决定", Space: "spaces/does-not-exist-qa"}, codes.NotFound},
		{"malformed space name", &apipb.AnswerMemoQuestionRequest{Question: "上周决定", Space: "not a resource name!!"}, codes.NotFound},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			s := &qaFakeStream{ctx: w.aliceCtx}
			err := w.ts.Service.AnswerMemoQuestion(tc.req, s)
			require.Equal(t, tc.wantCode, status.Code(err), "err=%v", err)
		})
	}
}

// TestAnswerMemoQuestionNotConfigured reports FailedPrecondition when no text
// generation model is wired.
func TestAnswerMemoQuestionNotConfigured(t *testing.T) {
	w := newQAWorld(t)
	stream := &qaFakeStream{ctx: w.aliceCtx}
	err := w.ts.Service.AnswerMemoQuestion(&apipb.AnswerMemoQuestionRequest{
		Question: "上周决定", Space: "spaces/" + w.space.UID,
	}, stream)
	require.Equal(t, codes.FailedPrecondition, status.Code(err))
	require.Contains(t, err.Error(), "text generation is not configured")
}

// TestAnswerMemoQuestionBudgetTruncation forces a small budget and checks the
// truncation notice and Done flag while the answer still cites a valid fragment.
func TestAnswerMemoQuestionBudgetTruncation(t *testing.T) {
	w := newQAWorld(t)
	answer := "根据记录，最相关的决定是 [1]。"
	var prompts []string
	var mu sync.Mutex
	w.startRecordingServer(answer, &prompts, &mu)

	stream := w.ask(w.aliceCtx, "上周决定", 64)
	done := stream.done()
	require.NotNil(t, done)
	require.True(t, done.GetTruncated(), "64 runes fit only the top two of three fragments")
	require.Equal(t, int32(2), done.GetFragments())

	var truncatedNotice *apipb.MemoQANotice
	for _, n := range stream.notices() {
		if n.GetCode() == "CONTEXT_TRUNCATED" {
			truncatedNotice = n
		}
	}
	require.NotNil(t, truncatedNotice)
	require.Contains(t, truncatedNotice.GetMessage(), "budget")

	cits := stream.citations()
	require.Len(t, cits, 1)
	require.Equal(t, w.memo1.ID, cits[0].GetMemoId())
	require.Empty(t, stream.rejections())
}

// TestAnswerMemoQuestionNoRelevantMemos skips the model and reports the empty
// result notice.
func TestAnswerMemoQuestionNoRelevantMemos(t *testing.T) {
	w := newQAWorld(t)
	var prompts []string
	var mu sync.Mutex
	// The server must not be called; if it is, the captured prompt is non-empty.
	w.startRecordingServer("should never be streamed", &prompts, &mu)

	stream := w.ask(w.aliceCtx, "zzzz qqqq unrelated", 0)
	done := stream.done()
	require.NotNil(t, done)
	require.Equal(t, int32(0), done.GetFragments())
	require.False(t, done.GetTruncated())
	var emptyNotice bool
	for _, n := range stream.notices() {
		if n.GetCode() == "NO_RELEVANT_MEMOS" {
			emptyNotice = true
		}
	}
	require.True(t, emptyNotice)
	mu.Lock()
	require.Empty(t, prompts, "the model must not be called without relevant fragments")
	mu.Unlock()
}

// TestAnswerMemoQuestionProviderFailure maps a provider 5xx to the fixed AI
// failure error instead of leaking the upstream body.
func TestAnswerMemoQuestionProviderFailure(t *testing.T) {
	w := newQAWorld(t)
	srv := httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, _ *http.Request) {
		rw.Header().Set("Content-Type", "application/json")
		rw.WriteHeader(http.StatusInternalServerError)
		_, _ = io.WriteString(rw, `{"error":{"code":"server_error","message":"upstream secret detail"}}`)
	}))
	defer srv.Close()
	w.upsertQAISetting(srv.URL)

	stream := &qaFakeStream{ctx: w.aliceCtx}
	err := w.ts.Service.AnswerMemoQuestion(&apipb.AnswerMemoQuestionRequest{
		Question: "上周决定", Space: "spaces/" + w.space.UID,
	}, stream)
	require.Equal(t, codes.Unavailable, status.Code(err))
	require.Contains(t, err.Error(), "failed to answer question")
	require.NotContains(t, err.Error(), "upstream secret detail")
}

// TestAnswerMemoQuestionHTTPGateway drives the real http.Handler (gateway +
// auth middleware) with a minted Bearer token and a recorded provider stream,
// parsing the newline-delimited JSON frames the gateway streams.
func TestAnswerMemoQuestionHTTPGateway(t *testing.T) {
	w := newQAWorld(t)
	var prompts []string
	var mu sync.Mutex
	w.startRecordingServer(w.qaRecordingAnswer(), &prompts, &mu)

	handler, err := w.ts.Service.NewHandler(w.ctx)
	require.NoError(t, err)
	httpSrv := httptest.NewServer(handler)
	t.Cleanup(httpSrv.Close)

	token, _, err := auth.GenerateAccessTokenV2(
		w.alice.ID, w.alice.Username, string(w.alice.Role), string(w.alice.RowStatus),
		w.alice.PasswordHash, []byte(w.ts.Secret),
	)
	require.NoError(t, err)

	// Unauthenticated HTTP call is refused by the shared gateway auth policy.
	noAuthReq := httptest.NewRequest(http.MethodPost, httpSrv.URL+"/api/ai:answerMemoQuestion",
		strings.NewReader(`{"question":"上周决定了什么？","space":"spaces/`+w.space.UID+`"}`))
	noAuthReq.Header.Set("Content-Type", "application/json")
	noAuthRec := httptest.NewRecorder()
	handler.ServeHTTP(noAuthRec, noAuthReq)
	require.Equal(t, http.StatusUnauthorized, noAuthRec.Code)

	body := strings.NewReader(`{"question":"上周决定了什么？","space":"spaces/` + w.space.UID + `"}`)
	req, err := http.NewRequestWithContext(w.ctx, http.MethodPost, httpSrv.URL+"/api/ai:answerMemoQuestion", body)
	require.NoError(t, err)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+token)

	resp, err := http.DefaultClient.Do(req)
	require.NoError(t, err)
	defer resp.Body.Close()
	require.Equal(t, http.StatusOK, resp.StatusCode)
	require.Contains(t, resp.Header.Get("Content-Type"), "application/x-ndjson")

	raw, err := io.ReadAll(resp.Body)
	require.NoError(t, err)

	var events []*apipb.AnswerMemoQuestionEvent
	for _, line := range strings.Split(strings.TrimSpace(string(raw)), "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		ev := &apipb.AnswerMemoQuestionEvent{}
		require.NoError(t, protojson.Unmarshal([]byte(line), ev), "frame: %s", line)
		events = append(events, ev)
	}

	var citationIDs []int32
	var rejected []*apipb.CitationRejection
	var done *apipb.AnswerMemoQuestionDone
	var delta strings.Builder
	for _, ev := range events {
		switch {
		case ev.GetCitation() != nil:
			citationIDs = append(citationIDs, ev.GetCitation().GetMemoId())
		case ev.GetCitationRejected() != nil:
			rejected = append(rejected, ev.GetCitationRejected())
		case ev.GetDone() != nil:
			done = ev.GetDone()
		case ev.GetAnswerDelta() != "":
			delta.WriteString(ev.GetAnswerDelta())
		default:
			// Notice frames are asserted in the dedicated truncation tests.
		}
	}
	require.NotNil(t, done)
	require.Equal(t, int32(3), done.GetFragments(), "Alice sees all three fixed memos over HTTP")
	require.ElementsMatch(t, []int32{w.memo1.ID, w.memo2.ID, w.memo3.ID}, citationIDs)
	require.Len(t, rejected, 2, "the unknown ordinal and ghost memo are refused over HTTP too")
	require.NotContains(t, delta.String(), "[9]")
	require.Contains(t, delta.String(), "[1]")

	mu.Lock()
	require.Len(t, prompts, 1)
	require.Contains(t, prompts[0], qaSecretPhrase, "Alice's HTTP call assembles her private memo into the prompt")
	mu.Unlock()
}

// TestAnswerMemoQuestionConnectStream exercises the native Connect
// server-streaming transport (the web client's path), including the
// streaming-wrapper authentication and the guarded event stream.
func TestAnswerMemoQuestionConnectStream(t *testing.T) {
	w := newQAWorld(t)
	var prompts []string
	var mu sync.Mutex
	w.startRecordingServer(w.qaRecordingAnswer(), &prompts, &mu)

	handler, err := w.ts.Service.NewHandler(w.ctx)
	require.NoError(t, err)
	httpSrv := httptest.NewServer(handler)
	t.Cleanup(httpSrv.Close)

	token, _, err := auth.GenerateAccessTokenV2(
		w.alice.ID, w.alice.Username, string(w.alice.Role), string(w.alice.RowStatus),
		w.alice.PasswordHash, []byte(w.ts.Secret),
	)
	require.NoError(t, err)

	client := apiconnect.NewAIServiceClient(httpSrv.Client(), httpSrv.URL)

	// Without credentials the streaming wrapper fails closed.
	anonReq := connect.NewRequest(&apipb.AnswerMemoQuestionRequest{
		Question: "上周决定了什么？", Space: "spaces/" + w.space.UID,
	})
	anonStream, anonErr := client.AnswerMemoQuestion(w.ctx, anonReq)
	if anonErr != nil {
		require.Equal(t, connect.CodeUnauthenticated, connect.CodeOf(anonErr))
	} else {
		for anonStream.Receive() {
		}
		require.Error(t, anonStream.Err())
		require.Equal(t, connect.CodeUnauthenticated, connect.CodeOf(anonStream.Err()))
		require.NoError(t, anonStream.Close())
	}

	req := connect.NewRequest(&apipb.AnswerMemoQuestionRequest{
		Question: "上周决定了什么？", Space: "spaces/" + w.space.UID,
	})
	req.Header().Set("Authorization", "Bearer "+token)

	stream, err := client.AnswerMemoQuestion(w.ctx, req)
	require.NoError(t, err)
	defer stream.Close()

	var citationIDs []int32
	rejected := 0
	var done *apipb.AnswerMemoQuestionDone
	var delta strings.Builder
	for stream.Receive() {
		ev := stream.Msg()
		switch {
		case ev.GetCitation() != nil:
			citationIDs = append(citationIDs, ev.GetCitation().GetMemoId())
		case ev.GetCitationRejected() != nil:
			rejected++
		case ev.GetDone() != nil:
			done = ev.GetDone()
		case ev.GetAnswerDelta() != "":
			delta.WriteString(ev.GetAnswerDelta())
		default:
			// Notice frames do not affect the citation assertions.
		}
	}
	require.NoError(t, stream.Err())
	require.NotNil(t, done)
	require.Equal(t, int32(3), done.GetFragments())
	require.ElementsMatch(t, []int32{w.memo1.ID, w.memo2.ID, w.memo3.ID}, citationIDs)
	require.Equal(t, 2, rejected)
	require.Contains(t, delta.String(), "[1]")
	require.NotContains(t, delta.String(), "[9]")

	mu.Lock()
	require.Len(t, prompts, 1, "the anonymous call must not reach the model; the authenticated Alice call does")
	mu.Unlock()
}
