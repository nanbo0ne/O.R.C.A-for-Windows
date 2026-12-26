import { useCallback, useId, useLayoutEffect, useMemo, useRef, useState, useSyncExternalStore } from "react";
import type { KeyboardEvent, RefObject } from "react";
import { predictInlineSuffix, rememberInstruction, sessionInstructions, type CompletionContext } from "../lib/inlineCompletion";
import { getInlineCompletionEnabled, subscribeInlineCompletion } from "../lib/inlineCompletionSettings";

const pauseMs = 140; // Longer than Composer's IME confirm-key grace.

function atTail(input: HTMLTextAreaElement) {
  return input === document.activeElement && !input.disabled && !input.readOnly &&
    input.selectionStart === input.value.length && input.selectionEnd === input.value.length;
}

function tailVisible(input: HTMLTextAreaElement) {
  return input.clientWidth > 0 && input.clientHeight > 0 && input.scrollLeft === 0 &&
    input.scrollHeight - input.scrollTop <= input.clientHeight + 1;
}

// Measure only the last logical line, without appending the suggestion: appending
// a partial word to a mirror can reflow the user's text away from the real caret.
function fitSuffix(input: HTMLTextAreaElement, probe: HTMLSpanElement, suffix: string) {
  const style = getComputedStyle(input);
  if (style.direction !== "ltr") return;
  Object.assign(probe.style, {
    font: style.font, lineHeight: style.lineHeight, letterSpacing: style.letterSpacing,
    wordSpacing: style.wordSpacing, whiteSpace: "pre-wrap", overflowWrap: "break-word",
    wordBreak: style.wordBreak, width: input.clientWidth + "px",
  });
  probe.textContent = input.value.slice(input.value.lastIndexOf("\n") + 1);
  if (!probe.firstChild) return;
  const range = document.createRange();
  range.selectNodeContents(probe.firstChild);
  range.collapse(false);
  const bounds = probe.getBoundingClientRect();
  const caret = range.getBoundingClientRect();
  const scale = bounds.width / input.clientWidth;
  const x = (caret.left - bounds.left) / scale;
  probe.textContent = "";
  if (!caret.height || !Number.isFinite(x) || x < 0 || x >= input.clientWidth) return;

  // Only offer text that fits, so Tab can never insert an invisible continuation.
  probe.style.whiteSpace = "pre";
  probe.style.width = "max-content";
  let low = 0, high = suffix.length;
  while (low < high) {
    const mid = Math.ceil((low + high) / 2);
    probe.textContent = suffix.slice(0, mid);
    if (probe.getBoundingClientRect().width / scale + x + 2 <= input.clientWidth) low = mid;
    else high = mid - 1;
  }
  probe.textContent = "";
  const visible = suffix.slice(0, low);
  const text = low < suffix.length && /[a-z]/i.test(suffix[low])
    ? visible.replace(/[a-z]+$/i, "").trimEnd() : visible.trimEnd();
  if (!text.trim()) return;
  return {
    text,
    style: {
      font: style.font, lineHeight: style.lineHeight, letterSpacing: style.letterSpacing,
      wordSpacing: style.wordSpacing, left: input.offsetLeft + x + 1,
      top: input.offsetTop + Math.max(0, input.scrollHeight - input.scrollTop - parseFloat(style.lineHeight)),
    },
  };
}

interface Options {
  input: RefObject<HTMLTextAreaElement | null>;
  tabId?: string;
  context?: CompletionContext;
  onSend: (displayText: string, submitText?: string) => void | Promise<void>;
  blocked: boolean;
  dismissSignal?: number;
  text: string;
  setText: (value: string) => void;
}

