import { useEffect, useMemo, useRef, useState } from "react";
import { useI18n, type Locale, type Translator } from "../lib/i18n";
import { approvalPresentation } from "../lib/tools";
import type { WireApproval } from "../lib/types";
import { PlanProposalCard } from "./PlanProposalCard";
import { PromptAction, PromptDetailToggle, PromptShelf } from "./PromptShelf";

const readOperations = new Set(["ls", "glob", "grep", "read_file"]);
const knownOperations = new Set([...readOperations, "write_file", "edit_file", "multi_edit", "apply_patch",
  "notebook_edit", "delete_range", "delete_symbol", "bash", "host_command", "exec_command", "other"]);

function approvalIsCovered(bar: HTMLElement) {
  return !!bar.closest("[inert], [hidden], [aria-hidden='true']") ||
    !!document.querySelector("[aria-modal='true'], dialog[open], [data-anchored-popover='active']");
}

// Old approval events may contain an arbitrary string. Only render the
// host projection, never a raw subject, prompt, step argument or item.
function delegationPresentation(approval: WireApproval, locale: Locale, t: Translator) {
  const zh = locale === "zh";
  const batch = approval.tool === "workflow";
  let data: Record<string, unknown> = {};
  try {
    const scope = approval.subject.length <= 1024 ? JSON.parse(approval.subject) : null;
    if (scope?.delegation === approval.tool) data = scope;
  } catch { /* Unverified legacy scope: keep the conservative fallback. */ }
  const count = (value: unknown) =>
    typeof value === "number" && Number.isSafeInteger(value) && value > 0 && value <= 1_000_000 ? value : 0;
  const ops = Array.isArray(data.operations) && data.operations.length <= knownOperations.size &&
    data.operations.every(op => typeof op === "string" && knownOperations.has(op)) ? data.operations as string[] : [];
  const read = data.access === "read" && !data.inherited && ops.length > 0 && ops.every(op => readOperations.has(op));
  const access = read ? (zh ? "仅读取" : "Read operations only") : data.access === "write"
    ? (zh ? "含写入" : "Includes writes") : (zh ? "可能写入" : "May write");
  const verified = ops.length > 0 || (!batch && data.inherited === true);
  const label = verified && typeof data.label === "string" && /^[\p{L}\p{N} _.,()\[\]-]{1,48}$/u.test(data.label) &&
    !/token|secret|api[ _-]?key|passwd|password|bearer|auth|credential|cookie|private[ _-]?key|(?:^|[^a-z0-9])sk[-_]|gh[opusr]_|github_pat_|glpat-|akia|xox[baprs]-|[a-z0-9_-]{24,}|[0-9]{9,}|密码|密钥|令牌|口令/i.test(data.label)
    ? data.label : "";
  const fields: [string, string][] = [];
  if (label) fields.push([batch ? (zh ? "批次名称" : "Workflow ID") : (zh ? "任务名称" : "Task name"), label]);
  const items = count(data.items);
  const steps = count(batch ? data.steps : data.max_steps);
  const stepText = steps ? t(steps === 1 ? "tool.stepOne" : "tool.stepOther", {n: steps}) : "";
  const itemText = items ? t(items === 1 ? "tool.entryOne" : "tool.entryOther", {n: items}) : "";
  const scope = !verified ? [] : batch
    ? [zh ? "当前工作区" : "Current workspace", itemText, stepText,
      count(data.parallel) > 1 && (zh ? `并行 ${data.parallel}` : `Parallel: ${data.parallel}`),
      count(data.retries) && (zh ? `读取重试 ${data.retries} 次` : `Read retries: ${data.retries}`)]
    : [data.background === true ? (zh ? "后台" : "Background") : (zh ? "前台" : "Foreground"),
      stepText && (zh ? "最多 " : "Up to ") + stepText,
      count(data.images) && (zh ? `${data.images} 张图片` : `Images: ${data.images}`)];
  if (verified && data.resume === true) scope.push(batch ? t("composer.resume") : (zh ? "使用已有任务上下文" : "Uses earlier task context"));
  fields.push([zh ? "范围" : "Scope", [access, ...scope].filter(Boolean).join(" · ")]);
  fields.push([zh ? "请求的操作" : "Requested operations", data.inherited === true
    ? (zh ? "继承可用工具" : "Inherits available tools")
    : ops.map(op => op === "other" ? (zh ? "其他工具" : "Other tools") : op).join(", ") || (zh ? "范围未确认" : "Unverified scope")]);
  return {summary: [access, batch ? itemText : label].filter(Boolean).join(" · "), details: "", fields, once: true};
}

