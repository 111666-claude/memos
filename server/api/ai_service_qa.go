package api

import (
	"context"
	"fmt"
	"strconv"
	"strings"
	"unicode/utf8"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/usememos/memos/core/access"
	"github.com/usememos/memos/core/memoqa"
	"github.com/usememos/memos/internal/ratelimit"
	apipb "github.com/usememos/memos/proto/gen/api"
	"github.com/usememos/memos/provider/ai"
	"github.com/usememos/memos/store"
)

const (
	// memoQADefaultContextChars is the default fragment budget, matching the core default.
	memoQADefaultContextChars = memoqa.DefaultBudgetChars
	// memoQAMinContextChars floors a caller-supplied budget so a request can still
	// admit at least one short fragment and the truncation behavior stays meaningful.
	memoQAMinContextChars = 64
	// memoQAMaxContextChars caps the prompt a single question can assemble.
	memoQAMaxContextChars = 64000
	// memoQAMaxCandidateMemos bounds the Space memos scanned per request; relevance
	// selection and the fragment budget bound what reaches the model.
	memoQAMaxCandidateMemos = 200
)

// AnswerMemoQuestion streams a bounded, permission-scoped answer about one Space.
//
// The candidate set is built from memos the caller may read in the named Space
// (SQL access predicate plus a per-memo read decision). Relevant windows are
// selected within the context budget and only those fragments are sent to the
// model. The streamed answer passes through the memoqa citation guard, which
// resolves every marker against the authorized fragments and re-checks read
// access; unknown or revoked references are withheld and reported.
func (s *APIService) AnswerMemoQuestion(req *apipb.AnswerMemoQuestionRequest, stream apipb.AIService_AnswerMemoQuestionServer) error {
	ctx := stream.Context()

	user, err := s.fetchCurrentUser(ctx)
	if err != nil {
		return status.Errorf(codes.Internal, "failed to get current user: %v", err)
	}
	if user == nil {
		return status.Error(codes.Unauthenticated, "user not authenticated")
	}

	rawQuestion := strings.TrimSpace(req.GetQuestion())
	if rawQuestion == "" {
		return status.Error(codes.InvalidArgument, "question is required")
	}
	if utf8.RuneCountInString(rawQuestion) > memoqa.MaxQuestionRunes {
		return status.Errorf(codes.InvalidArgument, "question must be at most %d characters", memoqa.MaxQuestionRunes)
	}
	question := memoqa.NormalizeQuestion(rawQuestion)

	spaceRef := strings.TrimSpace(req.GetSpace())
	if spaceRef == "" {
		return status.Error(codes.InvalidArgument, "space is required")
	}
	space, err := s.resolveQASpace(ctx, spaceRef)
	if err != nil {
		return err
	}

	budget := int(req.GetMaxContextChars())
	if budget == 0 {
		budget = memoQADefaultContextChars
	}
	if budget < memoQAMinContextChars {
		budget = memoQAMinContextChars
	}
	if budget > memoQAMaxContextChars {
		budget = memoQAMaxContextChars
	}

	// Charged only after validation, so malformed requests do not spend a budget.
	if err := s.throttleAndCharge(ratelimit.ScopeMemoQAUser, userKey(user.ID), 1); err != nil {
		return err
	}

	setting, err := s.Store.GetInstanceAISetting(ctx)
	if err != nil {
		return status.Errorf(codes.Internal, "failed to get AI setting: %v", err)
	}
	textCfg := setting.GetTextGeneration()
	if textCfg.GetProviderId() == "" || textCfg.GetModel() == "" {
		return status.Error(codes.FailedPrecondition, "text generation is not configured")
	}
	provider, err := s.resolveAIProvider(setting, textCfg.GetProviderId())
	if err != nil {
		return err
	}
	spec, _ := ai.LookupSpec(provider.Type)
	if !spec.Supports(ai.CapabilityTextGeneration) {
		return status.Errorf(codes.FailedPrecondition, "provider type %q cannot generate text", provider.Type)
	}
	if spec.Protocol != ai.ProtocolOpenAI {
		// The streaming wire adapter currently speaks the OpenAI Chat Completions
		// SSE protocol, which every OpenAI-compatible provider uses.
		return status.Errorf(codes.FailedPrecondition, "answer streaming is only supported for OpenAI-compatible providers (configured protocol: %s)", spec.Protocol)
	}

	candidates, err := s.loadQACandidates(ctx, user, space)
	if err != nil {
		return err
	}

	sources := make([]memoqa.Source, 0, len(candidates))
	memosByID := make(map[int32]*store.Memo, len(candidates))
	for _, memo := range candidates {
		sources = append(sources, memoqa.Source{
			MemoID:    memo.ID,
			MemoUID:   memo.UID,
			Content:   memo.Content,
			CreatedTs: memo.CreatedTs,
		})
		memosByID[memo.ID] = memo
	}
	selection := memoqa.Select(question, sources, memoqa.SelectOptions{BudgetChars: budget})

	var sendErr error
	emit := func(ev memoqa.Event) {
		if sendErr != nil {
			return
		}
		frame := qaProtoEvent(ev)
		if frame == nil {
			return
		}
		if err := stream.Send(frame); err != nil {
			sendErr = err
		}
	}
	sendNotice := func(code, message string) {
		if sendErr != nil {
			return
		}
		if err := stream.Send(&apipb.AnswerMemoQuestionEvent{Payload: &apipb.AnswerMemoQuestionEvent_Notice{
			Notice: &apipb.MemoQANotice{Code: code, Message: message},
		}}); err != nil {
			sendErr = err
		}
	}
	sendDone := func(rejected int) error {
		return stream.Send(&apipb.AnswerMemoQuestionEvent{Payload: &apipb.AnswerMemoQuestionEvent_Done{
			Done: &apipb.AnswerMemoQuestionDone{
				CandidateMemos:    int32(selection.ScannedMemos),
				Fragments:         int32(len(selection.Included)),
				Truncated:         selection.Truncated,
				RejectedCitations: int32(rejected),
			},
		}})
	}

	if len(selection.Included) == 0 {
		sendNotice(memoqa.NoticeNoRelevantMemos,
			"No readable memo in this Space matches the question; no model call was made.")
		if sendErr == nil {
			sendErr = sendDone(0)
		}
		return sendErr
	}

	if selection.Truncated {
		sendNotice(memoqa.NoticeContextTruncated, fmt.Sprintf(
			"The context budget of %d characters cut the least relevant fragments; only the %d most relevant fragments were sent, so the answer may be incomplete.",
			budget, len(selection.Included)))
	}

	systemInstruction, userPrompt := memoqa.BuildPrompt(question, selection.Included, selection.Truncated)
	resolver := &qaCitationResolver{
		store:     s.Store,
		viewer:    user,
		fragments: selection.Included,
		memos:     memosByID,
	}
	streamer := qaModelStreamer{cfg: provider, model: textCfg.GetModel()}

	_, rejected, runErr := memoqa.RunStream(ctx, streamer, systemInstruction, userPrompt, resolver, emit)
	if runErr != nil {
		if ctx.Err() != nil {
			return status.FromContextError(ctx.Err()).Err()
		}
		failure := ai.ClassifyFailure(runErr)
		logAIFailure("answer_memo_question", provider, textCfg.GetModel(), failure)
		return newAIFailureError("failed to answer question: ", provider, failure)
	}
	if sendErr != nil {
		// The client went away; the provider stream is canceled through ctx.
		return sendErr
	}
	return sendDone(rejected)
}

