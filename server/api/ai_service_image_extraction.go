package api

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"io"
	"mime"
	"slices"
	"strings"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/usememos/memos/core/access"
	"github.com/usememos/memos/internal/ratelimit"
	apipb "github.com/usememos/memos/proto/gen/api"
	storepb "github.com/usememos/memos/proto/gen/store"
	"github.com/usememos/memos/provider/ai"
	"github.com/usememos/memos/store"
)

const (
	// maxExtractionImageSizeBytes bounds the bytes of an image sent to a vision
	// model. The bound is enforced while reading the stored attachment, so an
	// oversized attachment never lands fully in memory for extraction.
	maxExtractionImageSizeBytes = 20 * MebiByte
	// maxExtractionBlocksPerRequest mirrors the provider-side block cap and is
	// re-checked on confirm, since the preview travels through the client.
	maxExtractionBlocksPerRequest = 200
)

// extractableImageTypes is the closed set of MIME types the vision models are
// asked to read. HEIC is excluded because the vision endpoints generally only
// accept JPEG, PNG, WebP and GIF.
var extractableImageTypes = map[string]bool{
	"image/jpeg": true,
	"image/jpg":  true,
	"image/png":  true,
	"image/webp": true,
	"image/gif":  true,
}

// attachmentContentFingerprint is the normalized identity of the bytes the
// model saw. A confirm whose fingerprint differs is refused, so replacing the
// attachment between preview and confirm can never persist stale text.
func attachmentContentFingerprint(content []byte) string {
	sum := sha256.Sum256(content)
	return "sha256:" + hex.EncodeToString(sum[:])
}

// PreviewImageTextExtraction reads a stored image attachment the caller may
// access and asks the configured vision model for structured text and
// positions. It writes nothing.
func (s *APIService) PreviewImageTextExtraction(ctx context.Context, request *apipb.PreviewImageTextExtractionRequest) (*apipb.PreviewImageTextExtractionResponse, error) {
	user, err := s.fetchCurrentUser(ctx)
	if err != nil {
		return nil, status.Errorf(codes.Internal, "failed to get current user: %v", err)
	}
	if user == nil {
		return nil, status.Errorf(codes.Unauthenticated, "user not authenticated")
	}

	attachmentUID, err := ExtractAttachmentUIDFromName(request.GetAttachment())
	if err != nil {
		return nil, status.Errorf(codes.InvalidArgument, "invalid attachment name: %v", err)
	}
	attachment, err := s.Store.GetAttachment(ctx, &store.FindAttachment{UID: &attachmentUID})
	if err != nil {
		return nil, status.Errorf(codes.Internal, "failed to get attachment: %v", err)
	}
	if attachment == nil {
		return nil, status.Errorf(codes.NotFound, "attachment not found")
	}
	// Access follows the linked memo's visibility, and for an unbound upload the
	// creator only. This is the same check the file route applies, so a caller
	// can only extract from an image they could already view.
	if err := s.checkAttachmentAccess(ctx, attachment); err != nil {
		return nil, err
	}
	if !isExtractableImage(attachment) {
		return nil, status.Errorf(codes.InvalidArgument, "attachment %q is not a supported image", attachmentUID)
	}

	setting, err := s.Store.GetInstanceAISetting(ctx)
	if err != nil {
		return nil, status.Errorf(codes.Internal, "failed to get AI setting: %v", err)
	}
	configured := setting.GetImageExtraction()
	if configured.GetProviderId() == "" || configured.GetModel() == "" {
		return nil, status.Errorf(codes.FailedPrecondition, "image text extraction is not configured")
	}
	provider, err := s.resolveAIProvider(setting, configured.GetProviderId())
	if err != nil {
		return nil, err
	}
	spec, _ := ai.LookupSpec(provider.Type)
	if !spec.Supports(ai.CapabilityImageExtraction) {
		return nil, status.Errorf(codes.FailedPrecondition, "provider type %q cannot extract image text", provider.Type)
	}

	// Charged last, so a request rejected before reaching the provider spends no budget.
	if err := s.throttleAndCharge(ratelimit.ScopeImageExtractionUser, userKey(user.ID), 1); err != nil {
		return nil, err
	}

	content, err := s.readBoundedAttachmentContent(ctx, attachment)
	if err != nil {
		return nil, err
	}
	fingerprint := attachmentContentFingerprint(content)

	blocks, err := ai.ExtractImageText(ctx, provider, configured.GetModel(), attachment.Type, content)
	if err != nil {
		if ctx.Err() != nil {
			return nil, status.FromContextError(ctx.Err()).Err()
		}
		failure := ai.ClassifyFailure(err)
		logAIFailure("image_text_extraction", provider, configured.GetModel(), failure)
		return nil, newAIFailureError("failed to extract image text: ", provider, failure)
	}

	return &apipb.PreviewImageTextExtractionResponse{
		Attachment:         AttachmentNamePrefix + attachmentUID,
		ContentFingerprint: fingerprint,
		Extraction:         &apipb.ImageTextExtraction{Blocks: convertProviderBlocksToAPI(blocks)},
	}, nil
}

