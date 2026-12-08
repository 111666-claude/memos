import { create } from "@bufbuild/protobuf";
import { aiServiceClient } from "@/connect";
import {
  ConfirmImageTextExtractionRequestSchema,
  PreviewImageTextExtractionRequestSchema,
  type PreviewImageTextExtractionResponse,
} from "@/types/proto/api/ai_service_pb";
import type { Attachment } from "@/types/proto/api/attachment_service_pb";
import { type ImageTextExtraction, ImageTextExtractionSchema, type Memo } from "@/types/proto/api/memo_service_pb";

export interface ImageExtractionPreview {
  fingerprint: string;
  extraction: ImageTextExtraction;
}

// Mirrors maxExtractionImageSizeBytes in server/api/ai_service_image_extraction.go,
// so an oversized attachment is rejected before it is downloaded.
const MAX_IMAGE_SIZE = 20 * 1024 * 1024;

const checkImageSize = (size: bigint | number) => {
  if (Number(size) > MAX_IMAGE_SIZE) {
    throw new Error("image is too large; maximum size is 20 MiB");
  }
};

/**
 * imageExtractionService talks to the two AI extraction RPCs. The preview only
 * reads a stored attachment and asks the vision model; nothing is written until
 * the caller confirms the result, and the server re-checks the attachment
 * fingerprint at confirm time.
 */
export const imageExtractionService = {
  async preview(attachment: Attachment, signal?: AbortSignal): Promise<ImageExtractionPreview> {
    checkImageSize(attachment.size);
    signal?.throwIfAborted();
    const response: PreviewImageTextExtractionResponse = await aiServiceClient.previewImageTextExtraction(
      create(PreviewImageTextExtractionRequestSchema, { attachment: attachment.name }),
      { signal },
    );
    return {
      fingerprint: response.contentFingerprint,
      extraction: response.extraction ?? create(ImageTextExtractionSchema, {}),
    };
  },

  async confirm(
    memoName: string,
    attachmentName: string,
    fingerprint: string,
    extraction: ImageTextExtraction,
    signal?: AbortSignal,
  ): Promise<Memo> {
    const response = await aiServiceClient.confirmImageTextExtraction(
      create(ConfirmImageTextExtractionRequestSchema, {
        memo: memoName,
        attachment: attachmentName,
        contentFingerprint: fingerprint,
        extraction,
      }),
      { signal },
    );
    if (!response.memo) {
      throw new Error("confirm image text extraction returned no memo");
    }
    return response.memo;
  },
};