export function ApprovalModal({
  approval,
  onAnswer,
  onRevisePlan,
  onExitPlan,
}: {
  approval: WireApproval;
  onAnswer: (allow: boolean, session: boolean, persist: boolean) => void;
  onRevisePlan?: (text: string) => void;
  onExitPlan?: () => void;
}) {
  const { t, locale } = useI18n();
  const [revisionOpen, setRevisionOpen] = useState(false);
  const [revisionText, setRevisionText] = useState("");
  const [detailsFor, setDetailsFor] = useState<string>();
  const cardRef = useRef<HTMLDivElement | null>(null);
  const inputRef = useRef<HTMLTextAreaElement | null>(null);
  const isPlanApproval = approval.tool === "exit_plan_mode";
  const subject = isPlanApproval ? approval.subject.trim() : "";
  const detailsOpen = detailsFor === approval.id;
  const delegated = approval.tool === "task" || approval.tool === "workflow";
  const { summary, details, fields, once } = useMemo(
    () => delegated ? delegationPresentation(approval, locale, t) : approvalPresentation(approval.tool, approval.subject, t),
    [approval.tool, approval.subject, delegated, locale, t],
  );

  const choosePlanAction = (key: string) => {
    if (key === "1") setRevisionOpen((open) => !open);
    else if (key === "2") onAnswer(true, false, false);
    else if (key === "3" || key === "Escape") (onExitPlan ?? (() => onAnswer(false, false, false)))();
  };

  const chooseToolAction = (key: string) => {
    if (key === "1") onAnswer(true, false, false);
    else if (!once && key === "2") onAnswer(true, true, false);
    else if (!once && key === "3") onAnswer(true, true, true);
    else if (key === "4" || key === "Escape") onAnswer(false, false, false);
  };

  useEffect(() => {
    const bar = cardRef.current;
    if (bar && !approvalIsCovered(bar)) bar.focus();
    setRevisionOpen(false);
    setRevisionText("");
    setDetailsFor(undefined);
  }, [approval.id]);

  useEffect(() => {
    // Only the focused approval owns these shortcuts. A document listener can
    // otherwise approve through an inert background or another control.
    const bar = cardRef.current;
    if (!bar) return;
    const onKey = (event: globalThis.KeyboardEvent) => {
      const { key } = event;
      if (event.defaultPrevented || (event.type === "keyup" && key !== " ")) return;
      // Native buttons activate on Enter down or Space up. An overlay can
      // appear between the press and release without moving focus.
      const nativeButton = key === "Enter" || key === " ";
      if (!nativeButton && key !== "1" && key !== "2" && key !== "3" && key !== "4" && key !== "Escape") return;
      if (event.repeat || event.isComposing || event.keyCode === 229 ||
        event.altKey || event.ctrlKey || event.metaKey || event.shiftKey ||
        !bar.contains(document.activeElement) || approvalIsCovered(bar)) {
        if (nativeButton) event.preventDefault();
        return;
      }
      if (nativeButton) return;
      const target = event.target as HTMLElement | null;
      const tag = target?.tagName.toLowerCase();
      if (tag === "input" || tag === "textarea" || tag === "select" || target?.isContentEditable) return;
      event.preventDefault();
      event.stopPropagation();
      if (isPlanApproval) choosePlanAction(key);
      else chooseToolAction(key);
    };
    bar.addEventListener("keydown", onKey);
    bar.addEventListener("keyup", onKey);
    return () => {
      bar.removeEventListener("keydown", onKey);
      bar.removeEventListener("keyup", onKey);
    };
  }, [approval.id, isPlanApproval, once, onAnswer, onExitPlan]);

  useEffect(() => {
    if (revisionOpen) inputRef.current?.focus();
  }, [revisionOpen]);

  const submitRevision = () => {
    const text = revisionText.trim();
    if (!text) {
      inputRef.current?.focus();
      return;
    }
    const previousPlan = subject.trim();
    onRevisePlan?.(
      previousPlan
        ? `Revise the plan using the previous complete plan and the user's requested changes. Produce a complete replacement plan. Do not execute yet; remain in plan mode and wait for approval.\n\nPrevious complete plan:\n${previousPlan}\n\nUser requested changes:\n${text}`
        : text,
    );
  };

  if (isPlanApproval) {
    return (
      <PromptShelf
        barRef={cardRef}
        titleId="plan-approval-title"
        title={t("approval.planReady")}
        meta={t("approval.planReadyHint")}
        actions={
          <>
            <PromptAction keyLabel="1" label={t("approval.revisePlan")} onClick={() => setRevisionOpen((open) => !open)} />
            <PromptAction keyLabel="2" label={t("approval.startExecution")} onClick={() => onAnswer(true, false, false)} selected />
            <PromptAction
              keyLabel="3"
              label={t("approval.exitPlan")}
              onClick={() => (onExitPlan ?? (() => onAnswer(false, false, false)))()}
            />
          </>
        }
      >
        <PlanProposalCard plan={subject} />
        {revisionOpen && (
          <div className="plan-revision">
            <textarea
              ref={inputRef}
              className="plan-revision__input"
              value={revisionText}
              rows={3}
              placeholder={t("approval.revisePlanPlaceholder")}
              onChange={(event) => setRevisionText(event.target.value)}
              onKeyDown={(event) => {
                if ((event.metaKey || event.ctrlKey) && event.key === "Enter") submitRevision();
                event.stopPropagation();
              }}
            />
            <div className="plan-revision__actions">
              <button className="btn" onClick={() => setRevisionOpen(false)}>
                {t("common.cancel")}
              </button>
              <button className="btn btn--primary" onClick={submitRevision}>
                {t("approval.sendRevision")}
              </button>
            </div>
          </div>
        )}
      </PromptShelf>
    );
  }

  return (
    <PromptShelf
      barRef={cardRef}
      titleId="tool-approval-title"
      title={t("approval.toolPending")}
      actionsWrap
      meta={
        <>
          <span className="tool__name">{approval.tool}</span>
          {summary && <span className="prompt-shelf__subject"> · <bdi>{summary}</bdi></span>}
        </>
      }
      actions={
        <>
          {details && (
            <PromptDetailToggle
              open={detailsOpen}
              label={t("approval.fullDetails")}
              openLabel={t("approval.hideDetails")}
              onClick={() => setDetailsFor(detailsOpen ? undefined : approval.id)}
            />
          )}
          <PromptAction keyLabel="1" label={t("approval.allowOnce")} onClick={() => chooseToolAction("1")} selected />
          {!once && <>
            <PromptAction keyLabel="2" label={t("approval.allowRuleSession")} onClick={() => chooseToolAction("2")} />
            <PromptAction keyLabel="3" label={t("approval.allowRulePersistent")} onClick={() => chooseToolAction("3")} />
          </>}
          <PromptAction keyLabel="4" label={t("approval.deny")} onClick={() => chooseToolAction("4")} />
        </>
      }
    >
      {(delegated || (detailsOpen && details)) && (fields ? <>
        <dl className="approval-target">
          {fields.map(([label, text]) => <div key={label}><dt>{label}</dt><dd dir="ltr">{text}</dd></div>)}
        </dl>
        {details && <details className="approval-raw">
          <summary>{t("approval.rawScope")}</summary>
          <pre className="approval-subject">{details}</pre>
        </details>}
      </> : <pre className="approval-subject">{details}</pre>)}
    </PromptShelf>
  );

}
