package memoqa

import (
	"context"
	"fmt"
	"strconv"
)

// AccessVerifier re-checks whether the viewer may still read a memo at
// citation time. Returning false fails the citation closed as access_revoked.
// A nil verifier trusts the authorized selection, whose fragments were built
// from permission-filtered memos.
type AccessVerifier func(ctx context.Context, memoID int32) bool

// IndexResolver resolves markers against the selected, budget-packed
// fragments. It is the reference resolver used by core tests and by callers
// that already hold an authorized fragment set; the server wires a
// store-backed resolver for live access re-checks.
type IndexResolver struct {
	fragments []Fragment
	verify    AccessVerifier
}

// NewIndexResolver builds a resolver over the offered fragments.
func NewIndexResolver(fragments []Fragment, verify AccessVerifier) *IndexResolver {
	return &IndexResolver{fragments: fragments, verify: verify}
}

// ResolveOrdinal implements CitationResolver for [n] markers.
func (r *IndexResolver) ResolveOrdinal(ctx context.Context, label int) (Citation, *Rejection) {
	if label < 1 || label > len(r.fragments) {
		return Citation{}, &Rejection{
			Ref:    strconv.Itoa(label),
			Reason: ReasonUnknownRef,
			Detail: "marker does not correspond to an offered fragment",
		}
	}
	f := r.fragments[label-1]
	if r.verify != nil && !r.verify(ctx, f.MemoID) {
		return Citation{}, &Rejection{
			Ref:    strconv.Itoa(label),
			Reason: ReasonAccessRevoked,
			Detail: "the referenced memo is no longer readable by the caller",
		}
	}
	return Citation{
		Ref:     strconv.Itoa(label),
		MemoID:  f.MemoID,
		MemoUID: f.MemoUID,
		Start:   f.Start,
		End:     f.End,
		Quote:   f.Text,
	}, nil
}

// ResolveRange implements CitationResolver for explicit position markers.
func (r *IndexResolver) ResolveRange(ctx context.Context, memoID int32, start, end int) (Citation, *Rejection) {
	for _, f := range r.fragments {
		if f.MemoID != memoID {
			continue
		}
		if start < f.Start || end > f.End || end <= start {
			continue
		}
		if r.verify != nil && !r.verify(ctx, memoID) {
			return Citation{}, &Rejection{
				Ref:    fmt.Sprintf("memo:%d:%d-%d", memoID, start, end),
				Reason: ReasonAccessRevoked,
				Detail: "the referenced memo is no longer readable by the caller",
			}
		}
		relativeStart := start - f.Start
		relativeEnd := end - f.Start
		return Citation{
			Ref:     fmt.Sprintf("memo:%d:%d-%d", memoID, start, end),
			MemoID:  f.MemoID,
			MemoUID: f.MemoUID,
			Start:   start,
			End:     end,
			Quote:   RuneSlice(f.Text, relativeStart, relativeEnd),
		}, nil
	}
	return Citation{}, &Rejection{
		Ref:    fmt.Sprintf("memo:%d:%d-%d", memoID, start, end),
		Reason: ReasonUnknownRef,
		Detail: "position range is not part of an authorized offered fragment",
	}
}
