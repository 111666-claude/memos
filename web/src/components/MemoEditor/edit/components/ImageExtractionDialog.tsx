import { Button, Dialog, Spinner } from "@usememos/ui";
import { CircleAlertIcon, ScanTextIcon } from "lucide-react";
import { useTranslate } from "@/utils/i18n";
import type { ExtractionPreviewState } from "../hooks/useImageTextExtraction";

interface Props {
  state: ExtractionPreviewState;
  confirming: boolean;
  filename: string;
  onConfirm: () => void;
  onRetry: () => void;
  onClose: () => void;
}

/**
 * ImageExtractionDialog shows the model's structured preview before anything is
 * written. The confirm button is only offered for a non-empty ready preview:
 * an empty result or a failed call can be retried, never force-confirmed.
 */
const ImageExtractionDialog = ({ state, confirming, filename, onConfirm, onRetry, onClose }: Props) => {
  const t = useTranslate();
  const open = state.status !== "idle";

  return (
    <Dialog.Root
      open={open}
      onOpenChange={(nextOpen) => {
        if (!nextOpen && !confirming) onClose();
      }}
    >
      <Dialog.Popup closeLabel={t("common.close")} style={{ "--mu-dialog-width": "40rem" } as React.CSSProperties}>
        <Dialog.Title>{t("editor.image-extraction.title")}</Dialog.Title>
        <Dialog.Description>{t("editor.image-extraction.description", { name: filename })}</Dialog.Description>

        {state.status === "loading" && (
          <div className="flex items-center gap-2 py-6 mu-body text-mu-text-secondary">
            <Spinner label={t("editor.image-extraction.loading")} />
            <span>{t("editor.image-extraction.loading")}</span>
          </div>
        )}

        {state.status === "error" && (
          <div className="flex flex-col gap-3 py-4">
            <p className="flex items-start gap-2 mu-body text-mu-danger">
              <CircleAlertIcon className="mu-icon-sm mt-0.5 shrink-0" />
              <span>{state.message}</span>
            </p>
          </div>
        )}

        {state.status === "empty" && <p className="py-6 mu-body text-mu-text-secondary">{t("editor.image-extraction.empty")}</p>}

        {state.status === "ready" && (
          <ul className="flex max-h-80 flex-col gap-2 overflow-y-auto py-2" aria-label={t("editor.image-extraction.blocks")}>
            {state.preview.extraction.blocks.map((block, index) => {
              const positioned = block.maxX > block.minX || block.maxY > block.minY;
              return (
                <li key={`${index}-${block.text}`} className="rounded-mu-md border border-mu-edge bg-mu-surface px-3 py-2">
                  <p className="mu-body whitespace-pre-wrap break-words">{block.text}</p>
                  {positioned && (
                    <p className="mu-caption mt-1 text-mu-text-tertiary">
                      {t("editor.image-extraction.position", {
                        minX: block.minX.toFixed(2),
                        minY: block.minY.toFixed(2),
                        maxX: block.maxX.toFixed(2),
                        maxY: block.maxY.toFixed(2),
                      })}
                    </p>
                  )}
                </li>
              );
            })}
          </ul>
        )}

        <Dialog.Footer>
          {state.status === "error" ? (
            <Button type="button" variant="primary" onClick={onRetry}>
              {t("common.retry")}
            </Button>
          ) : (
            <>
              <Button type="button" variant="ghost" disabled={confirming} onClick={onClose}>
                {t("common.cancel")}
              </Button>
              <Button
                type="button"
                variant="primary"
                icon={<ScanTextIcon className="mu-icon-sm" />}
                loading={confirming}
                loadingLabel={t("editor.image-extraction.confirming")}
                disabled={state.status !== "ready" || confirming}
                onClick={onConfirm}
              >
                {t("editor.image-extraction.confirm")}
              </Button>
            </>
          )}
        </Dialog.Footer>
      </Dialog.Popup>
    </Dialog.Root>
  );
};

export default ImageExtractionDialog;
