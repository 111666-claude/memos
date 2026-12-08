# AI Image Text Extraction Design

Status: Unreleased

Date: 2026-12-08

Existing domain language: [Memos context](../../CONTEXT.md)

Related: [API abuse controls](api-abuse-controls.md) for the rate-limit scope, `filter/README.md` and `filter/MAINTENANCE.md` for the filter engine.

## Summary

A memo can carry a photograph of a whiteboard, a printed page, or handwritten notes. The image itself is not searchable, and asking the
writer to retype what it says defeats the point of attaching it. This design adds an optional, AI-backed flow that recognizes the text
in an image attachment and stores it in an **independent extraction layer** on the memo.

The flow has two explicit steps:

1. **Preview** reads a stored image attachment the caller may already access, asks the configured vision model for structured text and
   normalized positions, and returns the result without writing anything.
2. **Confirm** writes the previewed result into the memo's extraction layer only after re-checking that the attachment still holds the
   same bytes the model saw.

The memo's Markdown content is never modified by the flow. The layer lives in the memo payload, alongside `property`, `location`, and
`tags`, and is the only part of the payload the confirmation write can change.

## Goals

- A writer can preview recognized text and its position before anything is persisted.
- Hallucinated, malformed, or empty model output never reaches a memo without the writer seeing it first; an empty result confirms nothing.
- Replacing or deleting an attachment between preview and confirm cannot persist stale text.
- A memo's original content is never overwritten, and a memo edited concurrently with a confirm is not overwritten either.
- Recognized text is discoverable through the same search box as memo content, without scanning block structures in SQL.
- The feature is off until an administrator configures a vision provider and model, and every preview is rate limited per user.

## Non-goals

- No automatic, background extraction. A preview and an explicit confirm are always required.
- No edits to the recognized text in the first revision; the writer confirms the model's blocks or previews again.
- No full-text index. Search uses the same SQL `LIKE`-style matching as `content.contains`, over a pre-joined search string.
- HEIC and other formats the vision endpoints do not accept are out of scope; extraction supports JPEG, PNG, WebP, and GIF.

## The two RPCs

Both live on `AIService` and require an authenticated user, following `Transcribe` and `SuggestTags`.

### `PreviewImageTextExtraction`

Input: an attachment resource name. The server resolves the attachment through the same access check as the authenticated file route
(`checkAttachmentAccess`), so a caller can only extract from an image they could already view. It then:

1. Refuses non-image or unsupported MIME types and attachments larger than 20 MiB, reading the stored object with
   `io.LimitReader(limit+1)` so an oversized object cannot fully enter memory.
2. Resolves the configured `ImageExtractionConfig` provider and model; an unset config turns the feature off with `FailedPrecondition`.
3. Charges the `image_extraction_user` rate-limit scope only once the request is known to reach the provider.
4. Calls the vision model over the provider's native multimodal API (OpenAI Chat Completions, Anthropic Messages, or Gemini
   GenerateContent), sending the image inline as a base64 data URL rather than a server-fetchable URL.
5. Returns the structured blocks plus a `sha256:` fingerprint of the exact bytes read. Nothing is written.

The prompt instructs the model to treat the image as data, return only a fixed JSON shape, transcribe faithfully without inventing
text, and return an empty block list when no text is readable. Provider responses are shape-checked in `provider/ai`: block text is
trimmed, coordinates are normalized into the unit square or marked unplaced as zero boxes, block count and text length are bounded,
and a malformed reply becomes `ErrUnusableResponse`, which the API maps to the existing AI failure envelope rather than storing it.

### `ConfirmImageTextExtraction`

Input: the memo name, attachment name, the preview fingerprint, and the previewed blocks. The server:

1. Requires memo management rights (`access.CanManageMemo`).
2. Verifies the attachment still exists and is still bound to that memo; a concurrent delete answers `NotFound`.
3. Re-reads the attachment and compares its fingerprint. Replacing an attachment keeps its identity while changing its object, so only
   a byte comparison detects it; a mismatch answers `FailedPrecondition` and writes nothing.
4. Re-validates every client-supplied block, since the preview travels through an untrusted client.
5. Writes the layer with a conditional store update keyed on the memo content it read, and dispatches the standard memo updated
   side effects (SSE invalidation and webhook).

## The independent extraction layer