// resolveQASpace resolves a Space resource name ("spaces/{uid}") or a bare UID
// to an existing Space. It does not require membership: candidate retrieval
// applies the caller's read policy per memo, so a non-member only ever sees
// memos their audience allows.
func (s *APIService) resolveQASpace(ctx context.Context, ref string) (*store.Space, error) {
	uid := ref
	if strings.HasPrefix(ref, SpaceNamePrefix) {
		parsed, err := ExtractSpaceUIDFromName(ref)
		if err != nil {
			return nil, status.Errorf(codes.InvalidArgument, "invalid space name: %v", err)
		}
		uid = parsed
	}
	space, err := s.Store.GetSpace(ctx, &store.FindSpace{UID: &uid})
	if err != nil {
		return nil, status.Errorf(codes.Internal, "failed to get space: %v", err)
	}
	if space == nil {
		return nil, status.Error(codes.NotFound, "space not found")
	}
	return space, nil
}

// loadQACandidates lists normal-lifecycle memos in the Space that the caller's
// access scope admits, then re-evaluates each memo read context directly. The
// SQL predicate is the fast boundary; the per-memo decision keeps the handler
// aligned with core/access and gives the citation resolver the same facts.
func (s *APIService) loadQACandidates(ctx context.Context, user *store.User, space *store.Space) ([]*store.Memo, error) {
	limit := memoQAMaxCandidateMemos
	normalStatus := store.Normal
	find := &store.FindMemo{
		RowStatus: &normalStatus,
		Access:    newMemoAccessScope(user, true),
		Filters: []string{
			fmt.Sprintf("space == \"spaces/%s\"", space.UID),
		},
		Limit: &limit,
	}
	memos, err := s.Store.ListMemos(ctx, find)
	if err != nil {
		return nil, status.Errorf(codes.Internal, "failed to list space memos: %v", err)
	}
	allowed := make([]*store.Memo, 0, len(memos))
	for _, memo := range memos {
		readContext, err := access.ResolveMemoReadContext(ctx, s.Store, memo, user, false, nil)
		if err != nil {
			return nil, status.Errorf(codes.Internal, "failed to resolve memo access: %v", err)
		}
		if access.CheckMemoReadContext(readContext).Allowed() {
			allowed = append(allowed, memo)
		}
	}
	return allowed, nil
}

