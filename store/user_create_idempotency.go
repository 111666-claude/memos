package store

import (
	"context"
	"database/sql"
	stderrors "errors"
	"math/rand/v2"
	"strings"
	"time"

	"github.com/pkg/errors"
)

// ErrUserCreateIdempotencyMismatch reports that a CreateUser request_id was
// reused under the same calling principal with a request whose fingerprint
// differs from the first one. The first result stays the authoritative one.
var ErrUserCreateIdempotencyMismatch = stderrors.New("user create request_id was reused with a different request")

// errUserCreateIdempotencyRace marks a ledger insert that lost a concurrent
// claim on the same (caller_key, request_id). The transaction is retried so
// the winner's committed record is read and replayed.
var errUserCreateIdempotencyRace = stderrors.New("user create idempotency key was claimed by a concurrent request")

// userCreateIdempotencyAttempts bounds how many times the claim transaction
// runs when concurrent same-key transactions collide.
const userCreateIdempotencyAttempts = 6

// UserCreateIdempotencyKey is the persistence identity of one idempotent
// CreateUser sequence. CallerKey names the authenticated principal (or the
// resolved client address for unauthenticated calls); RequestID is the
// client-supplied token; Fingerprint canonicalizes the request body.
type UserCreateIdempotencyKey struct {
	CallerKey   string
	RequestID   string
	Fingerprint string
}

// UserCreateIdempotencyRecord is the durable ledger row for one completed
// idempotent user creation.
type UserCreateIdempotencyRecord struct {
	CallerKey          string
	RequestID          string
	RequestFingerprint string
	UserID             int32
	CreatedTs          int64
}

// isUserCreateIdempotencyUniqueViolation reports whether err is the unique
// constraint on the idempotency ledger's (caller_key, request_id) key. The
// table name must appear in the driver message so a user-table conflict with
// similar text is not mistaken for a ledger race.
func isUserCreateIdempotencyUniqueViolation(err error) bool {
	if err == nil {
		return false
	}
	message := err.Error()
	if !strings.Contains(message, "user_create_idempotency") {
		return false
	}
	for _, marker := range uniqueViolationMarkers {
		if strings.Contains(message, marker) {
			return true
		}
	}
	return false
}

// sleepUserCreateBackoff waits before a raced transaction retry. It returns
// false when ctx is canceled while waiting.
func sleepUserCreateBackoff(ctx context.Context, attempt int) bool {
	backoff := time.Duration(attempt+1)*5*time.Millisecond + rand.N(5*time.Millisecond)
	timer := time.NewTimer(backoff)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-timer.C:
		return true
	}
}

