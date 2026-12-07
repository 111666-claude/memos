# Space Memo Templates Design

Status: Unreleased

Date: 2026-12-08

Existing domain language: [Memos context](../../CONTEXT.md)

## Summary

A Space administrator can define one structured memo template for a Space. The template declares a
small set of fields: required text fields and single-choice fields with fixed options. Every top-level
memo created in that Space is validated against the template version that is current at creation time,
and the submitted values are stored with the memo as an immutable snapshot. Updating the template
creates a new version and never changes memos created against an earlier version. Spaces without a
template keep today's behavior exactly.

## Goals

- Let a Space `ADMIN` create and update one versioned structured template per Space.
- Support two field kinds: required or optional free text, and a single choice from fixed options.
- Validate memo creation on the server against the template version current at submission time.
- Persist the validated values together with the memo content and the template version they satisfy.
- Make template updates append-only: old versions stay readable and old memos keep their snapshot.
- Resolve concurrent template edits and submissions deterministically by version number.
- Enforce validation in the service layer so no direct API call can bypass it.
- Leave Spaces without a template, and comments, behaving exactly as before.

## Non-goals

- More than one template per Space, or templates outside a Space.
- Multi-select, numeric, date, or other field kinds beyond text and single choice.
- A web UI for editing templates or filling the structured form. The API and generated clients ship
  first; the editor is a follow-up.
- Filtering or aggregating memos by structured-field values.
- Re-validating or migrating existing memos when a template changes.
- Template support in the memo import/export format.

## Proposed design

### Core model

- A **memo template** belongs to exactly one Space. A Space has zero or one template; every edit stores
  a new immutable row carrying a monotonically increasing, gap-free `version` starting at 1.
- A **template field** has a stable `key` unique within the version, a display `title`, a `kind`
  (`TEXT` or `SINGLE_CHOICE`), a `required` flag, and, for `SINGLE_CHOICE`, a non-empty list of
  distinct option values. At most 20 fields; keys match `^[a-z][a-z0-9_]{0,31}$`; titles are capped at
  100 characters, options at 50 characters, and at least one field is required.
- A **structured form** is a memo's filled-in template values: the `version` satisfied plus one value
  per field key. It is stored inside the memo payload as `MemoPayload.structured_form`, so it travels
  with the existing JSON column and survives content edits.
- The stored snapshot also records the template UID, so a memo remains self-describing if the Space's
  template is later replaced or removed.

### Versioning and concurrency

- `CreateMemoTemplate` writes version 1 inside a transaction that fails if a template already exists
  for the Space (`UNIQUE(space_id, uid)` plus a read of the current version).
- `UpdateMemoTemplate` requires `expected_version`. The new row is inserted only
  `WHERE version = expected_version` is still the latest version; `RowsAffected() != 1` returns
  `codes.Aborted`, and the client retries against the returned current version. Two concurrent updates
  therefore cannot both succeed.
- A memo submission names the version it filled in (`structured_form.version`). The server resolves
  that exact version: a stale or unknown version is rejected with `codes.Aborted` before any write, so
  an update racing a submission is decided purely by version, never by timing.
- Template rows are never updated in place or deleted by the version RPCs. Deleting the Space deletes
  its template rows in the same Space-deletion transaction.

### Memo creation and update rules

- Rules live in a new `core/memotemplate` package with no HTTP or SQL vocabulary; the service layer
  maps its errors to gRPC status codes.
- On `CreateMemo`, after Space placement is resolved:
  - No template in the Space: any structured form is rejected (`InvalidArgument`); otherwise creation
    is unchanged.
  - Template present and the memo is a top-level memo: a structured form is mandatory, must name the
    current version, must provide every required field, must not contain unknown keys, and every
    `SINGLE_CHOICE` value must be one of the version's options. The validated values and version are
    written to `MemoPayload.structured_form` in the same mutation as the content.
  - Comments (a memo with `parent`) are never template-validated and cannot carry a structured form.
- On `UpdateMemo`, the new `structured_form` mask path re-validates against the version named inside
  the form; content-only edits leave the stored snapshot untouched.
- The memo converter projects the stored snapshot onto the API `Memo.structured_form` output field.

### Authorization

- Template create, update, and read require an active Space membership; writes require the `ADMIN`
  Space role. The existing `resolveMemberSpace` + `requireSpaceAdministrator` chain is reused, so
  non-members see `NotFound` and non-admin members see `PermissionDenied`.
- Memo validation runs inside `MemoService.CreateMemo`, which every transport (Connect, gRPC-Gateway
  REST, MCP) and comments already funnel through. There is no alternative write endpoint, so the
  checks cannot be bypassed by calling the API directly.
- No route is added to `acl_config.go`; the new RPCs are authenticated by default.

### Data model

New table `space_memo_template`, mirrored in all three drivers' `LATEST.sql` and a `26.12` migration:

- `id` autoincrement primary key, `space_id` (FK to `space`, application-level cleanup), `uid` stable
  across versions, `version` positive integer, `payload` JSON/JSONB/TEXT holding the
  `SpaceMemoTemplatePayload` (title, fields), `created_ts`/`updated_ts` epoch seconds.
- `UNIQUE(space_id, uid)` and `UNIQUE(space_id, version)` make concurrent versions impossible.

### API surface

A new `MemoTemplateService` under `spaces/{space}`:

- `GetMemoTemplate` — current (highest-version) template of a Space; `NotFound` when absent.
- `ListMemoTemplateVersions` — every version, newest first.
- `CreateMemoTemplate` — admin only; creates version 1.
- `UpdateMemoTemplate` — admin only; optimistic `expected_version`; appends the next version.

`Memo` gains an optional `structured_form` field carrying the version and field values on both write
and read. All changes are additive; no existing field changes meaning or number.

## Verification

- Core unit tests: field definition validation (bad key, duplicate key, empty options), form
  validation (missing required field, unknown key, illegal option, stale version), and the
  no-template/comment exemptions.
- Store tests (SQLite locally; same suite runs on MySQL/MariaDB/Postgres in CI): create appends
  versions, update CAS loses the race, version and uniqueness constraints, Space-deletion cleanup.
- Black-box service tests: admin create/update, member and non-member denial, missing-field and
  illegal-option rejections on `CreateMemo`, stale-version `Aborted` under a concurrent template
  update, snapshot immutability after a template update, and unchanged behavior for a Space with no
  template.
- Migration: fresh install records `26.12.1`; the upgrade path applies on all three drivers.