export function useInlineCompletion({ input, tabId, context, onSend, blocked, dismissSignal, text, setText }: Options) {
  const enabled = useSyncExternalStore(subscribeInlineCompletion, getInlineCompletionEnabled, () => true);
  const id = useId();
  const probe = useRef<HTMLSpanElement>(null);
  const ghost = useRef<HTMLSpanElement>(null);
  const timer = useRef<number | undefined>(undefined);
  const [candidate, setCandidate] = useState<{ draft: string; suffix: string }>();
  const [placement, setPlacement] = useState<ReturnType<typeof fitSuffix>>();
  // App.handleSend captures isCurrentTab, which changes on every session reset
  // even if the tab id is reused. Never share a buffer across mounts or tabs.
  const owner = context?.sessionEpoch ?? onSend;
  const recent = useMemo<string[]>(() => [], [owner, tabId, enabled]);
  const available = enabled && !blocked;

  const dismiss = useCallback(() => {
    window.clearTimeout(timer.current);
    setCandidate(undefined);
    setPlacement(undefined);
  }, []);

  useLayoutEffect(() => {
    dismiss();
    return () => window.clearTimeout(timer.current);
  }, [recent, available, dismissSignal, dismiss]);

  function request(node: HTMLTextAreaElement, event?: Event) {
    dismiss();
    const change = event as InputEvent | undefined;
    if (!available || !atTail(node) || change?.isComposing ||
        (change?.inputType && !/^(insertText|insertCompositionText|insertFromComposition)$/.test(change.inputType))) return;
    const draft = node.value;
    if (!draft || draft.endsWith("\n")) return;
    timer.current = window.setTimeout(() => {
      if (node.value !== draft || !atTail(node)) return;
      const history = context && tabId ? sessionInstructions(context.items) : recent;
      const suffix = predictInlineSuffix(draft, history);
      if (suffix) setCandidate({ draft, suffix });
    }, pauseMs);
  }

  const suffix = available && candidate?.draft === text ? candidate.suffix : "";
  useLayoutEffect(() => {
    const node = input.current;
    const mirror = probe.current;
    if (!suffix || !node || !mirror) return;
    const place = () => {
      setPlacement(atTail(node) && tailVisible(node) ? fitSuffix(node, mirror, suffix) : undefined);
    };
    place();
    const observer = typeof ResizeObserver === "undefined" ? null : new ResizeObserver(place);
    observer?.observe(node);
    node.addEventListener("scroll", place);
    return () => {
      observer?.disconnect();
      node.removeEventListener("scroll", place);
    };
  }, [suffix, text, input]);

  const visible = Boolean(suffix && placement);
  function handleKey(event: KeyboardEvent<HTMLTextAreaElement>) {
    const node = event.currentTarget;
    if (event.key === "Escape" && !visible) dismiss();
    if (!visible || !placement || event.defaultPrevented || event.repeat ||
        event.altKey || event.ctrlKey || event.metaKey || event.shiftKey ||
        !atTail(node) || node.value !== text || !tailVisible(node) || !ghost.current?.getClientRects().length ||
        document.querySelector("[aria-modal='true'], dialog[open], [data-anchored-popover='active']")) return false;
    event.preventDefault();
    if (event.key === "Tab") {
      // WebView2 preserves native undo for insertText; fall back to the standard
      // textarea API when the editing command isn't supported.
      const addition = placement.text;
      try { document.execCommand("insertText", false, addition); } catch { /* unsupported */ }
      if (node.value === text) node.setRangeText(addition, text.length, text.length, "end");
      setText(node.value);
    }
    dismiss();
    return true;
  }

  return {
    enabled, dismiss, request, handleKey,
    remember(value: string) {
      if (enabled && tabId && !context) rememberInstruction(recent, value);
    },
    checkCaret(node: HTMLTextAreaElement) {
      if (!atTail(node)) dismiss();
    },
    aria: {
      "aria-autocomplete": available ? "inline" as const : undefined,
      "aria-describedby": visible ? id : undefined,
      "aria-keyshortcuts": visible ? "Tab Escape" : undefined,
    },
    overlay: suffix && <>
      <span ref={probe} aria-hidden="true" style={{ position: "absolute", visibility: "hidden", pointerEvents: "none", overflow: "hidden", height: 0 }} />
      <span ref={ghost} id={id} role="status" aria-atomic="true" className="composer__inline-completion"
        style={{ position: "absolute", pointerEvents: "none", userSelect: "none", whiteSpace: "pre",
          color: "var(--fg-faint)", ...placement?.style }}>{placement?.text}</span>
    </>,
  };
}
