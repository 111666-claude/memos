import { create } from "@bufbuild/protobuf";
import { Code, ConnectError } from "@connectrpc/connect";
import { act, renderHook } from "@testing-library/react";
import { afterEach, describe, expect, it, vi } from "vitest";
import { useImageTextExtraction } from "@/components/MemoEditor/edit/hooks/useImageTextExtraction";
import { imageExtractionService } from "@/components/MemoEditor/edit/services";
import { showErrorToast, toast } from "@/lib/toast";
import { AttachmentSchema } from "@/types/proto/api/attachment_service_pb";
import { ImageTextExtractionSchema, MemoSchema, TextBlockSchema } from "@/types/proto/api/memo_service_pb";

const { setQueryData, invalidateQueries } = vi.hoisted(() => ({ setQueryData: vi.fn(), invalidateQueries: vi.fn() }));
vi.mock("@tanstack/react-query", () => ({ useQueryClient: () => ({ setQueryData, invalidateQueries }) }));
vi.mock("@/lib/toast", () => ({ toast: { add: vi.fn(), close: vi.fn() }, showErrorToast: vi.fn() }));
vi.mock("@/hooks/useMemoQueries", () => ({
  memoKeys: { detail: (name: string) => ["memo", "detail", name], lists: () => ["memo", "list"] },
}));

const image = create(AttachmentSchema, { name: "attachments/board", filename: "board.png", type: "image/png" });
const memo = create(MemoSchema, { name: "memos/meeting", content: "board" });
const extraction = create(ImageTextExtractionSchema, { blocks: [create(TextBlockSchema, { text: "ship Q3" })] });

afterEach(() => {
  vi.restoreAllMocks();
  vi.clearAllMocks();
});

describe("useImageTextExtraction", () => {
  it("previews a ready extraction and only writes on confirm", async () => {
    const previewSpy = vi.spyOn(imageExtractionService, "preview").mockResolvedValue({ fingerprint: "sha256:abc", extraction });
    const confirmSpy = vi.spyOn(imageExtractionService, "confirm").mockResolvedValue({ ...memo, imageTextExtraction: undefined });
    const { result } = renderHook(() => useImageTextExtraction(memo));

    await act(() => result.current.preview(image));
    expect(previewSpy).toHaveBeenCalledWith(image, expect.any(AbortSignal));
    expect(result.current.state.status).toBe("ready");
    expect(result.current.activeAttachment?.name).toBe(image.name);
    expect(confirmSpy).not.toHaveBeenCalled();

    await act(() => result.current.confirm());
    expect(confirmSpy).toHaveBeenCalledWith("memos/meeting", "attachments/board", "sha256:abc", extraction);
    expect(toast.add).toHaveBeenCalledWith(expect.objectContaining({ type: "success" }));
    expect(setQueryData).toHaveBeenCalledWith(["memo", "detail", "memos/meeting"], expect.anything());
    expect(invalidateQueries).toHaveBeenCalledWith({ queryKey: ["memo", "list"] });
    expect(result.current.state.status).toBe("idle");
  });

  it("marks an empty preview as empty and offers no confirm", async () => {
    vi.spyOn(imageExtractionService, "preview").mockResolvedValue({
      fingerprint: "sha256:empty",
      extraction: create(ImageTextExtractionSchema, {}),
    });
    const confirmSpy = vi.spyOn(imageExtractionService, "confirm");
    const { result } = renderHook(() => useImageTextExtraction(memo));
    await act(() => result.current.preview(image));
    expect(result.current.state.status).toBe("empty");
    await act(() => result.current.confirm());
    expect(confirmSpy).not.toHaveBeenCalled();
  });

  it("keeps the error message from the server and refuses concurrent previews", async () => {
    const pending = Promise.withResolvers<Awaited<ReturnType<typeof imageExtractionService.preview>>>();
    const previewSpy = vi.spyOn(imageExtractionService, "preview").mockReturnValue(pending.promise);
    const { result } = renderHook(() => useImageTextExtraction(memo));
    let completion: Promise<void>;
    act(() => {
      completion = result.current.preview(image);
    });
    await act(() => result.current.preview(image));
    expect(previewSpy).toHaveBeenCalledTimes(1);

    await act(async () => {
      pending.reject(new ConnectError("stale attachment", Code.FailedPrecondition));
      await completion;
    });
    expect(result.current.state).toMatchObject({ status: "error", message: "stale attachment" });
  });

  it("falls back to a translated message for a network error", async () => {
    vi.spyOn(imageExtractionService, "preview").mockRejectedValue(new TypeError("Failed to fetch"));
    const { result } = renderHook(() => useImageTextExtraction(memo));
    await act(() => result.current.preview(image));
    expect(showErrorToast).not.toHaveBeenCalled();
    expect(result.current.state.status).toBe("error");
  });

  it("surfaces a confirm failure as a toast without closing the dialog", async () => {
    vi.spyOn(imageExtractionService, "preview").mockResolvedValue({ fingerprint: "sha256:abc", extraction });
    vi.spyOn(imageExtractionService, "confirm").mockRejectedValue(new ConnectError("memo changed", Code.FailedPrecondition));
    const { result } = renderHook(() => useImageTextExtraction(memo));
    await act(() => result.current.preview(image));
    await act(() => result.current.confirm());
    expect(showErrorToast).toHaveBeenCalledWith("memo changed");
    expect(result.current.state.status).toBe("ready");
  });
});
