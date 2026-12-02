package api

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	stderrors "errors"
	"strconv"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/usememos/memos/internal/clientip"
	apipb "github.com/usememos/memos/proto/gen/api"
	"github.com/usememos/memos/store"
)

// userCreateCallerKey names the principal whose CreateUser idempotency
// namespace a request_id belongs to. Authenticated callers are keyed by their
// stable user ID, so every session and personal access token of the same
// account shares one namespace. Unauthenticated callers (first-user setup and
// open signup) are keyed by the resolved client address, the same identity
// the signup rate limiter uses; requests that bypass the IP middleware fall
// back to a single anonymous namespace, where the high-entropy request_id is
// still the discriminator.
func userCreateCallerKey(ctx context.Context, currentUser *store.User) string {
	if currentUser != nil {
		return "user:" + strconv.FormatInt(int64(currentUser.ID), 10)
	}
	if ip := clientip.FromContext(ctx); ip != "" {
		return "ip:" + ip
	}
	return "anonymous"
}

// userCreateRequestFingerprint canonicalizes the request inputs that determine
// the created account and its authorization. The raw password is part of the
// hashed input so a retry that changes the password is a different request;
// only the SHA-256 digest is ever stored. Email is the canonical form the
// handler normalized before persistence, and role is the effective role the
// authorization rules assigned (an unpermitted role in the request is not
// part of the result).
func userCreateRequestFingerprint(request *apipb.CreateUserRequest, normalizedEmail string, effectiveRole store.Role) string {
	payload := struct {
		UserID      string `json:"user_id"`
		Username    string `json:"username"`
		DisplayName string `json:"display_name"`
		Email       string `json:"email"`
		Password    string `json:"password"`
		Role        string `json:"role"`
	}{
		UserID:      request.GetUserId(),
		Username:    request.User.GetUsername(),
		DisplayName: request.User.GetDisplayName(),
		Email:       normalizedEmail,
		Password:    request.User.GetPassword(),
		Role:        effectiveRole.String(),
	}
	raw, err := json.Marshal(payload)
	if err != nil {
		// Every field is a string; marshalling this shape cannot fail.
		panic(err)
	}
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:])
}

// createUserWithPersistence creates the user through the historical plain
// path when the request carries no request_id, preserving the old semantics.
// With a request_id it persists the user and the idempotency ledger together
// and replays the first result for an identical retry. A key reused with a
// different request is rejected with FAILED_PRECONDITION.
func (s *APIService) createUserWithPersistence(
	ctx context.Context,
	request *apipb.CreateUserRequest,
	callerKey string,
	effectiveRole store.Role,
	create *store.User,
	failureContext string,
) (*store.User, error) {
	if request.GetRequestId() == "" {
		user, err := s.Store.CreateUser(ctx, create)
		if err != nil {
			return nil, convertUserWriteError(err, failureContext)
		}
		return user, nil
	}

	fingerprint := userCreateRequestFingerprint(request, create.Email, effectiveRole)
	user, _, err := s.Store.CreateUserIdempotent(ctx, store.UserCreateIdempotencyKey{
		CallerKey:   callerKey,
		RequestID:   request.GetRequestId(),
		Fingerprint: fingerprint,
	}, create)
	if err != nil {
		if stderrors.Is(err, store.ErrUserCreateIdempotencyMismatch) {
			return nil, status.Errorf(codes.FailedPrecondition,
				"request_id %q was already used by this caller with a different create-user request; use a new request_id for a different request",
				request.GetRequestId())
		}
		return nil, convertUserWriteError(err, failureContext)
	}
	return user, nil
}
