package api

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"strings"

	"github.com/pkg/errors"

	"github.com/usememos/memos/store"
)

// Memo list page tokens have two generations. Legacy tokens are the
// base64-encoded apipb.PageToken carrying a numeric OFFSET; they stay accepted
// for non-default orderings and for tokens issued before stable cursors
// existed. Stable cursor tokens use the signed, context-bound format below so
// the offset race (new rows shifting pages, deleted rows repeating items) is
// replaced by a value-position seek and a token that cannot be tampered with or
// reused outside the request context it was issued for.
const (
	// memoCursorTokenPrefix tags the stable cursor format. The '.' separator is
	// outside the legacy base64 alphabet, so the two generations are unambiguous.
	memoCursorTokenPrefix = "memoc1"
	// memoCursorTokenPurpose domain-separates the HMAC key usage.
	memoCursorTokenPurpose = "memos.list-memos.cursor.v1"
	// memoCursorTokenVersion is the only payload version this build issues/accepts.
	memoCursorTokenVersion = 1
)

// memoCursorPayload is the authenticated content of a stable memo list cursor.
type memoCursorPayload struct {
	Version   int               `json:"v"`
	Limit     int32             `json:"limit"`
	CreatedTs int64             `json:"created_ts"`
	MemoID    int32             `json:"memo_id"`
	Binding   memoCursorBinding `json:"binding"`
}

// memoCursorBinding pins a cursor to the exact list context it was issued in.
// Every field is recomputed from the current request when the token is
// presented and must match, so a cursor cannot be carried to another filter,
// sort, lifecycle state, or caller scope.
type memoCursorBinding struct {
	// Sort is the canonical effective order specification, e.g.
	// "create_time desc". Only the default created-time-desc order issues
	// cursors.
	Sort string `json:"sort"`
	// Filter is the trimmed CEL filter expression.
	Filter string `json:"filter"`
	// State is the resolved row status ("NORMAL" or "ARCHIVED").
	State string `json:"state"`
	// UserID is the authenticated caller; nil for an anonymous caller.
	UserID *int32 `json:"user_id,omitempty"`
	// AllowPublic and AllowProtected mirror store.MemoAccessScope.
	AllowPublic    bool `json:"allow_public"`
	AllowProtected bool `json:"allow_protected"`
}

// memoCursorBindingFromScope builds the binding for the request being served.
// The scope pointer's UserID is copied so the binding never aliases mutable
// request state.
func memoCursorBindingFromScope(sortCanonical, filterText, rowState string, scope *store.MemoAccessScope) memoCursorBinding {
	binding := memoCursorBinding{
		Sort:   sortCanonical,
		Filter: strings.TrimSpace(filterText),
		State:  rowState,
	}
	if scope != nil {
		binding.AllowPublic = scope.AllowPublic
		binding.AllowProtected = scope.AllowProtected
		if scope.UserID != nil {
			userID := *scope.UserID
			binding.UserID = &userID
		}
	}
	return binding
}

// isMemoCursorToken reports whether token uses the stable cursor format.
func isMemoCursorToken(token string) bool {
	return strings.HasPrefix(token, memoCursorTokenPrefix+".")
}

// issueMemoCursorToken signs a keyset anchor (the last memo of the page just
// returned) together with the request binding and the page size.
func issueMemoCursorToken(secret string, limit int, anchor *store.Memo, binding memoCursorBinding) (string, error) {
	if anchor == nil {
		return "", errors.New("cursor anchor memo is required")
	}
	payload := memoCursorPayload{
		Version:   memoCursorTokenVersion,
		Limit:     int32(limit),
		CreatedTs: anchor.CreatedTs,
		MemoID:    anchor.ID,
		Binding:   binding,
	}
	payloadBytes, err := json.Marshal(payload)
	if err != nil {
		return "", errors.Wrap(err, "failed to encode memo cursor")
	}
	payloadEncoded := base64.RawURLEncoding.EncodeToString(payloadBytes)
	signature := signMemoCursorPayload(secret, payloadEncoded)
	signatureEncoded := base64.RawURLEncoding.EncodeToString(signature)
	return memoCursorTokenPrefix + "." + payloadEncoded + "." + signatureEncoded, nil
}

// verifyMemoCursorToken decodes and authenticates a cursor token and checks
// that its binding matches the current request context. All failures are
// returned as ordinary errors; the handler maps them to InvalidArgument.
func verifyMemoCursorToken(secret, token string, expected memoCursorBinding) (*memoCursorPayload, error) {
	parts := strings.Split(token, ".")
	if len(parts) != 3 || parts[0] != memoCursorTokenPrefix {
		return nil, errors.New("malformed memo cursor token")
	}
	payloadEncoded, signatureEncoded := parts[1], parts[2]

	signature, err := base64.RawURLEncoding.DecodeString(signatureEncoded)
	if err != nil {
		return nil, errors.Wrap(err, "failed to decode cursor signature")
	}
	expectedSignature := signMemoCursorPayload(secret, payloadEncoded)
	if !hmac.Equal(signature, expectedSignature) {
		return nil, errors.New("cursor token signature verification failed")
	}

	payloadBytes, err := base64.RawURLEncoding.DecodeString(payloadEncoded)
	if err != nil {
		return nil, errors.Wrap(err, "failed to decode cursor payload")
	}
	var payload memoCursorPayload
	if err := json.Unmarshal(payloadBytes, &payload); err != nil {
		return nil, errors.Wrap(err, "failed to parse cursor payload")
	}
	if payload.Version != memoCursorTokenVersion {
		return nil, errors.Errorf("unsupported cursor token version %d", payload.Version)
	}
	if payload.Limit <= 0 || payload.CreatedTs <= 0 || payload.MemoID <= 0 {
		return nil, errors.New("cursor token has an invalid pagination anchor")
	}
	if !memoCursorBindingEqual(payload.Binding, expected) {
		return nil, errors.New("cursor token does not match the current filter, ordering, or access context")
	}
	return &payload, nil
}

func signMemoCursorPayload(secret, payloadEncoded string) []byte {
	mac := hmac.New(sha256.New, []byte(secret))
	_, _ = mac.Write([]byte(memoCursorTokenPurpose + "\n" + payloadEncoded))
	return mac.Sum(nil)
}

func memoCursorBindingEqual(left, right memoCursorBinding) bool {
	if left.Sort != right.Sort ||
		left.Filter != right.Filter ||
		left.State != right.State ||
		left.AllowPublic != right.AllowPublic ||
		left.AllowProtected != right.AllowProtected {
		return false
	}
	if (left.UserID == nil) != (right.UserID == nil) {
		return false
	}
	return left.UserID == nil || *left.UserID == *right.UserID
}

// canonicalMemoListOrderBy renders the effective ordering selected in find as a
// stable specification string used in cursor bindings.
func canonicalMemoListOrderBy(find *store.FindMemo) string {
	timeField := "create_time"
	if find.OrderByUpdatedTs {
		timeField = "update_time"
	}
	direction := "desc"
	if find.OrderByTimeAsc {
		direction = "asc"
	}
	timeSpec := timeField + " " + direction
	if find.OrderByPinned {
		return "pinned desc, " + timeSpec
	}
	return timeSpec
}

// memoListUsesStableCreateCursor reports whether the effective ordering is the
// default total order created_ts DESC, id DESC, which has a unique keyset and
// therefore supports stable cursor pagination. Other orderings keep offset
// pagination for compatibility.
func memoListUsesStableCreateCursor(find *store.FindMemo) bool {
	return !find.OrderByPinned && !find.OrderByUpdatedTs && !find.OrderByTimeAsc
}
