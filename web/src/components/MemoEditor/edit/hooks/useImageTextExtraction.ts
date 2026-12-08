import { ConnectError } from "@connectrpc/connect";
import { useQueryClient } from "@tanstack/react-query";
import { useCallback, useEffect, useMemo, useRef, useState } from "react";
import { memoKeys } from "@/hooks/useMemoQueries";
import { showErrorToast, toast } from "@/lib/toast";
import type { Attachment } from "@/types/proto/api/attachment_service_pb";
import type { Memo } from "@/types/proto/api/memo_service_pb";
import { useTranslate } from "@/utils/i18n";
import { type ImageExtractionPreview, imageExtractionService } from "../services";

export type ExtractionPreviewState =
  | { status: "idle" }
  | { status: "loading" }
  | { status: "ready"; preview: ImageExtractionPreview }
  | { status: "empty"; preview: ImageExtractionPreview }
  | { status: "error"; message: string };

/**
 * useImageTextExtraction runs the preview/confirm flow for one image attachment.
 * The preview is never written: only an explicit confirm calls the server, which
 * re-validates the attachment fingerprint so a replaced or deleted image can
 * never persist stale text.
 */
export const useImageTextExtraction = (memo: Memo | undefined) => {
  const t = useTranslate();
  const queryClient = useQueryClient();
  const [activeAttachment, setActiveAttachment] = useState<Attachment>();
  const [state, setState] = useState<ExtractionPreviewState>({ status: "idle" });
  const [confirming, setConfirming] = useState(false);
  const request = useRef<AbortController | undefined>(undefined);

  useEffect(
    () => () => {
      request.current?.abort();
    },
    [],
  );

  const close = useCallback(() => {
    if (request.current) return;
    setActiveAttachment(undefined);
    setState({ status: "idle" });
  }, []);

  const preview = useCallback(
    async (attachment: Attachment) => {
      if (request.current) return;
      const controller = new AbortController();
      request.current = controller;
      setActiveAttachment(attachment);
      setState({ status: "loading" });
      try {
        const result = await imageExtractionService.preview(attachment, controller.signal);
        if (controller.signal.aborted) return;
        setState(result.extraction.blocks.length === 0 ? { status: "empty", preview: result } : { status: "ready", preview: result });
      } catch (error) {
        if (!controller.signal.aborted) {
          setState({
            status: "error",
            message: (error instanceof ConnectError && error.rawMessage) || t("editor.image-extraction.preview-error"),
          });
        }
      } finally {
        request.current = undefined;
      }
    },
    [t],
  );

  const confirm = useCallback(async () => {
    if (!memo || !activeAttachment || state.status !== "ready") return;
    setConfirming(true);
    try {
      const updated = await imageExtractionService.confirm(
        memo.name,
        activeAttachment.name,
        state.preview.fingerprint,
        state.preview.extraction,
      );
      // The confirm response is the new memo truth; write the detail cache and
      // drop lists so searches against the extraction layer refetch.
      queryClient.setQueryData(memoKeys.detail(updated.name), updated);
      void queryClient.invalidateQueries({ queryKey: memoKeys.lists() });
      toast.add({ title: t("editor.image-extraction.confirm-success"), type: "success" });
      setActiveAttachment(undefined);
      setState({ status: "idle" });
    } catch (error) {
      showErrorToast((error instanceof ConnectError && error.rawMessage) || t("editor.image-extraction.confirm-error"));
    } finally {
      setConfirming(false);
    }
  }, [activeAttachment, memo, queryClient, state, t]);

  const extractionFor = useCallback(
    (attachmentName: string) => memo?.imageTextExtraction?.attachments.find((entry) => entry.attachment === attachmentName),
    [memo],
  );

  return useMemo(
    () => ({
      activeAttachment,
      state,
      confirming,
      preview,
      confirm,
      close,
      extractionFor,
    }),
    [activeAttachment, state, confirming, preview, confirm, close, extractionFor],
  );
};