// CreateUserIdempotent creates create and records key in the same
// transaction, so the user and its idempotency ledger row commit together or
// not at all; a server restart can never observe a half-recorded creation.
//
// A repeated call with the same key and fingerprint returns the user the
// first call created with replay=true and creates nothing. Reusing the key
// with a different fingerprint returns ErrUserCreateIdempotencyMismatch.
// Different CallerKey values own independent key namespaces.
//
// userCreateMu serializes this path against CreateUserIfNoUsers so the
// first-user bootstrap keeps its in-process single-admin guarantee even when
// the setup request carries a request_id.
func (s *Store) CreateUserIdempotent(ctx context.Context, key UserCreateIdempotencyKey, create *User) (user *User, replay bool, err error) {
	if key.CallerKey == "" || key.RequestID == "" {
		return nil, false, errors.New("user create idempotency key requires a caller and a request id")
	}
	email, err := normalizeUserEmail(create.Email)
	if err != nil {
		return nil, false, err
	}
	create.Email = email

	s.userCreateMu.Lock()
	defer s.userCreateMu.Unlock()

	for attempt := range userCreateIdempotencyAttempts {
		if err := ctx.Err(); err != nil {
			return nil, false, err
		}

		var (
			createdUser  *User
			replayedUser *User
		)
		txErr := s.runSerializableOnce(ctx, func(tx *sql.Tx) error {
			existing, err := s.driver.GetUserCreateIdempotencyTx(ctx, tx, key.CallerKey, key.RequestID)
			if err != nil {
				return err
			}
			if existing != nil {
				if existing.RequestFingerprint != key.Fingerprint {
					return errors.Wrapf(ErrUserCreateIdempotencyMismatch,
						"request_id %q for caller %q", key.RequestID, key.CallerKey)
				}
				users, err := s.driver.ListUsersTx(ctx, tx, &FindUser{ID: &existing.UserID})
				if err != nil {
					return err
				}
				if len(users) == 0 {
					// The account named by the ledger was deleted after the
					// first result. The key can no longer be replayed, and
					// silently creating a replacement under the same token
					// would break the key's identity guarantee.
					return errors.Errorf("user create idempotency record %s/%s references missing user %d",
						key.CallerKey, key.RequestID, existing.UserID)
				}
				replayedUser = users[0]
				return nil
			}

			newUser, err := s.driver.CreateUserTx(ctx, tx, create)
			if err != nil {
				// Same fingerprint implies the same username and email, so a
				// unique violation here is the concurrent same-key winner's
				// committed user on drivers that do not serialize transactions
				// at begin. Classify it and resolve through the ledger after
				// the transaction rolls back.
				if uniqueErr := classifyUserUniqueViolation(err); uniqueErr != nil {
					return uniqueErr
				}
				return err
			}

			record := &UserCreateIdempotencyRecord{
				CallerKey:          key.CallerKey,
				RequestID:          key.RequestID,
				RequestFingerprint: key.Fingerprint,
				UserID:             newUser.ID,
				CreatedTs:          time.Now().Unix(),
			}
			if err := s.driver.CreateUserCreateIdempotencyTx(ctx, tx, record); err != nil {
				if isUserCreateIdempotencyUniqueViolation(err) {
					return errUserCreateIdempotencyRace
				}
				return err
			}
			createdUser = newUser
			return nil
		})

		if txErr == nil {
			if replayedUser != nil {
				s.userCache.Set(ctx, userCacheKey(replayedUser.ID), replayedUser)
				return replayedUser, true, nil
			}
			s.userCache.Set(ctx, userCacheKey(createdUser.ID), createdUser)
			return createdUser, false, nil
		}

		if stderrors.Is(txErr, ErrUserCreateIdempotencyMismatch) {
			return nil, false, txErr
		}
		if stderrors.Is(txErr, errUserCreateIdempotencyRace) {
			if !sleepUserCreateBackoff(ctx, attempt) {
				return nil, false, ctx.Err()
			}
			continue
		}

		if uniqueErr := classifyUserUniqueViolation(txErr); uniqueErr != nil {
			// Resolve a user-table unique conflict against the durable ledger:
			// a matching record means a concurrent identical request won and
			// its result is replayed; a different fingerprint is a key reuse
			// with a changed request.
			record, getErr := s.driver.GetUserCreateIdempotency(ctx, key.CallerKey, key.RequestID)
			if getErr == nil && record != nil {
				if record.RequestFingerprint != key.Fingerprint {
					return nil, false, errors.Wrapf(ErrUserCreateIdempotencyMismatch,
						"request_id %q for caller %q", key.RequestID, key.CallerKey)
				}
				user, getErr := s.GetUser(ctx, &FindUser{ID: &record.UserID})
				if getErr == nil && user != nil {
					return user, true, nil
				}
			}
			if attempt+1 < userCreateIdempotencyAttempts {
				// No ledger row yet: a concurrent same-key transaction may
				// still be committing. Wait and re-run the settlement so the
				// next attempt reads its record and replays. A conflict with a
				// request outside this key resolves to the same unique error
				// after the attempts are exhausted.
				if !sleepUserCreateBackoff(ctx, attempt) {
					return nil, false, ctx.Err()
				}
				continue
			}
			return nil, false, txErr
		}

		return nil, false, txErr
	}

	return nil, false, errors.Wrapf(errUserCreateIdempotencyRace,
		"failed to settle user create request_id %q for caller %q after %d attempts",
		key.RequestID, key.CallerKey, userCreateIdempotencyAttempts)
}