// ConfirmImageTextExtraction writes a previewed extraction into the memo's
// independent extraction layer. It never modifies the memo content: the
// conditional store update only changes one payload key and only while the
// content still equals the snapshot the caller confirmed.
func (s *APIService) ConfirmImageTextExtraction(ctx context.Context, request *apipb.ConfirmImageTextExtractionRequest) (*apipb.ConfirmImageTextExtractionResponse, error) {
	user, err := s.fetchCurrentUser(ctx)
	if err != nil {
		return nil, status.Errorf(codes.Internal, "failed to get current user: %v", err)
	}
	if user == nil {
		return nil, status.Errorf(codes.Unauthenticated, "user not authenticated")
	}

	memoUID, err := ExtractMemoUIDFromName(request.GetMemo())
	if err != nil {
		return nil, status.Errorf(codes.InvalidArgument, "invalid memo name: %v", err)
	}
	attachmentUID, err := ExtractAttachmentUIDFromName(request.GetAttachment())
	if err != nil {
		return nil, status.Errorf(codes.InvalidArgument, "invalid attachment name: %v", err)
	}
	if strings.TrimSpace(request.GetContentFingerprint()) == "" {
		return nil, status.Errorf(codes.InvalidArgument, "content_fingerprint is required")
	}
	blocks, err := validateConfirmedBlocks(request.GetExtraction())
	if err != nil {
		return nil, err
	}

	memo, err := s.Store.GetMemo(ctx, &store.FindMemo{UID: &memoUID})
	if err != nil {
		return nil, status.Errorf(codes.Internal, "failed to get memo: %v", err)
	}
	if memo == nil {
		return nil, status.Errorf(codes.NotFound, "memo not found")
	}
	if !access.CanManageMemo(user, memo) {
		return nil, status.Errorf(codes.PermissionDenied, "permission denied")
	}

	attachment, err := s.Store.GetAttachment(ctx, &store.FindAttachment{UID: &attachmentUID})
	if err != nil {
		return nil, status.Errorf(codes.Internal, "failed to get attachment: %v", err)
	}
	if attachment == nil {
		// A concurrent delete removes both the row and the storage object; the
		// preview can no longer be confirmed, and the memo content stays untouched.
		return nil, status.Errorf(codes.NotFound, "attachment not found")
	}
	if attachment.MemoID == nil || *attachment.MemoID != memo.ID {
		return nil, status.Errorf(codes.FailedPrecondition, "attachment %q is not bound to memo %q", attachmentUID, memoUID)
	}
	if !isExtractableImage(attachment) {
		return nil, status.Errorf(codes.InvalidArgument, "attachment %q is not a supported image", attachmentUID)
	}

	// Re-read the current bytes. The fingerprint guard covers replacement: the
	// attachment's identity stays the same while its object changes, so only a
	// byte comparison can detect that the preview is stale.
	content, err := s.readBoundedAttachmentContent(ctx, attachment)
	if err != nil {
		return nil, err
	}
	if attachmentContentFingerprint(content) != request.GetContentFingerprint() {
		return nil, status.Errorf(codes.FailedPrecondition, "attachment changed since the preview; preview again to confirm its current text")
	}

	confirmedSec := time.Now().Unix()
	entry := &storepb.MemoPayload_AttachmentExtraction{
		AttachmentUid:      attachmentUID,
		ConfirmedTs:        confirmedSec,
		ContentFingerprint: request.GetContentFingerprint(),
		Blocks:             convertTextBlocksToStore(blocks),
		SearchText:         joinBlockSearchText(blocks),
	}
	layer := mergeConfirmedExtraction(memo.Payload.GetImageTextExtraction(), entry)

	matched, err := s.Store.SetMemoImageTextExtraction(ctx, &store.ImageExtractionUpdate{
		ID:              memo.ID,
		ExpectedContent: memo.Content,
		Extraction:      layer,
	})
	if err != nil {
		return nil, mapMemoWriteError(err, "failed to save image text extraction")
	}
	if !matched {
		// The memo content changed, or the memo was deleted, between the read and
		// the guarded write. Neither the content nor an older layer is overwritten.
		return nil, status.Errorf(codes.FailedPrecondition, "memo changed or no longer exists; retry the confirmation")
	}

	updated, _, memoMessage, err := s.buildUpdatedMemoState(ctx, memo.ID)
	if err != nil {
		return nil, status.Errorf(codes.Internal, "failed to reload memo: %v", err)
	}
	if updated == nil {
		return nil, status.Errorf(codes.NotFound, "memo not found")
	}
	s.dispatchMemoUpdatedSideEffects(ctx, memoMessage)

	return &apipb.ConfirmImageTextExtractionResponse{Memo: memoMessage}, nil
}