// qaModelStreamer adapts the provider streaming function to memoqa.Streamer.
type qaModelStreamer struct {
	cfg   ai.ProviderConfig
	model string
}

func (s qaModelStreamer) StreamChat(ctx context.Context, systemInstruction, userPrompt string, onDelta func(string)) error {
	return ai.StreamChatCompletion(ctx, s.cfg, s.model, systemInstruction, userPrompt, onDelta)
}

// qaCitationResolver binds model markers to the selected fragments and
// re-checks the viewer's read access at citation time, so a marker pointing at
// an unknown memo or one the viewer has since lost access to is refused.
type qaCitationResolver struct {
	store     *store.Store
	viewer    *store.User
	fragments []memoqa.Fragment
	memos     map[int32]*store.Memo
}

func (r *qaCitationResolver) ResolveOrdinal(ctx context.Context, label int) (memoqa.Citation, *memoqa.Rejection) {
	if label < 1 || label > len(r.fragments) {
		return memoqa.Citation{}, &memoqa.Rejection{
			Ref:    strconv.Itoa(label),
			Reason: memoqa.ReasonUnknownRef,
			Detail: "marker does not correspond to an offered fragment",
		}
	}
	fragment := r.fragments[label-1]
	if rej := r.ensureReadable(ctx, fragment.MemoID); rej != nil {
		rej.Ref = strconv.Itoa(label)
		return memoqa.Citation{}, rej
	}
	return memoqa.Citation{
		Ref:     strconv.Itoa(label),
		MemoID:  fragment.MemoID,
		MemoUID: fragment.MemoUID,
		Start:   fragment.Start,
		End:     fragment.End,
		Quote:   fragment.Text,
	}, nil
}