The layer is a new `MemoPayload.image_text_extraction` message (field 4, the next free number). It holds one
`AttachmentExtraction` per confirmed attachment, keyed by attachment UID, with the confirmation time, the content fingerprint, the
positioned blocks, and a per-attachment `search_text`. A memo-wide `search_text` joins every attachment's text at one JSON path.

Because the payload is a JSON column on all three drivers, adding the layer needs no table migration. The write is a dedicated driver
method, `SetMemoImageTextExtraction`, modeled on `RefreshMemoDerivedPayload`:

- SQLite and MySQL use `JSON_SET` on only `$.imageTextExtraction`; Postgres uses `jsonb_set` on the same key. Every other payload key
  (`tags`, `property`, `location`) is preserved.
- The `WHERE id = ? AND content = ?` guard (binary on MySQL) means the update matches no row when the memo content changed, or the memo
  was deleted, after the read. The method reports whether a row matched, and a miss becomes a `FailedPrecondition` retry signal rather
  than an overwrite.
- The memo's `updated_ts` is deliberately not touched by this write, matching the derived-payload refresh convention.

Confirming one attachment replaces only that attachment's entry; other confirmed attachments and the memo-wide search text are
recomputed.

## Search

A new memo filter field, `image_text`, is a JSON-backed string over
`payload.imageTextExtraction.searchText`. It uses a new `FieldKindJSONString` field kind that renders through the existing JSON access
helpers (`JSON_EXTRACT` on SQLite/MySQL, `->>` on Postgres) and supports `contains`, `startsWith`, `endsWith`, `matches`, equality, and
`size()`, with the same case-folding and escaping as `content`.

The web search box composes each keyword as
`(content.contains(k) || image_text.contains(k))`, so a single search covers both the writer's own Markdown and the recognized text.
Advanced CEL users can still target the layer alone with `image_text.contains(...)`. A memo whose only match is in its content never
matches an `image_text` predicate, and vice versa: the two text stores stay independent.

## Configuration and capability

- `InstanceAISetting` gains `ImageExtractionConfig { provider_id, model }` in both the API and store protos, alongside the transcription
  and text generation configs. The instance settings converter normalizes and validates it with the same provider-existence and
  capability checks.
- The provider catalog gains `CapabilityImageExtraction`, registered for the vision-capable types (OpenAI, Anthropic, Gemini,
  OpenRouter, Ollama, and the two compatible protocols). `AICapabilityKind.IMAGE_TEXT_EXTRACTION` exposes it to the settings UI, which
  gains a provider/model section identical in shape to text generation.
- `InstanceProfile.AIFeatures.image_text_extraction` tells the web client whether to show the extraction action, exactly like the
  other two AI features.

## Safety and abuse controls

- The preview RPC joins `PublicMethods` for no one: authentication is always required, and confirm additionally requires memo
  management.
- Per-user previews share the AI feature budget shape (`image_extraction_user`, 20/hour by default). The scope is charged only after
  authentication, access, MIME type, and configuration checks pass, so an invalid or unconfigured request spends no budget.
- Image bytes are capped at 20 MiB both by the stored size and the bounded read, and the pixel decoder guard (`imagelimit`) remains
  available to callers that decode the image.
- Provider errors go through the existing `ClassifyFailure` path: the caller receives a fixed message and machine reason, while the
  upstream body and URL stay in the server log.

## Testing

- `provider/ai`: recorded HTTP fixtures for all three protocols, an empty-result reply, a malformed reply, coordinate normalization,
  and an unsupported protocol.
- `server/api/test`: a fixed 1x1 PNG with recorded normal and malformed provider responses; preview writes nothing; confirm preserves
  content and other payload keys and makes the layer searchable; a replaced attachment (fingerprint mismatch), a concurrent delete,
  an empty extraction, a fabricated fingerprint, and a non-manager are all refused.
- `store/test`: the guarded layer write preserves tags, property, location, and `updated_ts`, and a stale content snapshot matches no
  row. Runs on every driver via Testcontainers.
- `filter`: rendered SQL per dialect and a SQLite-backed check that the predicate matches only payload layer text.
- Web: service and hook unit tests with mocked Connect clients covering preview, empty results, errors, fingerprint guarding, and
  cache invalidation; the existing locale test enforces the new keys across every language.