// isExtractableImage reports whether the attachment's declared and sniffed
// type is among the vision input types. The declared type is normalized on
// upload, so the check stays a simple allowlist.
func isExtractableImage(attachment *store.Attachment) bool {
	if attachment == nil || !strings.HasPrefix(attachment.Type, "image/") {
		return false
	}
	mediaType, _, err := mime.ParseMediaType(strings.TrimSpace(attachment.Type))
	if err != nil {
		return false
	}
	return extractableImageTypes[strings.ToLower(mediaType)]
}

// readBoundedAttachmentContent reads a stored attachment while capping the
// bytes held in memory. A reader that exceeds the bound is refused rather than
// truncated, since a truncated image would fail at the model anyway and the
// error is clearer before the provider call.
func (s *APIService) readBoundedAttachmentContent(ctx context.Context, attachment *store.Attachment) ([]byte, error) {
	if attachment.Size > maxExtractionImageSizeBytes {
		return nil, status.Errorf(codes.InvalidArgument, "image is too large; maximum size is %d MiB", maxExtractionImageSizeBytes/MebiByte)
	}
	reader, err := s.openAttachmentContent(ctx, attachment)
	if err != nil {
		if ctx.Err() != nil {
			return nil, status.FromContextError(ctx.Err()).Err()
		}
		return nil, status.Errorf(codes.Internal, "failed to open attachment content: %v", err)
	}
	defer reader.Close()
	// Read one byte past the bound so an attachment whose stored size lies can
	// still be detected on read.
	content, err := io.ReadAll(io.LimitReader(reader, maxExtractionImageSizeBytes+1))
	if err != nil {
		if ctx.Err() != nil {
			return nil, status.FromContextError(ctx.Err()).Err()
		}
		return nil, status.Errorf(codes.Internal, "failed to read attachment content: %v", err)
	}
	if len(content) > maxExtractionImageSizeBytes {
		return nil, status.Errorf(codes.InvalidArgument, "image is too large; maximum size is %d MiB", maxExtractionImageSizeBytes/MebiByte)
	}
	return content, nil
}

func convertProviderBlocksToAPI(blocks []ai.ExtractionBlock) []*apipb.TextBlock {
	result := make([]*apipb.TextBlock, 0, len(blocks))
	for _, block := range blocks {
		result = append(result, &apipb.TextBlock{
			Text: block.Text,
			MinX: block.MinX,
			MinY: block.MinY,
			MaxX: block.MaxX,
			MaxY: block.MaxY,
		})
	}
	return result
}