func (r *qaCitationResolver) ResolveRange(ctx context.Context, memoID int32, start, end int) (memoqa.Citation, *memoqa.Rejection) {
	ref := fmt.Sprintf("memo:%d:%d-%d", memoID, start, end)
	for _, fragment := range r.fragments {
		if fragment.MemoID != memoID {
			continue
		}
		if start < fragment.Start || end > fragment.End || end <= start {
			continue
		}
		if rej := r.ensureReadable(ctx, memoID); rej != nil {
			rej.Ref = ref
			return memoqa.Citation{}, rej
		}
		memo := r.memos[memoID]
		quote := memoqa.RuneSlice(fragment.Text, start-fragment.Start, end-fragment.Start)
		if memo != nil {
			// Prefer the authoritative content slice when the memo is at hand.
			quote = memoqa.RuneSlice(memo.Content, start, end)
		}
		return memoqa.Citation{
			Ref:     ref,
			MemoID:  memoID,
			MemoUID: fragment.MemoUID,
			Start:   start,
			End:     end,
			Quote:   quote,
		}, nil
	}

	// The range is not inside an offered fragment. If the memo exists but the
	// viewer cannot read it now, name the refusal access_revoked; otherwise the
	// reference is unknown to this bounded answer.
	if rej := r.ensureReadable(ctx, memoID); rej != nil {
		rej.Ref = ref
		return memoqa.Citation{}, rej
	}
	return memoqa.Citation{}, &memoqa.Rejection{
		Ref:    ref,
		Reason: memoqa.ReasonUnknownRef,
		Detail: "position range is not part of an authorized offered fragment",
	}
}

// ensureReadable resolves the memo (from the candidate map or the store) and
// evaluates the viewer's read decision. It returns a Rejection when access is
// denied or the memo is missing.
func (r *qaCitationResolver) ensureReadable(ctx context.Context, memoID int32) *memoqa.Rejection {
	memo := r.memos[memoID]
	if memo == nil {
		stored, err := r.store.GetMemo(ctx, &store.FindMemo{ID: &memoID})
		if err != nil {
			return &memoqa.Rejection{Reason: memoqa.ReasonUnknownRef, Detail: "memo lookup failed"}
		}
		memo = stored
	}
	if memo == nil {
		return &memoqa.Rejection{Reason: memoqa.ReasonUnknownRef, Detail: "memo does not exist"}
	}
	readContext, err := access.ResolveMemoReadContext(ctx, r.store, memo, r.viewer, false, nil)
	if err != nil {
		return &memoqa.Rejection{Reason: memoqa.ReasonUnknownRef, Detail: "memo access could not be resolved"}
	}
	if !access.CheckMemoReadContext(readContext).Allowed() {
		return &memoqa.Rejection{Reason: memoqa.ReasonAccessRevoked, Detail: "the referenced memo is not readable by the caller"}
	}
	return nil
}

// qaProtoEvent maps a core guard event to the streamed proto frame.
func qaProtoEvent(ev memoqa.Event) *apipb.AnswerMemoQuestionEvent {
	switch ev.Kind {
	case memoqa.EventDelta:
		return &apipb.AnswerMemoQuestionEvent{Payload: &apipb.AnswerMemoQuestionEvent_AnswerDelta{
			AnswerDelta: ev.Delta,
		}}
	case memoqa.EventCitation:
		citation := ev.Citation
		return &apipb.AnswerMemoQuestionEvent{Payload: &apipb.AnswerMemoQuestionEvent_Citation{
			Citation: &apipb.MemoCitation{
				Ref:    citation.Ref,
				MemoId: citation.MemoID,
				Memo:   buildMemoName(citation.MemoUID),
				Start:  int32(citation.Start),
				End:    int32(citation.End),
				Quote:  citation.Quote,
			},
		}}
	case memoqa.EventRejection:
		rejection := ev.Rejection
		return &apipb.AnswerMemoQuestionEvent{Payload: &apipb.AnswerMemoQuestionEvent_CitationRejected{
			CitationRejected: &apipb.CitationRejection{
				Ref:    rejection.Ref,
				Reason: rejection.Reason,
				Detail: rejection.Detail,
			},
		}}
	default:
		return nil
	}
}
