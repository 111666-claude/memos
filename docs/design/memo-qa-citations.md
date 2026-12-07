# Bounded Space Q&A with Guarded Citations Design

Status: Unreleased

Date: 2026-12-08

Existing domain language: [Memos context](../../CONTEXT.md)

Related: [API Abuse Controls](api-abuse-controls.md) for the per-user rate-limit scope,
`server/api/ai_service.go` for the existing AI task wiring, and `core/access/memo.go`
for memo read decisions.

## Summary

Answering "what did we decide last week" by sending a whole Space to the model leaks
memos the caller may not read: Space membership does not grant access to another
member's `PRIVATE` memo, and archived, invalid, or dangling-placement rows must never
reach the prompt.

This design adds `AIService.AnswerMemoQuestion`, a server-streaming RPC that runs a
bounded retrieval-and-answer pipeline:

1. Resolve the named Space and the signed-in viewer.
2. Load normal-lifecycle memos placed in that Space through the store's typed
   `MemoAccessScope` predicate (the same SQL boundary `ListMemos` uses), then
   re-evaluate `access.CheckMemoReadContext` for every row. Only the allowed memos
   become candidates.
3. Split candidate content into bounded windows with exact rune offsets, rank windows
   by deterministic lexical overlap with the question (CJK bigrams plus Latin words),
   and pack the ranked windows into a character budget. Dropped windows set the
   `Done.truncated` flag and a `CONTEXT_TRUNCATED` notice explains the cut.
4. Render only the included fragments, each with a stable `[n]` label and its memo ID
   and `positions=start-end` header, into the model prompt.
5. Stream the model's answer through a stateful citation guard. Markers are assembled
   across delta chunks; every marker is resolved against the authorized fragment set
   and re-checked against live read access. Valid markers pass through as inline text
   and emit a `MemoCitation` carrying memo ID, resource name, rune offsets, and the
   exact quote. Unknown or revoked markers are withheld from the answer and emit a
   `CitationRejection` (`unknown_ref`, `access_revoked`, or `malformed_ref`).

The model is never given the whole Space and never sees a memo the caller cannot read
at retrieval time; the guard is a second, delivery-time boundary so a citation to a
memo whose access changed mid-stream cannot be delivered.

## Contract

`proto/api/ai_service.proto` defines:

- `AnswerMemoQuestionRequest { question; space; max_context_chars }` — `space` is a
  `spaces/{uid}` resource name or bare UID; the budget clamps to `[64, 64000]` runes
  with a 12000 default; question is trimmed and bounded to 2000 runes.
- `AnswerMemoQuestionEvent` is a oneof stream frame: `answer_delta`, `citation`,
  `citation_rejected`, `notice`, `done`.
- `MemoCitation { ref; memo_id; memo; start; end; quote }` — offsets are zero-based
  half-open Unicode code points into the memo's Markdown content.
- `AnswerMemoQuestionDone { candidate_memos; fragments; truncated; rejected_citations }`.