// validateConfirmedBlocks re-validates the preview the client sends back, since
// it is untrusted input and the server is the last line before the payload.
func validateConfirmedBlocks(extraction *apipb.ImageTextExtraction) ([]*apipb.TextBlock, error) {
	if extraction == nil {
		return nil, status.Errorf(codes.InvalidArgument, "extraction is required")
	}
	if len(extraction.Blocks) == 0 {
		// An empty extraction is a valid preview answer ("no text found") but
		// there is nothing to confirm; refusing it keeps the layer meaningful.
		return nil, status.Errorf(codes.InvalidArgument, "extraction has no text blocks to confirm")
	}
	if len(extraction.Blocks) > maxExtractionBlocksPerRequest {
		return nil, status.Errorf(codes.InvalidArgument, "at most %d text blocks can be confirmed", maxExtractionBlocksPerRequest)
	}
	blocks := make([]*apipb.TextBlock, 0, len(extraction.Blocks))
	for _, block := range extraction.Blocks {
		if block == nil {
			return nil, status.Errorf(codes.InvalidArgument, "text block is required")
		}
		text := strings.TrimSpace(block.GetText())
		if text == "" {
			return nil, status.Errorf(codes.InvalidArgument, "text block text must not be empty")
		}
		coords := [4]float64{block.GetMinX(), block.GetMinY(), block.GetMaxX(), block.GetMaxY()}
		unplaced := true
		for _, value := range coords {
			if value != 0 {
				unplaced = false
			}
		}
		if !unplaced {
			for index, value := range coords {
				if value < 0 || value > 1 {
					return nil, status.Errorf(codes.InvalidArgument, "text block coordinate %d must be between 0 and 1", index)
				}
			}
			if block.GetMaxX() < block.GetMinX() || block.GetMaxY() < block.GetMinY() {
				return nil, status.Errorf(codes.InvalidArgument, "text block minimum corner must precede its maximum")
			}
		}
		blocks = append(blocks, &apipb.TextBlock{
			Text: text,
			MinX: block.GetMinX(),
			MinY: block.GetMinY(),
			MaxX: block.GetMaxX(),
			MaxY: block.GetMaxY(),
		})
	}
	return blocks, nil
}

// joinBlockSearchText builds the per-attachment search text the CEL filter
// reads. The newline keeps adjacent blocks from fusing into one word.
func joinBlockSearchText(blocks []*apipb.TextBlock) string {
	parts := make([]string, 0, len(blocks))
	for _, block := range blocks {
		parts = append(parts, block.GetText())
	}
	return strings.Join(parts, "\n")
}

// mergeConfirmedExtraction replaces the entry of one attachment while keeping
// the entries of every other confirmed attachment, and recomputes the memo-wide
// search text at its single filter path.
func mergeConfirmedExtraction(existing *storepb.MemoPayload_ImageTextExtraction, entry *storepb.MemoPayload_AttachmentExtraction) *storepb.MemoPayload_ImageTextExtraction {
	layer := &storepb.MemoPayload_ImageTextExtraction{}
	if existing != nil {
		for _, old := range existing.GetAttachments() {
			if old != nil && old.GetAttachmentUid() != entry.GetAttachmentUid() {
				layer.Attachments = append(layer.Attachments, old)
			}
		}
	}
	layer.Attachments = append(layer.Attachments, entry)
	slices.SortFunc(layer.Attachments, func(a, b *storepb.MemoPayload_AttachmentExtraction) int {
		return strings.Compare(a.GetAttachmentUid(), b.GetAttachmentUid())
	})
	searchParts := make([]string, 0, len(layer.Attachments))
	for _, stored := range layer.Attachments {
		if text := strings.TrimSpace(stored.GetSearchText()); text != "" {
			searchParts = append(searchParts, text)
		}
	}
	layer.SearchText = strings.Join(searchParts, "\n")
	return layer
}
