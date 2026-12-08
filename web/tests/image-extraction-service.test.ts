import { create } from "@bufbuild/protobuf";
import { afterEach, describe, expect, it, vi } from "vitest";
import { AttachmentSchema } from "@/types/proto/api/attachment_service_pb";
import { ImageTextExtractionSchema, MemoSchema, TextBlockSchema } from "@/types/proto/api/memo_service_pb";

const { previewImageTextExtraction, confirmImageTextExtraction } = vi.hoisted(() => ({
  previewImageTextExtraction: vi.fn(),
  confirmImageTextExtraction: vi.fn(),
}));
vi.mock("@/connect", () => ({ aiServiceClient: { previewImageTextExtraction, confirmImageTextExtraction } }));

import { imageExtractionService } from "@/components/MemoEditor/edit/services/imageExtractionService";

const image = create(AttachmentSchema, { name: "attachments/board", filename: "board.png", type: "image/png", size: 1024n });
const extraction = create(ImageTextExtractionSchema, {
  blocks: [create(TextBlockSchema, { text: "ship Q3", minX: 0.1, minY: 0.2, maxX: 0.8, maxY: 0.3 })],
});

afterEach(() => {
  vi.restoreAllMocks();
  previewImageTextExtraction.mockReset();
  confirmImageTextExtraction.mockReset();
});

describe("imageExtractionService.preview", () => {
  it("requests a preview by attachment name and returns the fingerprint with the extraction", async () => {
    previewImageTextExtraction.mockResolvedValue({
      attachment: image.name,
      contentFingerprint: "sha256:abc",
      extraction,
    });
    const controller = new AbortController();

    const preview = await imageExtractionService.preview(image, controller.signal);

    expect(preview.fingerprint).toBe("sha256:abc");
    expect(preview.extraction.blocks).toHaveLength(1);
    expect(previewImageTextExtraction).toHaveBeenCalledWith(expect.objectContaining({ attachment: "attachments/board" }), {
      signal: controller.signal,
    });
  });

  it("rejects an image larger than 20 MiB before any RPC", async () => {
    await expect(
      imageExtractionService.preview(create(AttachmentSchema, { ...image, size: BigInt(20 * 1024 * 1024 + 1) })),
    ).rejects.toThrow("20 MiB");
    expect(previewImageTextExtraction).not.toHaveBeenCalled();
  });

  it("normalizes an empty extraction reply instead of returning undefined", async () => {
    previewImageTextExtraction.mockResolvedValue({ attachment: image.name, contentFingerprint: "sha256:empty", extraction: undefined });
    const preview = await imageExtractionService.preview(image);
    expect(preview.extraction.blocks).toEqual([]);
  });

  it("does not call the provider after the request was aborted", async () => {
    const controller = new AbortController();
    controller.abort();
    await expect(imageExtractionService.preview(image, controller.signal)).rejects.toThrow();
    expect(previewImageTextExtraction).not.toHaveBeenCalled();
  });
});

describe("imageExtractionService.confirm", () => {
  it("sends the memo, attachment, fingerprint and preview to the confirm RPC", async () => {
    const memo = create(MemoSchema, { name: "memos/meeting", content: "board" });
    confirmImageTextExtraction.mockResolvedValue({ memo });

    await expect(imageExtractionService.confirm("memos/meeting", "attachments/board", "sha256:abc", extraction)).resolves.toBe(memo);
    expect(confirmImageTextExtraction).toHaveBeenCalledWith(
      expect.objectContaining({
        memo: "memos/meeting",
        attachment: "attachments/board",
        contentFingerprint: "sha256:abc",
        extraction,
      }),
      { signal: undefined },
    );
  });
});
