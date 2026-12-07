import { Button } from "@usememos/ui";
import { CheckIcon, ClockIcon, XCircleIcon, XIcon } from "lucide-react";
import useCurrentUser from "@/hooks/useCurrentUser";
import { useReviewMemoComment } from "@/hooks/useMemoQueries";
import { handleError } from "@/lib/error";
import { showErrorToast, toast } from "@/lib/toast";
import { CommentReviewDecision, CommentReviewStatus, type Memo } from "@/types/proto/api/memo_service_pb";
import { useTranslate } from "@/utils/i18n";
import { canManageMemo } from "@/utils/user";

interface Props {
  /** The comment memo this bar belongs to. */
  comment: Memo;
  /** The parent memo the comment is attached to; its author may review. */
  parent: Memo;
}

/**
 * Moderation controls and status line for a comment held in review. The bar
 * renders only for PENDING and REJECTED comments; the backend already hides
 * those comments from every other viewer, so the only viewers reaching this
 * component are the commenter and the parent memo's author (or an admin).
 */
const MemoCommentModerationBar = ({ comment, parent }: Props) => {
  const t = useTranslate();
  const currentUser = useCurrentUser();
  const reviewMutation = useReviewMemoComment();

  if (comment.commentReviewStatus !== CommentReviewStatus.PENDING && comment.commentReviewStatus !== CommentReviewStatus.REJECTED) {
    return null;
  }

  const canModerate = canManageMemo(parent, currentUser);
  const isCommenter = currentUser?.name === comment.creator;
  const isPending = comment.commentReviewStatus === CommentReviewStatus.PENDING;

  const submit = async (decision: CommentReviewDecision) => {
    try {
      await reviewMutation.mutateAsync({
        name: comment.name,
        decision,
        expectedVersion: comment.commentReviewVersion,
      });
      toast.add({
        title:
          decision === CommentReviewDecision.APPROVE
            ? t("memo.comment-moderation.approved-toast")
            : t("memo.comment-moderation.rejected-toast"),
        type: "success",
      });
    } catch (error: unknown) {
      handleError(error, showErrorToast, {
        context: "Review comment",
        fallbackMessage: t("common.error-occurred"),
      });
    }
  };

  const approveLoading = reviewMutation.isPending && reviewMutation.variables?.decision === CommentReviewDecision.APPROVE;
  const rejectLoading = reviewMutation.isPending && reviewMutation.variables?.decision === CommentReviewDecision.REJECT;

  return (
    <div className="mb-2 mt-1 flex flex-row flex-wrap items-center gap-x-2 gap-y-1 px-1">
      {isPending ? (
        <>
          <span className="inline-flex items-center gap-1 text-mu-text-secondary mu-caption">
            <ClockIcon className="mu-icon-xs" />
            {canModerate ? t("memo.comment-moderation.pending-review") : t("memo.comment-moderation.your-pending")}
          </span>
          {canModerate && (
            <span className="flex flex-row items-center gap-1">
              <Button
                size="sm"
                variant="primary"
                icon={<CheckIcon />}
                loading={approveLoading}
                loadingLabel={t("memo.comment-moderation.approve")}
                disabled={reviewMutation.isPending}
                onClick={() => submit(CommentReviewDecision.APPROVE)}
              >
                {t("memo.comment-moderation.approve")}
              </Button>
              <Button
                size="sm"
                variant="danger"
                icon={<XIcon />}
                loading={rejectLoading}
                loadingLabel={t("memo.comment-moderation.reject")}
                disabled={reviewMutation.isPending}
                onClick={() => submit(CommentReviewDecision.REJECT)}
              >
                {t("memo.comment-moderation.reject")}
              </Button>
            </span>
          )}
        </>
      ) : (
        <span className="inline-flex items-center gap-1 text-mu-text-secondary mu-caption">
          <XCircleIcon className="mu-icon-xs" />
          {isCommenter ? t("memo.comment-moderation.your-rejected") : t("memo.comment-moderation.rejected-badge")}
        </span>
      )}
    </div>
  );
};

export default MemoCommentModerationBar;