Transport bindings: Connect procedure `/memos.api.AIService/AnswerMemoQuestion`
(server-streaming, the web client's path) and REST `POST /api/ai:answerMemoQuestion`.
The proto HTTP annotation generates a grpc-gateway binding, but the in-process
`RegisterAIServiceHandlerServer` transport cannot host streaming RPCs (its generated
stub returns `Unimplemented`), so the REST path is served by
`APIService.ServeAnswerMemoQuestionHTTP`, a raw handler (same precedent as `/api/sse`)
that authenticates the bearer token and writes newline-delimited JSON frames
(`application/x-ndjson`). The Connect wrapper authenticates the streaming request
itself because the shared `AuthInterceptor.WrapStreamingHandler` is a pass-through
(the service had no streaming RPC before this one); both transports propagate the
identity into the handler context and fail closed with `Unauthenticated`. The method
is protected like every other `AIService` RPC; it is not in `acl_config.go`'s public
map. A new `ratelimit.ScopeMemoQAUser` policy (30/hour per user) is charged after
request validation and before the provider call.

The endpoint uses the instance's configured `TextGeneration` provider/model. Only the
OpenAI Chat Completions streaming wire protocol is implemented by
`provider/ai.StreamChatCompletion` (OpenAI, DeepSeek, OpenRouter, Ollama,
OpenAI-compatible); other protocols fail with `FailedPrecondition` rather than
silently degrading. Provider failures go through the existing `ai.ClassifyFailure` +
`newAIFailureError` contract, so upstream text never reaches the caller.

## Citation grammar

The prompt teaches the model two marker shapes; the guard parses both incrementally:

- Ordinal: `[n]`, where `n` is the 1-based label of a budget-included fragment in
  prompt order. The citation resolves to that fragment's full window span and text.
- Explicit position: `[memo:<memo_id>:<start>-<end>]`. The range must be contained in
  an offered fragment for that memo; the delivered citation carries the authoritative
  offsets and the exact source substring.

Bracketed text that is not a citation shape (for example `[note]`) passes through as
ordinary prose. A citation-shaped marker that fails resolution is never forwarded:
its characters are omitted from `answer_delta` and a rejection frame is emitted. A
marker split across model deltas is buffered until its closing `]`; an unterminated
bracket at end of stream is flushed as literal text.

The server-side `CitationResolver` (`server/api/ai_service_qa.go`) is store-backed:
ordinal markers map to the selected fragments; range markers are checked against
fragment spans and then against a fresh `access.ResolveMemoReadContext` decision for
the viewer. A memo that exists but is denied yields `access_revoked`; a missing memo
or a range outside every offered fragment yields `unknown_ref`. The core package
(`core/memoqa`) defines the parser, selector, prompt builder, and resolver seam so
the guard is unit-testable with a scripted stream and a fake resolver.

## Bounds and cost

- Candidate memos per request: at most 200 rows from the Space-scoped access query.
- Fragment windows: target 420 runes, split on paragraph/sentence boundaries with
  exact offsets.
- Context budget: 12000 runes default, caller-adjustable within `[64, 64000]`; at most
  12 fragments are packed. Overflow sets `truncated` and sends
  `CONTEXT_TRUNCATED` before the model stream.
- No relevant fragment (positive lexical score) means no model call: the stream gets
  `NO_RELEVANT_MEMOS` and a terminal `done` with zero fragments.

Relevance is deliberately lexical and deterministic (no embeddings, no new tables):
the task is a bounded first interface, and deterministic ranking makes the
recorded-stream verification stable. A later semantic-search step can replace
`Select` with embedding ranking behind the same `Selection`/`Fragment` types.

## Verification

`server/api/test/memo_qa_test.go` runs the acceptance scenario against the real SQLite
test store and an `httptest` OpenAI SSE server replaying a recorded stream:

- Three fixed memos in one Space: two `SPACE`-audience decisions both users can read
  and Alice's `PRIVATE` HR memo placed in the same Space.
- Two users: Alice (author and Space admin) and Bob (accepted Space `USER` member).
- One recorded answer cites `[1]`, `[2]`, the private memo by explicit position, an
  unknown ordinal `[9]`, and a ghost memo id.

Assertions cover: Bob's stream delivers only the two shared citations with exact
memo IDs, `memos/{uid}` names, rune offsets, and quotes; the private marker is
rejected as `access_revoked` and never appears in his answer text; the recorded
request body for Bob's model call lacks the private memo's text and UID; Alice's
identical recording validates the private citation with its exact span and rejects
only the two unknown references. Separate tests pin auth/validation, the
not-configured state, budget truncation notice/flag, the no-match no-model-call path,
and provider error mapping. Two further black-box tests drive the real `NewHandler`
over HTTP with a minted access token: one parses the NDJSON REST frames through
`/api/ai:answerMemoQuestion` (and checks the 401 without credentials), and one uses
the generated Connect streaming client against `/memos.api.AIService/AnswerMemoQuestion`
(including the anonymous fail-closed path). Core tests (`core/memoqa/*_test.go`) cover ranking,
offsets, budget packing, split-chunk marker parsing, withholding, and revoked
resolution; `provider/ai/stream_test.go` replays recorded SSE and error classification.

## Layering

- `core/memoqa`: transport-free rules (selection, prompt, streaming guard, resolver
  interface). May import `store` types only via caller-supplied sources.
- `provider/ai`: OpenAI-protocol streaming wire call and failure classification.
- `server/api`: RPC handler, Space/memo authorization loading, store-backed
  resolver, proto event mapping, Connect adapter, rate limit.
- No schema or migration changes: the feature reads existing memo content and
  permissions only.
