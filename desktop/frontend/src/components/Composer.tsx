import { useCallback, useEffect, useLayoutEffect, useMemo, useRef, useState } from "react";
import type { CSSProperties, ClipboardEvent, DragEvent, KeyboardEvent, MouseEvent } from "react";
import { ArrowUp, Brain, Check, ChevronDown, FileImage, FileText, Folder, Gauge, List, MessageSquare, MoreHorizontal, Paperclip, Pause, Play, Plus, RefreshCw, Search, Shield, ShieldAlert, ShieldCheck, Slash, Sparkles, Square, Target, TextCursorInput, X } from "lucide-react";
import { asArray } from "../lib/array";
import { filterAtMatches } from "../lib/atMatches";
import { DedupIndex } from "../lib/attachDedup";
import { ClipboardPasteArbiter, ClipboardPasteOperation, clipboardFiles, clipboardItemFiles, uniqueClipboardFiles, uniqueClipboardPaths } from "../lib/composerClipboard";
import { app, onFilesDropped } from "../lib/bridge";
import { SPINNER_WORDS, useI18n } from "../lib/i18n";
import type { CompletionContext } from "../lib/inlineCompletion";
import { setInlineCompletionEnabled } from "../lib/inlineCompletionSettings";
import { clearLayoutSize } from "../lib/layoutPreferences";
import { composerDraftState } from "../lib/composerRunningAction";
import {
  beginComposerSubmission, clearComposerDraft, ComposerDraftFlushError, loadComposerDraft,
  observeRestoredSubmission, persistComposerDraft, registerComposerDraftFlusher,
} from "../lib/composerDraftPersistence";
import { useToast } from "../lib/toast";
import { type CollaborationMode, type CommandInfo, type ComposerInsertRequest, type DirEntry, type EffortInfo, type HistoryMessage, type Mode, type PromptMode, type RuntimeSwitchProgress, type SessionMeta, type SessionReference, type SlashArgItem, type SlashArgsResult, type ToolApprovalMode } from "../lib/types";
import {
  formatWorkspaceReference,
  parseWorkspaceReference,
  readWorkspaceReferenceDrag,
  WORKSPACE_REF_DRAG_TYPE,
} from "../lib/workspaceDrag";
import { SlashMenu } from "./SlashMenu";
import { ArgMenu } from "./ArgMenu";
import { useInlineCompletion } from "./InlineCompletion";
import { VirtualMenu } from "./VirtualMenu";
import { ANCHORED_POPOVER_CLOSE_MS, AnchoredPopover } from "./AnchoredPopover";
import { EffortSwitcher } from "./EffortSwitcher";
import { ModelSwitcher } from "./ModelSwitcher";
import { Tooltip } from "./Tooltip";

interface Attachment {
  id: string;
  path?: string;
  previewUrl?: string;
  displayName?: string;
  status: "pending" | "ready" | "failed";
  error?: string;
  source?: File;
}

export type AttachmentStatus = Attachment["status"];
export interface AttachmentBatchItem extends Attachment {}
export interface AttachmentBatch { id: string; items: AttachmentBatchItem[] }

interface AttachmentDedupKey {
  hash: string;
  source: string;
}

interface WorkspaceReference {
  path: string;
  isDir?: boolean;
}

export type ComposerDraftSnapshot = {
  tabId?: string;
  text: string;
  attachments: readonly unknown[];
  workspaceRefs: readonly unknown[];
  sessionRefs: readonly unknown[];
  pendingPaste?: number;
};

export function sameComposerDraft(a: ComposerDraftSnapshot, b: ComposerDraftSnapshot): boolean {
  return a.tabId === b.tabId
    && a.text === b.text
    && a.pendingPaste === b.pendingPaste
    && a.attachments === b.attachments
    && a.workspaceRefs === b.workspaceRefs
    && a.sessionRefs === b.sessionRefs;
}

const COMPOSER_AUTO_MAX_LINES = 10;
// Grace after compositionend to swallow a confirm-Enter that lands just after
// it; the real gap is a few ms, so keep it short or a deliberate quick second
// Enter (submit) gets eaten too.
const IME_CONFIRM_GRACE_MS = 100;

type PromptModeLabelKey = "composer.promptMode.assistant" | "composer.promptMode.coding";

function promptModeLabelKey(mode: PromptMode): PromptModeLabelKey {
  if (mode === "assistant") return "composer.promptMode.assistant";
	return "composer.promptMode.coding";
}

type WebkitFileEntry = {
  isDirectory?: boolean;
};

export async function submitComposerDraft(
  send: () => void | Promise<void>,
  clearDraft: () => void,
  reportError: (error: unknown) => void,
  submission?: ReturnType<typeof beginComposerSubmission>,
): Promise<boolean> {
  try {
    await send();
    if (submission && !await submission.accepted()) return false;
    clearDraft();
    return true;
  } catch (error) {
    reportError(error);
    return false;
  } finally {
    submission?.release();
  }
}

function hasUnsettledDraftAttachment(attachment: unknown): boolean {
  if (typeof attachment !== "object" || attachment === null) return true;
  const item = attachment as { status?: unknown; path?: unknown };
  return item.status !== "ready" || typeof item.path !== "string" || item.path.length === 0;
}

function baseName(path: string): string {
  const clean = path.replace(/[\\/]+$/, "");
  return clean.split(/[\\/]/).filter(Boolean).pop() ?? path;
}

function attachmentName(attachment: Attachment): string {
  return (attachment.displayName || baseName(attachment.path || "") || "attachment").trim();
}

function attachmentExt(name: string): string {
  const dot = name.lastIndexOf(".");
  return dot >= 0 ? name.slice(dot + 1).toUpperCase() : "";
}

function displayRefName(name: string): string {
  return name.replace(/[\[\]\(\)\r\n]+/g, " ").replace(/\s+/g, " ").trim() || "attachment";
}

function formatAttachmentDisplayReference(attachment: Attachment): string {
  return `@[${displayRefName(attachmentName(attachment))}](${attachment.path})`;
}

function sortComposerAttachments(items: Attachment[]): Attachment[] {
  return items;
}

function workspaceReferenceKey(ref: WorkspaceReference): string {
  return `${ref.isDir ? "dir" : "file"}:${ref.path}`;
}

function clipboardHasImageHint(data: DataTransfer): boolean {
  const imageType = (value: string) => {
    const type = value.toLowerCase();
    return type.startsWith("image/") || type.includes("png") || type.includes("jpeg") || type.includes("jpg") || type.includes("tiff");
  };
  return Array.from(data.items).some((item) => imageType(item.type)) || Array.from(data.types).some(imageType);
}

function isPasteShortcut(e: KeyboardEvent<HTMLTextAreaElement>): boolean {
  return e.key.toLowerCase() === "v" && (e.metaKey || e.ctrlKey) && !e.altKey;
}

function isYoloToggleShortcut(e: KeyboardEvent<HTMLTextAreaElement>): boolean {
  return e.key.toLowerCase() === "y" && (e.metaKey || e.ctrlKey) && !e.altKey && !e.shiftKey;
}

function composerAutoInputMaxHeight(node: HTMLTextAreaElement): number {
  const style = window.getComputedStyle(node);
  const measuredLineHeight = Number.parseFloat(style.lineHeight);
  const lineHeight = Number.isFinite(measuredLineHeight) ? measuredLineHeight : 22;
  const padding = (Number.parseFloat(style.paddingTop) || 0) + (Number.parseFloat(style.paddingBottom) || 0);
  // Budget whole lines after accounting for the live toolbar, status rail and attachments.
  const footer = node.closest(".footer");
  const pane = footer?.closest(".chat-pane");
  let lines = COMPOSER_AUTO_MAX_LINES;
  if (footer && pane?.clientHeight) {
    const otherHeight = footer.clientHeight - node.offsetHeight;
    const available = pane.clientHeight / 2 - otherHeight - padding;
    lines = Math.max(2, Math.min(lines, Math.floor(available / lineHeight)));
  }
  const lineLimit = Math.ceil(lineHeight * lines + padding);
  return Math.max(32, lineLimit);
}

function fmtTokens(n: number): string {
  if (n >= 1000) return (n / 1000).toFixed(1).replace(/\.0$/, "") + "k";
  return String(n);
}

function fmtElapsed(ms: number): string {
  const s = Math.floor(ms / 1000);
  if (s < 60) return `${s}s`;
  return `${Math.floor(s / 60)}m ${s % 60}s`;
}

// --- past:chats hover preview helpers (PR-C2) ---
// Pure formatting helpers used by the past:chats list tooltip. They never read
// from disk, never call PreviewSession — they only shape the data that already
// lives in the SessionMeta snapshot we fetched on entry.
const PAST_CHAT_PREVIEW_MAX = 200;

function truncatePreview(value?: string, max = PAST_CHAT_PREVIEW_MAX): string {
  const text = (value || "").trim();
  if (text.length <= max) return text;
  return `${text.slice(0, max)}...`;
}

function fmtSessionTime(value?: number): string {
  if (!value) return "";
  const d = new Date(value);
  if (Number.isNaN(d.getTime())) return "";
  const yyyy = d.getFullYear();
  const mm = String(d.getMonth() + 1).padStart(2, "0");
  const dd = String(d.getDate()).padStart(2, "0");
  const hh = String(d.getHours()).padStart(2, "0");
  const mi = String(d.getMinutes()).padStart(2, "0");
  return `${yyyy}-${mm}-${dd} ${hh}:${mi}`;
}

function pastChatTitle(session: SessionMeta): string {
  return session.title || session.topicTitle || session.preview || "Untitled";
}

function useTick(on: boolean): number {
  const [, setN] = useState(0);
  useEffect(() => {
    if (!on) return;
    const id = window.setInterval(() => setN((n) => n + 1), 1000);
    return () => window.clearInterval(id);
  }, [on]);
  return Date.now();
}

function isImeKeyEvent(
  e: KeyboardEvent<HTMLTextAreaElement>,
  composing: boolean,
  lastCompositionEndAt: number,
): boolean {
  const native = e.nativeEvent as globalThis.KeyboardEvent & {
    isComposing?: boolean;
    keyCode?: number;
  };
  return (
    composing ||
    native.isComposing === true ||
    native.keyCode === 229 ||
    Date.now() - lastCompositionEndAt < IME_CONFIRM_GRACE_MS
  );
}

// --- past:chats session reference → prompt context (PR-B) ---
// Send-side helpers for "@past:chats" session references. PR-A wired the menu and
// the composer-context card; this layer reads each referenced session through the
// existing PreviewSession API and prepends a compact "user / 助手" transcript to
// submitText so the model sees the referenced chat as background context.
const SESSION_REF_MAX_MESSAGES = 30;
const SESSION_REF_MAX_CHARS = 20_000;
const SESSION_CONTEXT_HEADER = "以下是用户引用的历史会话上下文：";
const SESSION_CONTEXT_FOOTER = "当前用户问题：";
const PAST_CHATS_MENU_ITEM = "past:chats";

// limitSessionMessages keeps the most recent useful messages within a char budget.
// Walks from the end so the truncation is always "drop the oldest", which matches
// the intuition that the latest turns are the relevant ones for follow-up.
function limitSessionMessages(
  messages: HistoryMessage[],
  maxMessages = SESSION_REF_MAX_MESSAGES,
  maxChars = SESSION_REF_MAX_CHARS,
): { messages: HistoryMessage[]; truncated: boolean } {
  const useful = messages
    .filter(
      (m) =>
        (m.role === "user" || m.role === "assistant") &&
        typeof m.content === "string" &&
        m.content.trim().length > 0,
    )
    .slice(-maxMessages);
  const result: HistoryMessage[] = [];
  let total = 0;
  let truncated = useful.length >= maxMessages;
  for (let i = useful.length - 1; i >= 0; i--) {
    const msg = useful[i];
    const content = msg.content.trim();
    if (total + content.length > maxChars) {
      truncated = true;
      break;
    }
    result.unshift({ ...msg, content });
    total += content.length;
  }
  if (result.length < useful.length) truncated = true;
  return { messages: result, truncated };
}

// formatSessionContext renders one referenced session as a labelled transcript.
// Falls back to a "no usable messages" note when filtering empties the list so
// the model still sees that something was referenced.
function formatSessionContext(
  ref: SessionReference,
  messages: HistoryMessage[],
  truncated: boolean,
): string {
  const body = messages
    .map((m) => `${m.role === "user" ? "用户" : "助手"}：${m.content.trim()}`)
    .join("\n\n");
  return [
    `[会话：${ref.title}]`,
    truncated ? "注意：该会话内容较长，以下只包含最近部分内容。" : "",
    body || "注意：该会话没有可引用的用户/助手消息。",
  ]
    .filter(Boolean)
    .join("\n");
}

// buildSessionContext reads each referenced session, formats the most recent
// slice, and joins them with a separator. A single failed read must not block
// the others; the user gets a clear "读取失败" note for the bad one and the
// remaining refs still flow through.
async function buildSessionContext(refs: SessionReference[]): Promise<string> {
  if (refs.length === 0) return "";
  let context = `${SESSION_CONTEXT_HEADER}\n\n`;
  for (const ref of refs) {
    try {
      const raw = await app.PreviewSession(ref.path);
      const limited = limitSessionMessages(asArray(raw));
      context += `${formatSessionContext(ref, limited.messages, limited.truncated)}\n\n---\n\n`;
    } catch (error) {
      console.error("[past:chats] failed to preview session", ref.path, error);
      context += `[会话：${ref.title}]\n注意：该会话读取失败，已跳过。\n\n---\n\n`;
    }
  }
  context += `${SESSION_CONTEXT_FOOTER}\n`;
  return context;
}

function RuntimeSwitchBar({ progress }: { progress?: RuntimeSwitchProgress }) {
  const { t } = useI18n();
  const [hidden, setHidden] = useState(false);
  useEffect(() => {
    setHidden(false);
    if (!progress) return;
    if (progress.phase !== "completed" && progress.phase !== "failed" && progress.phase !== "interrupted") return;
    const delay = progress.phase === "completed" ? 700 : 2400;
    const timer = window.setTimeout(() => setHidden(true), delay);
    return () => window.clearTimeout(timer);
  }, [progress?.generation, progress?.phase, progress?.switchId]);
  if (!progress || hidden) return null;
  const value = Math.max(0, Math.min(100, progress.progress));
  const failed = progress.phase === "failed" || progress.phase === "interrupted";
  return (
    <div
      className={`runtime-switch-progress${failed ? " runtime-switch-progress--failed" : ""}${progress.phase === "completed" ? " runtime-switch-progress--completed" : ""}`}
      role="progressbar"
      aria-label={t("runtimeSwitch.progress")}
      aria-valuemin={0}
      aria-valuemax={100}
      aria-valuenow={value}
      title={progress.error || undefined}
    >
      <span className="runtime-switch-progress__value" style={{ "--runtime-switch-value": `${value / 100}` } as CSSProperties} />
    </div>
  );
}

export function Composer({
	uiStyle = "modern",
  running,
  collaborationMode,
  toolApprovalMode,
  askWorkflowEnabled,
  stepThinkingEnabled,
  promptMode,
	promptModes = ["assistant", "coding"],
  promptModeLocked = false,
  promptModeSwitching = false,
  runtimeSwitch,
  cancelRequested = false,
  cancelSlow = false,
  effortSaving = false,
  showToolApprovalControls = true,
  paused = false,
  goal,
  cwd,
  modelLabel,
  tabId,
  completionContext,
  effort,
  onSend,
  onGuide,
  onCancel,
  onCycleMode,
  onSetMode,
  onSetCollaborationMode,
  onSetToolApprovalMode,
  onSetAskWorkflow,
  onSetStepThinking,
  onSetPromptMode,
  onTogglePause,
  onToggleYoloApprovalMode,
  onSetGoal,
  onClearGoal,
  onSwitchModel,
  onSetEffort,
  onRefreshEffort,
  onNeedModel,
  insertRequest,
  pasteRequest = 0,
  disabled,
  modelUnavailable,
  decisionPending = false,
  ready,
  turnStartAt,
  turnTokens,
  retry,
  transientDismissSignal,
}: {
	uiStyle?: "modern" | "classic";
  running: boolean;
  collaborationMode: CollaborationMode;
  toolApprovalMode: ToolApprovalMode;
  askWorkflowEnabled: boolean;
  stepThinkingEnabled: boolean;
  promptMode: PromptMode;
  promptModes?: PromptMode[];
  promptModeLocked?: boolean;
  promptModeSwitching?: boolean;
  runtimeSwitch?: RuntimeSwitchProgress;
  cancelRequested?: boolean;
  cancelSlow?: boolean;
  effortSaving?: boolean;
  showToolApprovalControls?: boolean;
  paused?: boolean;
  goal?: string;
  cwd?: string;
  modelLabel: string;
  tabId?: string;
  completionContext?: CompletionContext;
  effort?: EffortInfo;
  onSend: (displayText: string, submitText?: string) => void | Promise<void>;
  onGuide?: (displayText: string, submitText?: string) => void | Promise<void>;
  // Returns the un-sent text when cancelling before the server replied (so it can
  // be restored to the input); undefined for a normal cancel.
  onCancel: () => string | undefined;
  onCycleMode: () => void;
  onSetMode: (mode: Mode) => void;
  onSetCollaborationMode: (mode: CollaborationMode) => void;
  onSetToolApprovalMode: (mode: ToolApprovalMode) => void;
  onSetAskWorkflow: (enabled: boolean) => void;
  onSetStepThinking: (enabled: boolean) => void;
  onSetPromptMode: (mode: PromptMode) => void;
  onTogglePause?: () => void;
  onToggleYoloApprovalMode: () => void;
  onSetGoal: (goal: string) => void;
  onClearGoal: () => void;
  onSwitchModel: (name: string, displayLabel?: string) => void;
  onSetEffort: (level: string) => void | Promise<void>;
  onRefreshEffort?: () => void | Promise<void>;
  onNeedModel?: () => void;
  insertRequest?: ComposerInsertRequest | null;
  pasteRequest?: number;
  disabled?: boolean;
  modelUnavailable?: boolean;
  decisionPending?: boolean;
  // ready/cwd/running re-trigger the command fetch: Commands() returns only
  // built-ins until boot.Build finishes (the controller, hence skills/custom/MCP,
  // is nil before then), the available set changes when the workspace switches,
  // and a completed turn may have installed skills or MCP prompts.
  ready?: boolean;
  turnStartAt?: number;
  turnTokens?: number;
  retry?: { attempt: number; max: number };
  transientDismissSignal?: number;
}) {
  const { t, locale } = useI18n();
  const { showToast } = useToast();
  const now = useTick(running);
  const initialDraftRef = useRef(loadComposerDraft(tabId));
  const [text, setText] = useState(() => initialDraftRef.current?.text ?? "");
  const [attachments, setAttachments] = useState<Attachment[]>(() => (initialDraftRef.current?.attachments ?? []).map((attachment) => ({
    ...attachment,
    status: "ready" as const,
  })));
  const [workspaceRefs, setWorkspaceRefs] = useState<WorkspaceReference[]>(() => initialDraftRef.current?.workspaceRefs ?? []);
  const [pendingPaste, setPendingPaste] = useState(0);
  const attachmentSequenceRef = useRef(0);
  const [active, setActive] = useState(0);
  const [dismissed, setDismissed] = useState(false);
  const [dragOver, setDragOver] = useState(false);
  const [textareaAutoHeight, setTextareaAutoHeight] = useState<number | null>(null);
  const [textareaAutoOverflow, setTextareaAutoOverflow] = useState(false);
  const [intentMenuOpen, setIntentMenuOpen] = useState(false);
  const [intentMenuClosing, setIntentMenuClosing] = useState(false);
  const [moreMenuOpen, setMoreMenuOpen] = useState(false);
  const [moreMenuClosing, setMoreMenuClosing] = useState(false);
  const [promptModeMenuOpen, setPromptModeMenuOpen] = useState(false);
  const [promptModeMenuClosing, setPromptModeMenuClosing] = useState(false);
  const [approvalMenuOpen, setApprovalMenuOpen] = useState(false);
  const [showPastChats, setShowPastChats] = useState(false);
  const [pastChats, setPastChats] = useState<SessionMeta[]>([]);
  const [pastChatQuery, setPastChatQuery] = useState("");
  const [sessionRefs, setSessionRefs] = useState<SessionReference[]>(() => initialDraftRef.current?.sessionRefs ?? []);
  const [loadingPastChats, setLoadingPastChats] = useState(false);
  const [submitting, setSubmitting] = useState(false);
  const [composerPrompt, setComposerPrompt] = useState<string | null>(null);

  useEffect(() => {
    if (!showToolApprovalControls) setApprovalMenuOpen(false);
  }, [showToolApprovalControls]);
  const taRef = useRef<HTMLTextAreaElement>(null);
  const keepInputEndVisible = useRef(false);
  const intentMenuAnchorRef = useRef<HTMLButtonElement>(null);
  const moreMenuAnchorRef = useRef<HTMLButtonElement>(null);
  const promptModeMenuAnchorRef = useRef<HTMLButtonElement>(null);
  const approvalMenuAnchorRef = useRef<HTMLButtonElement>(null);
  const fileInputRef = useRef<HTMLInputElement>(null);
  const imageInputRef = useRef<HTMLInputElement>(null);
  const intentCloseTimerRef = useRef<number | null>(null);
  const moreCloseTimerRef = useRef<number | null>(null);
  const promptModeCloseTimerRef = useRef<number | null>(null);
  const composingRef = useRef(false);
  const lastCompositionEndAt = useRef(0);
  const lastSelectionRef = useRef({ start: 0, end: 0 });
  const consumedInsertIdRef = useRef(0);
  const consumedPasteRequestRef = useRef(0);
  const lastTransientDismissSignal = useRef(transientDismissSignal);
  const submittingRef = useRef(false);
  const cancelledSubmissionRef = useRef(false);
  const draftSnapshotRef = useRef<ComposerDraftSnapshot>({ tabId, text, attachments, workspaceRefs, sessionRefs, pendingPaste });
  draftSnapshotRef.current = { tabId, text, attachments, workspaceRefs, sessionRefs, pendingPaste };
  useEffect(() => {
    persistComposerDraft({ tabId, text, attachments, workspaceRefs, sessionRefs });
  }, [tabId, text, attachments, workspaceRefs, sessionRefs]);
  useEffect(() => {
    const flush = () => {
      const snapshot = draftSnapshotRef.current;
      if ((snapshot.pendingPaste ?? 0) > 0 || snapshot.attachments.some(hasUnsettledDraftAttachment)) {
        throw new ComposerDraftFlushError();
      }
      persistComposerDraft(snapshot, { strict: true });
    };
    const unregister = registerComposerDraftFlusher(flush);
    return () => {
      unregister();
      try {
        flush();
      } catch {
        // An unfinished upload is reported by the updater before installation.
      }
    };
  }, []);
  useEffect(() => {
    let cancelled = false;
    const restorable = attachments.filter((attachment) => attachment.status === "ready" && attachment.path && !attachment.previewUrl);
    if (restorable.length === 0) return;
    for (const attachment of restorable) {
      void app.AttachmentDataURL(attachment.path!).then((previewUrl) => {
        if (cancelled || !previewUrl) return;
        setAttachments((current) => current.map((item) => item.id === attachment.id ? { ...item, previewUrl } : item));
      }).catch(() => {
        // The persisted file may have moved; keep its metadata so it remains visible.
      });
    }
    return () => { cancelled = true; };
  }, [attachments]);
  const nativeClipboardPasteTimerRef = useRef<number | null>(null);
  const clipboardPasteArbiterRef = useRef(new ClipboardPasteArbiter());
  // Snapshot of the current cwd so async callbacks (openPastChats) can detect
  // workspace switches and discard stale responses (issue #3601).
  const cwdRef = useRef(cwd);
  cwdRef.current = cwd;
  const attachmentDedupRef = useRef(new DedupIndex());
  const attachmentDedupKeysRef = useRef<Record<string, AttachmentDedupKey>>({});

  const clearNativeClipboardPasteTimer = () => {
    if (nativeClipboardPasteTimerRef.current === null) return;
    window.clearTimeout(nativeClipboardPasteTimerRef.current);
    nativeClipboardPasteTimerRef.current = null;
  };

  useEffect(() => {
    const endShortcut = () => {
      clearNativeClipboardPasteTimer();
      clipboardPasteArbiterRef.current.endShortcut();
    };
    // A pointer/menu gesture separates pastes even if a shortcut had no event.
    document.addEventListener("pointerdown", endShortcut, true);
    return () => {
      endShortcut();
      document.removeEventListener("pointerdown", endShortcut, true);
    };
  }, []);

  // --- slash commands (whole-input "/token") ---
  const [commands, setCommands] = useState<CommandInfo[]>([]);
  useEffect(() => {
    app.Commands().then((next) => setCommands(asArray(next))).catch(() => {});
  }, [ready, cwd, running]);

  const slashQuery = useMemo(() => {
    if (!text.startsWith("/") || /\s/.test(text)) return null;
    return text.slice(1).toLowerCase();
  }, [text]);
  const slashMatches = useMemo(
    () => (slashQuery === null ? [] : commands.filter((c) => c.name.toLowerCase().includes(slashQuery))),
    [slashQuery, commands],
  );

  // --- slash argument completion ("/cmd <args>") --- mirrors the CLI: once past
  // the command word, the backend suggests sub-commands (/skill → list/show/…,
  // /mcp → add/remove, /model → refs). Fetched from app.SlashArgs. Debounced
  // by 120ms so rapid typing doesn't flood the backend with IPC calls — the
  // menu only updates after the user pauses.
  const [argRes, setArgRes] = useState<SlashArgsResult | null>(null);
  const debounceRef = useRef<ReturnType<typeof setTimeout> | undefined>(undefined);
  useEffect(() => {
    if (!text.startsWith("/") || !/\s/.test(text)) {
      setArgRes(null);
      return;
    }
    let live = true;
    clearTimeout(debounceRef.current);
    debounceRef.current = setTimeout(() => {
      app
        .SlashArgs(text)
        .then((r) => {
          if (!live) return;
          // Drop suggestions that wouldn't change the input — the token is already
          // fully typed (e.g. "/skill list" offering "list"). Otherwise the menu
          // lingers on a complete command and Enter keeps "accepting" a no-op
          // instead of sending. (Defense-in-depth: the backend filters these too.)
          // r.items can arrive as null (an empty Go slice serializes to JSON null),
          // so guard before filtering — otherwise the throw is swallowed and the
          // stale menu from the previous keystroke lingers (the /skill list bug).
          const items = asArray(r?.items);
          const from = r?.from ?? 0;
          const useful = items.filter((it) => text.slice(0, from) + it.insert !== text);
          setArgRes(useful.length > 0 ? { items: useful, from } : null);
          setActive(0);
        })
        .catch(() => {});
    }, 120);
    return () => {
      live = false;
      clearTimeout(debounceRef.current);
    };
  }, [text]);

  // --- @ file references (token at the end of the text) ---
  // atRaw is everything after a trailing "@token"; atDir is its path up to the
  // last "/", atFrag the part after. The menu lists one directory level (atDir)
  // and filters by atFrag — descending one level per pick.
  const atRaw = useMemo(() => {
    const m = /(?:^|\s)@([^\s]*)$/.exec(text);
    return m ? m[1] : null;
  }, [text]);
  const atDir = useMemo(() => {
    if (atRaw === null) return "";
    const slash = atRaw.lastIndexOf("/");
    return slash >= 0 ? atRaw.slice(0, slash + 1) : "";
  }, [atRaw]);
  const atFrag = useMemo(() => {
    if (atRaw === null) return "";
    const slash = atRaw.lastIndexOf("/");
    return (slash >= 0 ? atRaw.slice(slash + 1) : atRaw).toLowerCase();
  }, [atRaw]);

  const [entries, setEntries] = useState<DirEntry[]>([]);
  const [searchEntries, setSearchEntries] = useState<DirEntry[]>([]);
  const dirCache = useRef<Record<string, DirEntry[]>>({});
  const searchCache = useRef<Record<string, DirEntry[]>>({});
  const searchRequestRef = useRef(0);
  const searchTimerRef = useRef<number | null>(null);

  // When the workspace/project changes (cwd prop), invalidate all @ mention
  // state so the picker reloads candidates for the new project. Without this,
  // dirCache/searchCache retain entries from the old project and the picker
  // shows stale results (issue #3601).
  const prevCwdRef = useRef(cwd);
  useEffect(() => {
    if (prevCwdRef.current === cwd) return; // skip mount — state already initial
    prevCwdRef.current = cwd;
    dirCache.current = {};
    searchCache.current = {};
    setEntries([]);
    setSearchEntries([]);
    setShowPastChats(false);
    setPastChats([]);
    setPastChatQuery("");
    setLoadingPastChats(false);
    setActive(0);
    setDismissed(false);
  }, [cwd]);

  useEffect(() => {
    if (atRaw === null) return;
    const cached = dirCache.current[atDir];
    if (cached) {
      setEntries(cached);
      return;
    }
    let live = true;
    app
      .ListDir(atDir)
      .then((es) => {
        const list = asArray(es);
        dirCache.current[atDir] = list;
        if (live) setEntries(list);
      })
      .catch(() => {});
    return () => {
      live = false;
    };
    // re-fetch when the menu opens or the directory level changes
  }, [atRaw === null, atDir, cwd]);
  useEffect(() => {
    if (atRaw === null || atDir !== "" || atFrag === "") {
      searchRequestRef.current += 1;
      setSearchEntries([]);
      return;
    }
    const cached = searchCache.current[atFrag];
    if (cached) {
      searchRequestRef.current += 1;
      setSearchEntries(cached);
      return;
    }
    setSearchEntries([]);
    const requestId = searchRequestRef.current + 1;
    searchRequestRef.current = requestId;
    if (searchTimerRef.current !== null) {
      window.clearTimeout(searchTimerRef.current);
    }
    searchTimerRef.current = window.setTimeout(() => {
      searchTimerRef.current = null;
      app
        .SearchFileRefs(atFrag)
        .then((es) => {
          const list = es ?? [];
          searchCache.current[atFrag] = list;
          if (searchRequestRef.current === requestId) setSearchEntries(list);
        })
        .catch(() => {});
    }, 250);
    return () => {
      if (searchTimerRef.current !== null) {
        window.clearTimeout(searchTimerRef.current);
        searchTimerRef.current = null;
      }
    };
  }, [atRaw === null, atDir, atFrag, cwd]);
  const atMatches = useMemo(
    () => {
      if (atRaw === null) return [];
      return filterAtMatches(entries, searchEntries, atFrag);
    },
    [atRaw, atFrag, entries, searchEntries],
  );

  // Unified menu item model for the @ menu. "past:chats" is a real selectable
  // item (kind "pastChats"), not an active===0 special case.
  type AtMenuItem =
    | { kind: "pastChats" }
    | { kind: "file"; entry: DirEntry };

  const includePastChatsItem = atRaw !== null && atDir === "" && (atFrag === "" || PAST_CHATS_MENU_ITEM.startsWith(atFrag));

  const atMenuItems = useMemo<AtMenuItem[]>(
    () => [
      ...(includePastChatsItem ? [{ kind: "pastChats" as const }] : []),
      ...atMatches.map((entry) => ({ kind: "file" as const, entry })),
    ],
    [includePastChatsItem, atMatches],
  );


  // --- which menu (if any) is open --- (slash command names win; then slash
  // arguments; then @-refs — they're rarely valid at once)
  const menuMode: "slash" | "slasharg" | "at" | null =
    slashMatches.length > 0 && !dismissed
      ? "slash"
      : argRes && argRes.items.length > 0 && !dismissed
        ? "slasharg"
        : atRaw !== null && !dismissed
          ? "at"
          : null;
  const countBase =
    menuMode === "slash"
      ? slashMatches.length
      : menuMode === "slasharg"
        ? argRes!.items.length
        : menuMode === "at"
          ? atMenuItems.length
          : 0;

  const completion = useInlineCompletion({
    input: taRef, tabId, context: completionContext, onSend, text, setText,
    dismissSignal: transientDismissSignal,
    blocked: Boolean(disabled || decisionPending || submitting || pendingPaste || dragOver ||
      menuMode || showPastChats || intentMenuOpen || moreMenuOpen || promptModeMenuOpen || approvalMenuOpen),
  });

  // Reset highlight + un-dismiss whenever the active query changes.
  useEffect(() => {
    setActive(0);
    setDismissed(false);
  }, [slashQuery, atRaw]);

  useEffect(() => {
    if (transientDismissSignal === undefined || transientDismissSignal === lastTransientDismissSignal.current) return;
    lastTransientDismissSignal.current = transientDismissSignal;
    setDismissed(true);
  }, [transientDismissSignal]);

  // When the @ trigger disappears (user deleted the @), close the past:chats
  // sub-menu and reset related state. Without this, showPastChats can outlive
  // the @ token and leave the session list visible with no way to dismiss it.
  useEffect(() => {
    if (menuMode !== "at" && showPastChats) {
      setShowPastChats(false);
      setPastChatQuery("");
      setActive(0);
    }
  }, [menuMode]);

  const setTextCaretEnd = (next: string) => {
    setText(next);
    requestAnimationFrame(() => {
      const ta = taRef.current;
      if (ta) {
        ta.focus();
        ta.selectionStart = ta.selectionEnd = next.length;
      }
    });
  };

  const rememberCaret = () => {
    const ta = taRef.current;
    if (!ta) return;
    completion.checkCaret(ta);
    lastSelectionRef.current = { start: ta.selectionStart ?? text.length, end: ta.selectionEnd ?? text.length };
  };

  const insertTextAtCaret = (snippet: string) => {
    const ta = taRef.current;
    const start = ta ? (ta.selectionStart ?? text.length) : Math.min(lastSelectionRef.current.start, text.length);
    const end = ta ? (ta.selectionEnd ?? start) : Math.min(lastSelectionRef.current.end, text.length);
    const before = text.slice(0, start);
    const after = text.slice(end);
    const leading = before.length === 0 || before.endsWith("\n\n") ? "" : before.endsWith("\n") ? "\n" : "\n\n";
    const body = snippet.trimEnd();
    const trailing = after.length === 0 ? "\n" : after.startsWith("\n") ? "" : "\n\n";
    const inserted = leading + body + trailing;
    const next = before + inserted + after;
    const pos = before.length + inserted.length;
    setText(next);
    requestAnimationFrame(() => {
      const node = taRef.current;
      if (!node) return;
      node.focus();
      node.selectionStart = node.selectionEnd = pos;
      lastSelectionRef.current = { start: pos, end: pos };
    });
  };

  const addWorkspaceReference = (ref: WorkspaceReference) => {
    setWorkspaceRefs((prev) => {
      const key = workspaceReferenceKey(ref);
      if (prev.some((item) => workspaceReferenceKey(item) === key)) return prev;
      return [...prev, ref];
    });
    requestAnimationFrame(() => taRef.current?.focus());
  };

  useEffect(() => {
    if (!insertRequest || insertRequest.id === consumedInsertIdRef.current) return;
    consumedInsertIdRef.current = insertRequest.id;
    if (insertRequest.mode === "replace") {
      setTextCaretEnd(insertRequest.text);
      clearAttachments();
      setWorkspaceRefs([]);
      setSessionRefs([]);
      return;
    }
    const ref = parseWorkspaceReference(insertRequest.text);
    if (ref) {
      addWorkspaceReference(ref);
      return;
    }
    insertTextAtCaret(insertRequest.text);
  }, [insertRequest]);

  const rememberAttachment = (path: string, key: AttachmentDedupKey) => {
    attachmentDedupRef.current.add(key.hash, key.source);
    attachmentDedupKeysRef.current[path] = key;
  };

  const forgetAttachment = (path: string) => {
    const key = attachmentDedupKeysRef.current[path];
    if (key) {
      attachmentDedupRef.current.forget(key.hash, key.source);
      delete attachmentDedupKeysRef.current[path];
    }
  };

  const clearAttachments = () => {
    setAttachments([]);
    attachmentDedupRef.current.clear();
    attachmentDedupKeysRef.current = {};
  };

  // A switch away and back remounts the same draft before the original send settles.
  useLayoutEffect(() => observeRestoredSubmission(tabId, () => {
    const current = draftSnapshotRef.current;
    if (current.pendingPaste || current.attachments.some(hasUnsettledDraftAttachment)) return false;
    setText("");
    clearAttachments();
    setWorkspaceRefs([]);
    setSessionRefs([]);
    return true;
  }), [tabId]);

  const removeAttachment = (path: string) => {
    setAttachments((prev) => {
      const target = prev.find((x) => x.id === path || x.path === path);
      if (target?.path) forgetAttachment(target.path);
      if (target) forgetAttachment(target.id);
      return prev.filter((x) => x.id !== path && x.path !== path);
    });
    requestAnimationFrame(() => taRef.current?.focus());
  };

  const clearIntentCloseTimer = useCallback(() => {
    if (intentCloseTimerRef.current === null) return;
    window.clearTimeout(intentCloseTimerRef.current);
    intentCloseTimerRef.current = null;
  }, []);

  const openIntentMenu = useCallback(() => {
    clearIntentCloseTimer();
    setIntentMenuClosing(false);
    setIntentMenuOpen(true);
  }, [clearIntentCloseTimer]);

  const closeIntentMenu = useCallback((afterClose?: () => void) => {
    clearIntentCloseTimer();
    setIntentMenuClosing(true);
    window.requestAnimationFrame(() => setIntentMenuOpen(false));
    const reduceMotion = window.matchMedia("(prefers-reduced-motion: reduce)").matches;
    intentCloseTimerRef.current = window.setTimeout(() => {
      intentCloseTimerRef.current = null;
      setIntentMenuClosing(false);
      afterClose?.();
    }, reduceMotion ? 0 : ANCHORED_POPOVER_CLOSE_MS);
  }, [clearIntentCloseTimer]);

  useEffect(() => () => clearIntentCloseTimer(), [clearIntentCloseTimer]);

  const clearMoreCloseTimer = useCallback(() => {
    if (moreCloseTimerRef.current === null) return;
    window.clearTimeout(moreCloseTimerRef.current);
    moreCloseTimerRef.current = null;
  }, []);

  const openMoreMenu = useCallback(() => {
    clearMoreCloseTimer();
    setMoreMenuClosing(false);
    setMoreMenuOpen(true);
  }, [clearMoreCloseTimer]);

  const closeMoreMenu = useCallback((afterClose?: () => void) => {
    clearMoreCloseTimer();
    setMoreMenuClosing(true);
    window.requestAnimationFrame(() => setMoreMenuOpen(false));
    const reduceMotion = window.matchMedia("(prefers-reduced-motion: reduce)").matches;
    moreCloseTimerRef.current = window.setTimeout(() => {
      moreCloseTimerRef.current = null;
      setMoreMenuClosing(false);
      afterClose?.();
    }, reduceMotion ? 0 : ANCHORED_POPOVER_CLOSE_MS);
  }, [clearMoreCloseTimer]);

  useEffect(() => () => clearMoreCloseTimer(), [clearMoreCloseTimer]);

  const clearPromptModeCloseTimer = useCallback(() => {
    if (promptModeCloseTimerRef.current === null) return;
    window.clearTimeout(promptModeCloseTimerRef.current);
    promptModeCloseTimerRef.current = null;
  }, []);

  const openPromptModeMenu = useCallback(() => {
    clearPromptModeCloseTimer();
    setPromptModeMenuClosing(false);
    setPromptModeMenuOpen(true);
  }, [clearPromptModeCloseTimer]);

  const closePromptModeMenu = useCallback((afterClose?: () => void) => {
    clearPromptModeCloseTimer();
    setPromptModeMenuClosing(true);
    window.requestAnimationFrame(() => setPromptModeMenuOpen(false));
    const reduceMotion = window.matchMedia("(prefers-reduced-motion: reduce)").matches;
    promptModeCloseTimerRef.current = window.setTimeout(() => {
      promptModeCloseTimerRef.current = null;
      setPromptModeMenuClosing(false);
      afterClose?.();
    }, reduceMotion ? 0 : ANCHORED_POPOVER_CLOSE_MS);
  }, [clearPromptModeCloseTimer]);

  useEffect(() => () => clearPromptModeCloseTimer(), [clearPromptModeCloseTimer]);

  const planModeOn = collaborationMode === "plan";
  const activeGoal = (goal ?? "").trim();
  const goalModeOn = collaborationMode === "goal";

  const submit = async (guide = false) => {
    if (disabled || submittingRef.current || (!running && promptModeSwitching)) return;
    if (onNeedModel && !running) {
      onNeedModel();
      return;
    }
    const trimmedText = text.trim();
    if (pendingPaste > 0) return;
    const readyAttachments = attachments.filter((attachment) => attachment.status === "ready" && attachment.path);
    if (!trimmedText && readyAttachments.length === 0 && workspaceRefs.length === 0 && sessionRefs.length === 0) {
      if (goalModeOn && !activeGoal) {
        setComposerPrompt(t("composer.goalInputRequired"));
        requestAnimationFrame(() => taRef.current?.focus());
      }
      return;
    }
    setComposerPrompt(null);
    submittingRef.current = true;
    cancelledSubmissionRef.current = false;
    setSubmitting(true);
    const submittedDraft = draftSnapshotRef.current;
    try {
      const orderedAttachments = sortComposerAttachments(readyAttachments);
      const refs = [
        ...workspaceRefs.map((ref) => formatWorkspaceReference(ref.path, ref.isDir)),
        ...orderedAttachments.map((a) => `@${a.path!}`),
      ].join(" ");
      const displayRefs = [
        ...workspaceRefs.map((ref) => formatWorkspaceReference(ref.path, ref.isDir)),
        ...orderedAttachments.map(formatAttachmentDisplayReference),
      ].join(" ");
      const displayText = [trimmedText, displayRefs].filter(Boolean).join(trimmedText && displayRefs ? " " : "");
      // PR-B: when past:chats refs are attached, prepend their formatted transcript
      // to submitText only (displayText stays unchanged so the user still sees their
      // original prompt in the input preview). With no refs we keep the original
      // submitText verbatim — no header, no rewording, byte-identical to pre-PR-B.
      const sessionContext = sessionRefs.length === 0 ? "" : await buildSessionContext(sessionRefs);
      const attachmentManifest = orderedAttachments.length === 0 ? "" : [
        `<attachments count="${orderedAttachments.length}">`,
        ...orderedAttachments.map((attachment, index) => `  <attachment index="${index + 1}" name="${attachmentName(attachment).replace(/["<>]/g, " ")}" path="${attachment.path}" />`),
        "</attachments>",
      ].join("\n");
      const baseSubmitText = [attachmentManifest, trimmedText, refs].filter(Boolean).join("\n");
      const submitText = sessionContext ? `${sessionContext}${baseSubmitText}` : baseSubmitText;
      const accepted = await submitComposerDraft(
        () => {
          if (running && guide && onGuide) return onGuide(displayText, submitText);
          return onSend(displayText, submitText);
        },
        () => {
          if (cancelledSubmissionRef.current || !sameComposerDraft(submittedDraft, draftSnapshotRef.current)) return;
          setText("");
          clearAttachments();
          setWorkspaceRefs([]);
          setSessionRefs([]);
          clearComposerDraft(tabId);
        },
        (error) => {
          const detail = error instanceof Error ? error.message : String(error);
          setComposerPrompt(`${t("msg.sendFailed")}${detail ? `: ${detail}` : ""}`);
          requestAnimationFrame(() => taRef.current?.focus());
        },
        !running && tabId ? beginComposerSubmission(submittedDraft, displayText) : undefined,
      );
      if (accepted && !cancelledSubmissionRef.current && !running && !guide &&
          !attachments.length && !workspaceRefs.length && !sessionRefs.length) {
        completion.remember(trimmedText);
      }
    } catch (error) {
      // Preparation can reject before submitComposerDraft handles the send.
      const detail = error instanceof Error ? error.message : String(error);
      setComposerPrompt(`${t("msg.sendFailed")}${detail ? `: ${detail}` : ""}`);
    } finally {
      submittingRef.current = false;
      setSubmitting(false);
    }
  };

  const readFileAsDataURL = (file: File) =>
    new Promise<string>((resolve, reject) => {
      const reader = new FileReader();
      reader.onload = () => resolve(String(reader.result));
      reader.onerror = () => reject(reader.error);
      reader.readAsDataURL(file);
    });

  const updateAttachment = (id: string, update: Partial<Attachment>) => {
    setAttachments((prev) => prev.map((item) => item.id === id ? { ...item, ...update } : item));
  };

  const processAttachment = async (item: Attachment): Promise<void> => {
    const file = item.source;
    if (!file) return;
    try {
      const dataUrl = await readFileAsDataURL(file);
      let path: string;
      let previewUrl: string | undefined;
      if (file.type.startsWith("image/")) {
        path = await app.SavePastedImage(dataUrl);
        previewUrl = await app.AttachmentDataURL(path);
      } else {
        path = await app.SavePastedFile(file.name, dataUrl);
      }
      updateAttachment(item.id, { path, previewUrl, status: "ready", error: undefined });
    } catch (error) {
      console.warn("[composer] failed to attach file", item.displayName, error);
      updateAttachment(item.id, { status: "failed", error: String((error as Error)?.message || t("composer.attachImageFailed")) });
      showToast(t("composer.attachImageFailed"), "warn");
    } finally {
      setPendingPaste((n) => Math.max(0, n - 1));
    }
  };

  // Non-image pastes (PDFs, docs): the clipboard hands us bytes, not a path, so
  // the kernel stores them and we reference the saved path — attached, not ignored.
  const attachFiles = (files: File[]) => {
    const accepted: Attachment[] = [];
    for (const file of new Set(files)) {
      const item: Attachment = {
        id: `attachment-${Date.now()}-${attachmentSequenceRef.current++}`,
        displayName: file.name,
        status: "pending",
        source: file,
      };
      accepted.push(item);
    }
    if (accepted.length === 0) return;
    setAttachments((prev) => [...prev, ...accepted]);
    setPendingPaste((n) => n + accepted.length);
    void (async () => {
      for (const item of accepted) await processAttachment(item);
    })();
  };

  const attachClipboardFiles = async (files: File[]) => {
    setPendingPaste((n) => n + 1);
    try {
      attachFiles(await uniqueClipboardFiles(files));
    } finally {
      setPendingPaste((n) => Math.max(0, n - 1));
    }
  };

  const retryAttachment = (item: Attachment) => {
    if (item.status !== "failed" || !item.source) return;
    updateAttachment(item.id, { status: "pending", error: undefined });
    setPendingPaste((n) => n + 1);
    void processAttachment(item);
  };

  const attachNativeClipboardImage = (notifyOnError: boolean, operation: ClipboardPasteOperation): Promise<boolean> => operation.readNative(async () => {
    setPendingPaste((n) => n + 1);
    try {
      const path = await app.SaveClipboardImage();
      const previewUrl = await app.AttachmentDataURL(path);
      const id = `attachment-${Date.now()}-${attachmentSequenceRef.current++}`;
      if (!operation.claim(() => setAttachments((prev) => prev.filter((item) => item.id !== id)))) return true;
      setAttachments((prev) => [...prev, { id, path, previewUrl, status: "ready" }]);
      return true;
    } catch (error) {
      if (operation.handled) return true;
      console.warn("[composer] failed to read native clipboard image", error);
      if (notifyOnError) showToast(t("composer.pasteImageFailed"), "warn");
      return false;
    } finally {
      setPendingPaste((n) => Math.max(0, n - 1));
    }
  });

  // OS file drops arrive as absolute paths through the native bridge (the webview
  // withholds them from the HTML drop event); the kernel resolves each into a
  // workspace @reference or a stored attachment.
  const attachDroppedPaths = async (paths: string[], fromClipboard = false) => {
    if (fromClipboard) paths = uniqueClipboardPaths(paths);
    setDragOver(false);
    setPendingPaste((n) => n + paths.length);
    for (const path of paths) {
      try {
        const key = { hash: "", source: `path:${path}` };
        if (!fromClipboard && attachmentDedupRef.current.seen(key.hash, key.source)) continue;
        const item = await app.AttachDropped(path);
        if (item.kind === "workspace") {
          addWorkspaceReference({ path: item.path, isDir: item.isDir });
        } else {
          if (!fromClipboard) rememberAttachment(item.path, key);
          setAttachments((prev) => [...prev, { id: `attachment-${Date.now()}-${attachmentSequenceRef.current++}`, path: item.path, previewUrl: item.previewUrl, displayName: baseName(path), status: "ready" }]);
        }
      } catch {
        // non-fatal: a failed drop attach must not block normal text input
      } finally {
        setPendingPaste((n) => Math.max(0, n - 1));
      }
    }
  };

  useEffect(() => {
    return onFilesDropped((paths) => void attachDroppedPaths(paths));
  }, []);

  const replacePlainTextAtCaret = (pasted: string) => {
    const ta = taRef.current;
    const start = ta ? (ta.selectionStart ?? text.length) : Math.min(lastSelectionRef.current.start, text.length);
    const end = ta ? (ta.selectionEnd ?? start) : Math.min(lastSelectionRef.current.end, text.length);
    const next = text.slice(0, start) + pasted + text.slice(end);
    const caret = start + pasted.length;
    setText(next);
    requestAnimationFrame(() => {
      const node = taRef.current;
      if (!node) return;
      node.focus();
      node.selectionStart = node.selectionEnd = caret;
      lastSelectionRef.current = { start: caret, end: caret };
    });
  };

  const pasteFromContextMenu = async () => {
    clearNativeClipboardPasteTimer();
    clipboardPasteArbiterRef.current.endShortcut();
    const operation = new ClipboardPasteOperation();
    setPendingPaste((n) => n + 1);
    try {
      try {
        const paths = await app.ReadClipboardFilePaths();
        if (paths.length > 0) {
          operation.claim();
          await attachDroppedPaths(paths, true);
          return;
        }
      } catch {
        // Continue with WebView and native clipboard fallbacks.
      }

      try {
        const pasted = await navigator.clipboard?.readText();
        if (pasted) {
          operation.useText();
          replacePlainTextAtCaret(pasted);
          return;
        }
      } catch {
        // Some WebView builds deny readText while exposing other formats.
      }

      const richClipboard = navigator.clipboard as Clipboard & { read?: () => Promise<ClipboardItem[]> };
      if (typeof richClipboard?.read === "function") {
        try {
          const files = await clipboardItemFiles(await richClipboard.read());
          if (files.length > 0) {
            operation.claim();
            await attachClipboardFiles(files);
            return;
          }
        } catch {
          // Native access below covers Wails WebView permission gaps.
        }
      }

      await attachNativeClipboardImage(true, operation);
    } finally {
      setPendingPaste((n) => Math.max(0, n - 1));
    }
  };

  useEffect(() => {
    if (pasteRequest <= 0 || consumedPasteRequestRef.current === pasteRequest) return;
    consumedPasteRequestRef.current = pasteRequest;
    void pasteFromContextMenu();
  }, [pasteRequest]);

  const onPaste = (e: ClipboardEvent<HTMLTextAreaElement>) => {
    clearNativeClipboardPasteTimer();
    const operation = clipboardPasteArbiterRef.current.browserPaste();
    const files = clipboardFiles(e.clipboardData);
    if (files.length > 0) {
      e.preventDefault();
      // Files contain the bytes for every format. Native paths are an alternate
      // representation, not extra files identifiable by basename.
      if (operation.claimBrowser()) void attachClipboardFiles(files);
      return;
    }

    const pasted = e.clipboardData.getData("text/plain") || e.clipboardData.getData("text");
    // Plain text always follows the textarea's native paste path, preserving
    // line breaks and the current selection without creating a hidden block.
    // Prefer it over image format hints carried by rich clipboard sources.
    if (pasted !== "") {
      operation.useText();
      return;
    }

    const hasImageHint = clipboardHasImageHint(e.clipboardData);
    e.preventDefault();
    if (operation.browserHandled) return;
    setPendingPaste((n) => n + 1);
    void app.ReadClipboardFilePaths().then(async (paths) => {
      if (paths.length > 0) {
        if (operation.claimBrowser()) await attachDroppedPaths(paths, true);
      } else if (hasImageHint) {
        await attachNativeClipboardImage(true, operation);
      }
    }).catch(async () => {
      if (hasImageHint) await attachNativeClipboardImage(true, operation);
    }).finally(() => {
      setPendingPaste((n) => Math.max(0, n - 1));
    });
  };

  const hasWorkspaceReferenceDrag = (dataTransfer: DataTransfer): boolean =>
    Array.from(dataTransfer.types).includes(WORKSPACE_REF_DRAG_TYPE);

  const hasFileDrag = (dataTransfer: DataTransfer): boolean =>
    Array.from(dataTransfer.items).some((it) => it.kind === "file") || dataTransfer.files.length > 0;

  const fileDragItems = (dataTransfer: DataTransfer): DataTransferItem[] =>
    Array.from(dataTransfer.items).filter((item) => item.kind === "file");

  const getWebkitFileEntry = (item: DataTransferItem): WebkitFileEntry | null => {
    const getAsEntry = (item as DataTransferItem & { webkitGetAsEntry?: () => WebkitFileEntry | null }).webkitGetAsEntry;
    return typeof getAsEntry === "function" ? getAsEntry.call(item) : null;
  };

  const hasPathlessFileDrop = (dataTransfer: DataTransfer): boolean => {
    const items = fileDragItems(dataTransfer);
    if (items.length === 0) return dataTransfer.files.length > 0;
    return items.some((item) => getWebkitFileEntry(item) === null);
  };

  const clearWailsDropTarget = () => {
    document.querySelectorAll(".wails-drop-target-active").forEach((el) => el.classList.remove("wails-drop-target-active"));
  };

  const stopNativeFileDrop = (e: DragEvent<HTMLDivElement>) => {
    e.preventDefault();
    e.stopPropagation();
    e.nativeEvent.stopImmediatePropagation();
    clearWailsDropTarget();
  };

  const onFileDropCapture = (e: DragEvent<HTMLDivElement>) => {
    if (hasWorkspaceReferenceDrag(e.dataTransfer) || !hasFileDrag(e.dataTransfer) || !hasPathlessFileDrop(e.dataTransfer)) return;
    const files = Array.from(e.dataTransfer.files);
    if (files.length === 0) return;
    stopNativeFileDrop(e);
    setDragOver(false);
    attachFiles(files);
  };

  const onDrop = (e: DragEvent<HTMLDivElement>) => {
    const droppedWorkspaceRef = readWorkspaceReferenceDrag(e.dataTransfer);
    if (droppedWorkspaceRef) {
      e.preventDefault();
      setDragOver(false);
      addWorkspaceReference(droppedWorkspaceRef);
      return;
    }

    // OS file drops deliver no usable bytes/paths here; the native bridge
    // (onFilesDropped → AttachDropped) handles them. Just clear the hover state.
    if (hasFileDrag(e.dataTransfer)) setDragOver(false);
  };

  const onDragOver = (e: DragEvent<HTMLDivElement>) => {
    if (!hasWorkspaceReferenceDrag(e.dataTransfer) && !hasFileDrag(e.dataTransfer)) return;
    e.preventDefault(); // required for the drop event to fire
    e.dataTransfer.dropEffect = "copy";
    setDragOver(true);
  };

  const onDragLeave = () => setDragOver(false);

  // handleCancel stops the in-flight turn; if it was cancelled before the server
  // replied, the just-sent text is handed back so we drop it back into the input.
  const handleCancel = () => {
    if (submittingRef.current) cancelledSubmissionRef.current = true;
    const restored = onCancel();
    if (typeof restored === "string" && !draftSnapshotRef.current.text.trim()) setTextCaretEnd(restored);
  };

  useEffect(() => {
    if (!running || decisionPending) return;
    // Stop is the last Escape action, after the focused control and overlays.
    const stopOnEscape = (event: globalThis.KeyboardEvent) => {
      if (event.key !== "Escape" || event.defaultPrevented || event.repeat || event.isComposing || event.keyCode === 229 ||
        event.altKey || event.ctrlKey || event.metaKey || event.shiftKey) return;
      if (event.target === taRef.current && (composingRef.current ||
          Date.now() - lastCompositionEndAt.current < IME_CONFIRM_GRACE_MS)) return;
      if (taRef.current?.closest("[inert]") ||
        document.querySelector("[aria-modal='true'], dialog[open], [data-anchored-popover='active']")) return;
      event.preventDefault();
      handleCancel();
    };
    window.addEventListener("keydown", stopOnEscape);
    return () => window.removeEventListener("keydown", stopOnEscape);
  }, [running, decisionPending, onCancel]);

  const pickCommand = (c: CommandInfo) => setTextCaretEnd("/" + c.name + " ");

  const shellModeActive = text.trimStart().startsWith("!");

  const removeWorkspaceReference = (target: WorkspaceReference) => {
    const key = workspaceReferenceKey(target);
    setWorkspaceRefs((prev) => prev.filter((ref) => workspaceReferenceKey(ref) !== key));
    requestAnimationFrame(() => taRef.current?.focus());
  };

  useEffect(() => {
    clearLayoutSize("composerHeight");
  }, []);

  const measureTextareaAutoHeight = useCallback(() => {
    const node = taRef.current;
    if (!node) return;
    const maxHeight = composerAutoInputMaxHeight(node);
    // A shrinking textarea keeps scrollTop, which can leave the typing caret below the fold.
    keepInputEndVisible.current = node === document.activeElement && node.selectionStart === node.value.length &&
      node.clientHeight > maxHeight && node.scrollHeight - node.scrollTop - node.clientHeight <= 2;
    const previousHeight = node.style.height;
    node.style.height = "auto";
    const nextHeight = Math.min(node.scrollHeight, maxHeight);
    const nextOverflow = node.scrollHeight > maxHeight + 1;
    node.style.height = previousHeight;
    setTextareaAutoHeight((current) => (current === nextHeight ? current : nextHeight));
    setTextareaAutoOverflow((current) => (current === nextOverflow ? current : nextOverflow));
  }, []);

  useLayoutEffect(() => {
    measureTextareaAutoHeight();
  }, [text, measureTextareaAutoHeight]);

  useLayoutEffect(() => {
    const node = taRef.current;
    if (keepInputEndVisible.current && node) node.scrollTop = node.scrollHeight;
    keepInputEndVisible.current = false;
  }, [textareaAutoHeight]);

  useEffect(() => {
    let frame = 0;
    const update = () => {
      if (frame) window.cancelAnimationFrame(frame);
      frame = window.requestAnimationFrame(() => {
        frame = 0;
        measureTextareaAutoHeight();
      });
    };
    window.addEventListener("resize", update);
    const mutationObserver = new MutationObserver(update);
    mutationObserver.observe(document.documentElement, {
      attributes: true,
      attributeFilter: ["data-text-size", "style"],
    });
    const resizeObserver = typeof ResizeObserver === "undefined" ? null : new ResizeObserver(update);
    if (taRef.current) resizeObserver?.observe(taRef.current);
    if (taRef.current?.parentElement) resizeObserver?.observe(taRef.current.parentElement);
    const footer = taRef.current?.closest(".footer");
    if (footer) resizeObserver?.observe(footer);
    return () => {
      if (frame) window.cancelAnimationFrame(frame);
      window.removeEventListener("resize", update);
      mutationObserver.disconnect();
      resizeObserver?.disconnect();
    };
  }, [measureTextareaAutoHeight]);

  const pickEntry = (e: DirEntry) => {
    const atPos = text.length - (atRaw?.length ?? 0) - 1; // index of '@'
    const prefix = text.slice(0, atPos);
    // A directory keeps the menu open (trailing "/"); a file completes it (space).
    setTextCaretEnd(prefix + "@" + atDir + e.name + (e.isDir ? "/" : " "));
  };

  // --- past:chats session reference ---
  const openPastChats = async () => {
    const snapshotCwd = cwdRef.current;
    setShowPastChats(true);
    setActive(0);
    setPastChatQuery("");
    setLoadingPastChats(true);
    try {
      const sessions = await app.ListSessions();
      // Discard stale response if workspace changed while the request was in-flight.
      if (cwdRef.current !== snapshotCwd) return;
      const sorted = asArray(sessions)
        .filter((s) => !s.current)
        .sort((a, b) => {
          const at = a.lastActivityAt || a.modTime || a.createdAt || 0;
          const bt = b.lastActivityAt || b.modTime || b.createdAt || 0;
          return bt - at;
        })
        .slice(0, 50);
      setPastChats(sorted);
    } catch {
      if (cwdRef.current !== snapshotCwd) return;
      setPastChats([]);
    } finally {
      if (cwdRef.current === snapshotCwd) setLoadingPastChats(false);
    }
  };

  // PR-C1: client-side filter for the past:chats list. Matches against the
  // human-visible fields (title, topic, preview, path, workspace) so users
  // can narrow long session lists without a backend round-trip. Lowercased
  // substring match keeps the behaviour predictable across locales.
  const filteredPastChats = useMemo(() => {
    const q = pastChatQuery.trim().toLowerCase();
    if (!q) return pastChats;
    return pastChats.filter((session) =>
      [
        session.title,
        session.topicTitle,
        session.preview,
        session.path,
        session.workspaceRoot,
      ]
        .map((value) => String(value ?? "").toLowerCase())
        .some((value) => value.includes(q)),
    );
  }, [pastChats, pastChatQuery]);

  // Final menu item count: when the past:chats list is open, count the
  // filtered sessions instead of file entries + the "past:chats" row.
  const count = menuMode === "at" && showPastChats
    ? filteredPastChats.length
    : countBase;

  // Clamp active index when the menu item count changes (e.g. switching
  // between file list and past:chats list, or filtering sessions).
  useEffect(() => {
    const maxIdx = Math.max(0, count - 1);
    setActive((prev) => (prev > maxIdx ? 0 : prev));
  }, [count]);


  const removeAtToken = (value: string) => {
    return value.replace(/(?:^|\s)@[^\s]*$/, "").trimEnd();
  };

  const pickSession = (session: SessionMeta) => {
    setSessionRefs((prev) => {
      if (prev.some((x) => x.path === session.path)) {
        return prev;
      }
      return [
        ...prev,
        {
          path: session.path,
          title: session.title || session.topicTitle || session.preview || "Untitled",
          preview: session.preview,
          turns: session.turns,
          createdAt: session.createdAt,
          lastActivityAt: session.lastActivityAt,
        },
      ];
    });
    setText((prev) => removeAtToken(prev));
    setPastChatQuery("");
    setShowPastChats(false);
    setActive(0);
    // Return focus to textarea so the user can keep typing immediately.
    requestAnimationFrame(() => {
      taRef.current?.focus();
      taRef.current?.setSelectionRange(
        taRef.current.value.length,
        taRef.current.value.length,
      );
    });
  };

  const removeSessionRef = (path: string) => {
    setSessionRefs((prev) => prev.filter((ref) => ref.path !== path));
  };

  // pickArg replaces just the current token with the suggestion. A "descend" item
  // (e.g. "/skill show ") ends with a space, so the effect re-fetches the next
  // level; a terminal item leaves the menu (next fetch returns nothing).
  const pickArg = (it: SlashArgItem) => {
    if (!argRes) return;
    setTextCaretEnd(text.slice(0, argRes.from) + it.insert);
  };

  const pickActive = () => {
    if (menuMode === "slash") {
      const item = slashMatches[active];
      if (item) pickCommand(item);
      return;
    }
    if (menuMode === "slasharg" && argRes) {
      const item = argRes.items[active];
      if (item) pickArg(item);
      return;
    }
    if (menuMode === "at") {
      if (showPastChats) {
        const session = filteredPastChats[active];
        if (session) pickSession(session);
        return;
      }
      const item = atMenuItems[active];
      if (!item) return;
      if (item.kind === "pastChats") {
        void openPastChats();
        return;
      }
      pickEntry(item.entry);
    }
  };

  const onKeyDown = (e: KeyboardEvent<HTMLTextAreaElement>) => {
    const composing = isImeKeyEvent(e, composingRef.current, lastCompositionEndAt.current);
    if (e.key === "Enter" && composing) return;

    if (isPasteShortcut(e) && !composing) {
      clearNativeClipboardPasteTimer();
      const operation = clipboardPasteArbiterRef.current.startShortcut();
      nativeClipboardPasteTimerRef.current = window.setTimeout(() => {
        nativeClipboardPasteTimerRef.current = null;
        void attachNativeClipboardImage(false, operation);
      }, 160);
    } else {
      clearNativeClipboardPasteTimer();
      clipboardPasteArbiterRef.current.endShortcut();
    }

    // Shift+Tab toggles plan mode only. Tool access is deliberately changed via
    // the access menu so keyboard cycling never crosses a permission boundary.
    if (e.key === "Tab" && e.shiftKey && !composing) {
      e.preventDefault();
      onCycleMode();
      return;
    }

    if (isYoloToggleShortcut(e) && !composing) {
      e.preventDefault();
      onToggleYoloApprovalMode();
      return;
    }

    if (menuMode && !composing) {
      if (e.key === "ArrowDown" && count > 0) {
        e.preventDefault();
        setActive((i) => (i + 1) % count);
        return;
      }
      if (e.key === "ArrowUp" && count > 0) {
        e.preventDefault();
        setActive((i) => (i - 1 + count) % count);
        return;
      }
      if (e.key === "Enter" || e.key === "Tab") {
        e.preventDefault();
        pickActive();
        return;
      }
      if (e.key === "Escape") {
        e.preventDefault();
        if (showPastChats) {
          setPastChatQuery("");
          setShowPastChats(false);
          setActive(0);
        } else {
          setDismissed(true);
        }
        return;
      }
    }

    if ((e.key === "Tab" || e.key === "Escape") && !composing && !menuMode && completion.handleKey(e)) {
      rememberCaret();
      return;
    }

    // Enter queues while the agent is running; Ctrl/Cmd+Enter guides the
    // current turn immediately. Shift+Enter remains newline.
    if (e.key === "Enter" && !e.shiftKey && !composing) {
      e.preventDefault();
      void submit(Boolean(running && (e.ctrlKey || e.metaKey)));
    }
  };

  const focusComposerSurface = (event: MouseEvent<HTMLDivElement>) => {
    if (disabled) return;
    const target = event.target as HTMLElement | null;
    if (target?.closest("button, a, input, textarea, select, [role=button], [role=menuitem], [data-composer-no-focus]")) return;
    taRef.current?.focus();
  };

  // Keydown handler for the past:chats search <input>. The search input is a
  // sibling of the <textarea>, so keyboard events never reach the textarea's
  // onKeyDown. We intercept navigation keys here and delegate to the same
  // menu logic. Regular typing keys (letters, Backspace, etc.) pass through
  // so the user can type a search query.
  const onPastChatSearchKeyDown = (e: KeyboardEvent<HTMLInputElement>) => {
    if (e.key === "ArrowDown" || e.key === "ArrowUp" || e.key === "Enter" || e.key === "Tab" || e.key === "Escape") {
      e.preventDefault();
      e.stopPropagation();
      if (e.key === "ArrowDown" && count > 0) {
        setActive((i) => (i + 1) % count);
      } else if (e.key === "ArrowUp" && count > 0) {
        setActive((i) => (i - 1 + count) % count);
      } else if (e.key === "Enter" || e.key === "Tab") {
        pickActive();
      } else if (e.key === "Escape") {
        setPastChatQuery("");
        setShowPastChats(false);
        setActive(0);
      }
    }
  };

  const textareaStyle = textareaAutoHeight !== null
    ? ({ height: `${textareaAutoHeight}px`, transitionProperty: "none", overflowY: textareaAutoOverflow ? "auto" : "hidden" } as CSSProperties)
    : undefined;
  const composerAutoExpanded = textareaAutoHeight !== null && textareaAutoHeight > 40;
  const draftGoal = text.trim();
  const { hasSendableContent } = composerDraftState({
    text,
    attachmentCount: attachments.filter((attachment) => attachment.status === "ready").length,
    workspaceReferenceCount: workspaceRefs.length,
    sessionReferenceCount: sessionRefs.length,
    pendingPasteCount: pendingPaste,
  });
  void onSetMode;
  const chooseApprovalMode = (nextMode: ToolApprovalMode) => {
    setApprovalMenuOpen(false);
    onSetToolApprovalMode(nextMode);
    requestAnimationFrame(() => taRef.current?.focus());
  };
  const toggleIntentMode = (mode: "plan" | "goal" | "ask" | "step") => {
    if (mode === "plan") {
      onSetCollaborationMode(planModeOn ? "normal" : "plan");
    } else if (mode === "goal") {
      if (goalModeOn) {
        onClearGoal();
      } else if (draftGoal) {
        onSetGoal(draftGoal);
        setText("");
      } else {
        onSetCollaborationMode("goal");
      }
    } else if (mode === "ask") {
      onSetAskWorkflow(!askWorkflowEnabled);
    } else {
      onSetStepThinking(!stepThinkingEnabled);
    }
    requestAnimationFrame(() => taRef.current?.focus());
  };
  const choosePlanMode = () => {
    toggleIntentMode("plan");
  };
  const chooseFileAttachment = () => {
    closeIntentMenu(() => fileInputRef.current?.click());
  };
  const chooseImageAttachment = () => {
    closeIntentMenu(() => imageInputRef.current?.click());
  };
  const chooseSlashCommand = () => {
    closeIntentMenu(() => {
      setTextCaretEnd(text.trim() ? `${text} /` : "/");
    });
  };
  const chooseWorkspaceReference = () => {
    closeIntentMenu(() => {
      setTextCaretEnd(text.trim() ? `${text} @` : "@");
    });
  };
  const chooseGoalMode = () => {
    toggleIntentMode("goal");
  };
  const chooseAskWorkflow = () => {
    toggleIntentMode("ask");
  };
  const chooseStepThinking = () => {
    toggleIntentMode("step");
  };
  const effortLevels = asArray(effort?.levels);
  const currentEffort = effort?.current || "auto";
  const hasEffort = Boolean(effort?.supported && effortLevels.length > 0);
  const promptModeLabel = t(promptModeLabelKey(promptMode));
  const choosePromptMode = (mode: PromptMode) => {
    closePromptModeMenu(() => {
      if (mode !== promptMode) onSetPromptMode(mode);
      requestAnimationFrame(() => taRef.current?.focus());
    });
  };
  const chooseEffortLevel = (level: string) => {
    if (disabled || running || effortSaving) return;
    closeMoreMenu(() => {
      if (level !== currentEffort) onSetEffort(level);
      requestAnimationFrame(() => taRef.current?.focus());
    });
  };
  const runActivity = cancelRequested
    ? t(cancelSlow ? "composer.stopWaiting" : "composer.stopping")
    : retry
    ? t("status.retrying", { attempt: retry.attempt, max: retry.max })
    : running && turnStartAt
      ? (() => {
          const elapsedMs = Math.max(0, now - turnStartAt);
          const words = SPINNER_WORDS[locale];
          const word = words[Math.floor(elapsedMs / 3000) % words.length];
          const tok = turnTokens && turnTokens > 0 ? ` · ${fmtTokens(turnTokens)} ${t("status.tokens")}` : "";
          return `${word} · ${fmtElapsed(elapsedMs)}${tok}`;
        })()
      : null;
  const composerMetaClass = [
    "composer-meta",
    hasEffort ? "composer-meta--has-effort" : "composer-meta--no-effort",
    planModeOn || goalModeOn || askWorkflowEnabled || stepThinkingEnabled ? "composer-meta--has-intent-chip" : "composer-meta--no-intent-chip",
  ].join(" ");
  const intentChips = [
    { key: "plan", active: planModeOn, label: t("composer.modePlan"), title: planModeOn ? t("composer.exitPlanTitle") : t("composer.enterPlanTitle"), onClick: () => choosePlanMode(), icon: <List size={14} /> },
    { key: "goal", active: goalModeOn, label: t("composer.modeGoal"), title: goalModeOn ? activeGoal || t("composer.exitGoalTitle") : t("composer.goalModeDesc"), onClick: () => chooseGoalMode(), icon: <Target size={14} /> },
    { key: "ask", active: askWorkflowEnabled, label: t("composer.askWorkflow"), title: t("composer.askWorkflowDesc"), onClick: () => chooseAskWorkflow(), icon: <MessageSquare size={14} /> },
    { key: "step", active: stepThinkingEnabled, label: t("composer.stepThinking"), title: askWorkflowEnabled ? t("composer.stepThinkingNoBrainstormDesc") : t("composer.stepThinkingDesc"), onClick: () => chooseStepThinking(), icon: <Brain size={14} /> },
  ].filter((item) => item.active);
  const composerCardClass = [
    "composer-card",
    composerAutoExpanded ? "composer-card--autosized" : "",
    runActivity ? "composer-card--running" : "",
  ].filter(Boolean).join(" ");

  return (
    <div
      className={`composer-wrap composer-wrap--${uiStyle}${decisionPending ? " composer-wrap--decision-pending" : ""}`}
      style={{ "--wails-drop-target": "drop" } as CSSProperties}
      onDropCapture={onFileDropCapture}
    >
      <RuntimeSwitchBar progress={runtimeSwitch} />
      <AnchoredPopover
        open={intentMenuOpen}
        closing={intentMenuClosing}
        anchorRef={intentMenuAnchorRef}
        onClose={() => closeIntentMenu()}
        className="composer-access-menu composer-intent-menu"
        align="start"
      >
        <div className="composer-access-menu__section">
          <div className="composer-access-menu__label">{t("composer.moreControls")}</div>
          <button
            type="button"
            className="composer-access-menu__item composer-intent-menu__item"
            onClick={chooseFileAttachment}
            disabled={disabled || running}
          >
            <Paperclip size={16} />
            <span className="composer-access-menu__copy">
              <span className="composer-access-menu__title">{t("msg.fileAttachment")}</span>
            </span>
          </button>
          <button
            type="button"
            className="composer-access-menu__item composer-intent-menu__item"
            onClick={chooseImageAttachment}
            disabled={disabled || running}
          >
            <FileImage size={16} />
            <span className="composer-access-menu__copy">
              <span className="composer-access-menu__title">{t("msg.imageAttachment")}</span>
            </span>
          </button>
          <button
            type="button"
            className="composer-access-menu__item composer-intent-menu__item"
            onClick={chooseWorkspaceReference}
            disabled={disabled || running}
          >
            <Search size={16} />
            <span className="composer-access-menu__copy">
              <span className="composer-access-menu__title">@ {t("msg.workspaceReference")}</span>
            </span>
          </button>
          <button
            type="button"
            className="composer-access-menu__item composer-intent-menu__item"
            onClick={chooseSlashCommand}
            disabled={disabled || running}
          >
            <Slash size={16} />
            <span className="composer-access-menu__copy">
              <span className="composer-access-menu__title">/ {t("topicBar.command")}</span>
            </span>
          </button>
          <button
            type="button"
            className="composer-access-menu__item composer-intent-menu__item"
            aria-pressed={completion.enabled}
            onClick={() => setInlineCompletionEnabled(!completion.enabled)}
          >
            <TextCursorInput size={16} />
            <span className="composer-access-menu__copy">
              <span className="composer-access-menu__title">{locale === "zh" ? "离线输入补全" : "Offline inline completion"}</span>
            </span>
            {completion.enabled && <Check size={14} />}
          </button>
        </div>
        <div className="composer-access-menu__section">
          <div className="composer-access-menu__label">{t("composer.intentMenuTitle")}</div>
          <button
            type="button"
            className={`composer-access-menu__item composer-intent-menu__item${planModeOn ? " composer-access-menu__item--active" : ""}`}
            onClick={choosePlanMode}
            disabled={disabled}
            title={planModeOn ? t("composer.exitPlanTitle") : t("composer.enterPlanTitle")}
          >
            <List size={16} />
            <span className="composer-access-menu__copy">
              <span className="composer-access-menu__title">{t("composer.modePlan")}</span>
              <span className="composer-access-menu__desc">{t("composer.planModeDesc")}</span>
            </span>
            <span className={`composer-intent-switch${planModeOn ? " composer-intent-switch--on" : ""}`} aria-hidden="true">
              <span />
            </span>
          </button>
          <button
            type="button"
            className={`composer-access-menu__item composer-intent-menu__item${goalModeOn ? " composer-access-menu__item--active" : ""}`}
            onClick={chooseGoalMode}
            disabled={disabled}
            title={goalModeOn ? activeGoal || t("composer.goalModeActiveDesc") : t("composer.goalModeDesc")}
          >
            <Target size={16} />
            <span className="composer-access-menu__copy">
              <span className="composer-access-menu__title">{t("composer.modeGoal")}</span>
              <span className="composer-access-menu__desc">{goalModeOn ? activeGoal || t("composer.goalModeActiveDesc") : t("composer.goalModeDesc")}</span>
            </span>
            <span className={`composer-intent-switch${goalModeOn ? " composer-intent-switch--on" : ""}`} aria-hidden="true">
              <span />
            </span>
          </button>
          <button
            type="button"
            className={`composer-access-menu__item composer-intent-menu__item${askWorkflowEnabled ? " composer-access-menu__item--active" : ""}`}
            onClick={chooseAskWorkflow}
            disabled={disabled}
            title={t("composer.askWorkflowDesc")}
          >
            <MessageSquare size={16} />
            <span className="composer-access-menu__copy">
              <span className="composer-access-menu__title">{t("composer.askWorkflow")}</span>
              <span className="composer-access-menu__desc">{t("composer.askWorkflowDesc")}</span>
            </span>
            <span className={`composer-intent-switch${askWorkflowEnabled ? " composer-intent-switch--on" : ""}`} aria-hidden="true">
              <span />
            </span>
          </button>
          <button
            type="button"
            className={`composer-access-menu__item composer-intent-menu__item${stepThinkingEnabled ? " composer-access-menu__item--active" : ""}`}
            onClick={chooseStepThinking}
            disabled={disabled}
            title={askWorkflowEnabled ? t("composer.stepThinkingNoBrainstormDesc") : t("composer.stepThinkingDesc")}
          >
            <Brain size={16} />
            <span className="composer-access-menu__copy">
              <span className="composer-access-menu__title">{t("composer.stepThinking")}</span>
              <span className="composer-access-menu__desc">{askWorkflowEnabled ? t("composer.stepThinkingNoBrainstormDesc") : t("composer.stepThinkingDesc")}</span>
            </span>
            <span className={`composer-intent-switch${stepThinkingEnabled ? " composer-intent-switch--on" : ""}`} aria-hidden="true">
              <span />
            </span>
          </button>
        </div>
        {uiStyle === "modern" && promptModes.length > 0 && (
          <div className="composer-access-menu__section">
            <div className="composer-access-menu__label">{t("composer.promptMode.title")}</div>
            {promptModes.map((mode) => (
              <button
                key={mode}
                type="button"
                role="option"
                aria-selected={mode === promptMode}
                className={`composer-access-menu__item${mode === promptMode ? " composer-access-menu__item--active" : ""}`}
                onClick={() => { closeIntentMenu(); choosePromptMode(mode); }}
                disabled={disabled || promptModeLocked}
              >
                <Sparkles size={16} />
                <span className="composer-access-menu__copy"><span className="composer-access-menu__title">{t(promptModeLabelKey(mode))}</span></span>
                {mode === promptMode && <Check size={13} />}
              </button>
            ))}
          </div>
        )}
      </AnchoredPopover>
      {showToolApprovalControls && (
        <AnchoredPopover
          open={approvalMenuOpen && !disabled}
          anchorRef={approvalMenuAnchorRef}
          onClose={() => setApprovalMenuOpen(false)}
          className="composer-access-menu composer-approval-menu"
          align="start"
        >
          <div className="composer-access-menu__section" role="menu" aria-label={t("composer.accessMenuTitle")}>
            {(["ask", "auto", "yolo"] as ToolApprovalMode[]).map((mode) => (
              <button
                key={mode}
                type="button"
                role="menuitemradio"
                aria-checked={toolApprovalMode === mode}
                className={`composer-access-menu__item${toolApprovalMode === mode ? " composer-access-menu__item--active" : ""}`}
                onClick={() => chooseApprovalMode(mode)}
              >
                {mode === "ask" ? <Shield size={16} /> : mode === "auto" ? <ShieldCheck size={16} /> : <ShieldAlert size={16} />}
                <span className="composer-access-menu__copy"><span className="composer-access-menu__title">{mode === "ask" ? t("composer.modeAsk") : mode === "auto" ? t("composer.modeNormal") : t("composer.modeYolo")}</span></span>
                {toolApprovalMode === mode && <Check size={13} />}
              </button>
            ))}
          </div>
        </AnchoredPopover>
      )}
	  {promptModes.length > 0 && <AnchoredPopover
        open={moreMenuOpen && !disabled}
        closing={moreMenuClosing}
        anchorRef={moreMenuAnchorRef}
        onClose={() => closeMoreMenu()}
        className="composer-access-menu composer-more-menu"
        align="end"
      >
        {hasEffort && (
          <div className="composer-access-menu__section">
            <div className="composer-access-menu__label">{t("status.effortTitle")}</div>
            <div className="composer-more-menu__items" role="listbox" aria-label={t("status.effortTitle")}>
              {effortLevels.map((level) => (
                <button
                  key={level}
                  type="button"
                  role="option"
                  aria-selected={level === currentEffort}
                  className={`composer-more-menu__item${level === currentEffort ? " composer-more-menu__item--active" : ""}`}
                  onClick={() => chooseEffortLevel(level)}
                  disabled={disabled || running || effortSaving}
                >
                  <Gauge size={14} />
                  <span>{level === "auto" ? t("status.effortAutomatic") : level === "none" ? t("status.effortOff") : level}</span>
                  {level === currentEffort && <Check size={13} />}
                </button>
              ))}
            </div>
          </div>
        )}
	  </AnchoredPopover>}
      <AnchoredPopover
        open={promptModeMenuOpen && !disabled && !promptModeLocked}
        closing={promptModeMenuClosing}
        anchorRef={promptModeMenuAnchorRef}
        onClose={() => closePromptModeMenu()}
        className="composer-access-menu composer-prompt-mode-menu"
        align="end"
      >
        <div className="composer-access-menu__section">
          <div className="composer-access-menu__label">{t("composer.promptMode.title")}</div>
          <div className="composer-prompt-mode-menu__items" role="listbox" aria-label={t("composer.promptMode.title")}>
            {promptModes.map((mode) => (
              <button
                key={mode}
                type="button"
                role="option"
                aria-selected={mode === promptMode}
                className={`composer-prompt-mode-menu__item${mode === promptMode ? " composer-prompt-mode-menu__item--active" : ""}`}
                onClick={() => choosePromptMode(mode)}
                disabled={disabled || promptModeLocked}
                title={t(promptModeLabelKey(mode))}
              >
                <Sparkles size={14} />
                <span className="composer-prompt-mode-menu__copy">
                  <span>{t(promptModeLabelKey(mode))}</span>
                </span>
                {mode === promptMode && <Check size={13} />}
              </button>
            ))}
          </div>
        </div>
      </AnchoredPopover>
      {menuMode === "slash" && (
        <SlashMenu items={slashMatches} activeIndex={active} onPick={pickCommand} onHover={setActive} />
      )}
      <input
        ref={fileInputRef}
        className="composer-file-input"
        type="file"
        multiple
        onChange={(event) => {
          const files = Array.from(event.currentTarget.files ?? []);
          if (files.length > 0) attachFiles(files);
          event.currentTarget.value = "";
          requestAnimationFrame(() => taRef.current?.focus());
        }}
      />
      <input
        ref={imageInputRef}
        className="composer-file-input"
        type="file"
        accept="image/*"
        multiple
        onChange={(event) => {
          const files = Array.from(event.currentTarget.files ?? []);
          if (files.length > 0) attachFiles(files);
          event.currentTarget.value = "";
          requestAnimationFrame(() => taRef.current?.focus());
        }}
      />
      {menuMode === "slasharg" && argRes && (
        <ArgMenu items={argRes.items} activeIndex={active} onPick={pickArg} onHover={setActive} />
      )}
      {menuMode === "at" && (
        showPastChats ? (
          <div className="slashmenu" role="listbox">
            {loadingPastChats ? (
              <div className="slashmenu__item slashmenu__item--empty">
                <span className="slashmenu__name">正在加载历史会话...</span>
              </div>
            ) : pastChats.length === 0 ? (
              <div className="slashmenu__item slashmenu__item--empty">
                <span className="slashmenu__name">暂无历史会话</span>
              </div>
            ) : (
              <>
                <div className="slashmenu__item slashmenu__item--search" onMouseDown={(ev) => ev.preventDefault()}>
                  <Search size={13} className="filemenu__icon" />
                  <input
                    className="slashmenu__search"
                    type="text"
                    placeholder="搜索历史会话…"
                    value={pastChatQuery}
                    autoFocus
                    onChange={(ev) => {
                      setPastChatQuery(ev.target.value);
                      setActive(0);
                    }}
                    onKeyDown={onPastChatSearchKeyDown}
                  />
                </div>
                {filteredPastChats.length === 0 ? (
                  <div className="slashmenu__item slashmenu__item--empty">
                    <span className="slashmenu__name">没有匹配的历史会话</span>
                  </div>
                ) : (
                  filteredPastChats.map((session, i) => {
                    // PR-C2: hover preview uses only the SessionMeta fields we
                    // already have on hand — no extra PreviewSession call, no
                    // backend round-trip, no read of the full transcript.
                    const turns = typeof session.turns === "number";
                    const ts = session.lastActivityAt || session.modTime || session.createdAt;
                    const preview = truncatePreview(session.preview);
                    const pathText = session.workspaceRoot || session.path;
                    const tooltipLabel =
                      turns || ts || preview || pathText ? (
                        <div className="past-chat-hover">
                          <div className="past-chat-hover__title">{pastChatTitle(session)}</div>
                          {preview && <div className="past-chat-hover__preview">{preview}</div>}
                          {(turns || ts) && (
                            <div className="past-chat-hover__meta">
                              {turns && <span>{session.turns} 轮</span>}
                              {ts && <span>· {fmtSessionTime(ts)}</span>}
                            </div>
                          )}
                          {pathText && <div className="past-chat-hover__path">{pathText}</div>}
                        </div>
                      ) : null;
                    return (
                      <Tooltip key={session.path} block label={tooltipLabel}>
                        <button
                          className={`slashmenu__item ${i === active ? "slashmenu__item--active" : ""}`}
                          onMouseDown={(ev) => {
                            ev.preventDefault();
                            pickSession(session);
                          }}
                          onMouseMove={() => setActive(i)}
                        >
                          <MessageSquare size={13} className="filemenu__icon" />
                          <span className="slashmenu__name slashmenu__name--file">
                            {pastChatTitle(session)}
                            {turns ? ` (${session.turns} 轮)` : ""}
                          </span>
                        </button>
                      </Tooltip>
                    );
                  })
                )}
              </>
            )}
            <button
              className="slashmenu__item slashmenu__item--back"
              onMouseDown={(ev) => {
                ev.preventDefault();
                setPastChatQuery("");
                setShowPastChats(false);
                setActive(0);
              }}
            >
              <span className="slashmenu__name">← 返回文件列表</span>
            </button>
          </div>
        ) : (
          <VirtualMenu
            items={atMenuItems}
            activeIndex={active}
            itemKey={(it) => (it.kind === "pastChats" ? "past:chats" : (it.entry.isDir ? "d:" : "f:") + it.entry.name)}
            renderItem={(it, i) =>
              it.kind === "pastChats" ? (
                <button
                  className={`slashmenu__item${i === active ? " slashmenu__item--active" : ""}`}
                  onMouseDown={(ev) => {
                    ev.preventDefault();
                    void openPastChats();
                  }}
                  onMouseMove={() => setActive(i)}
                >
                  <MessageSquare size={13} className="filemenu__icon" />
                  <span className="slashmenu__name">{PAST_CHATS_MENU_ITEM}</span>
                </button>
              ) : (
                <button
                  role="option"
                  aria-selected={i === active}
                  className={`slashmenu__item ${i === active ? "slashmenu__item--active" : ""}`}
                  onMouseDown={(ev) => {
                    ev.preventDefault();
                    pickEntry(it.entry);
                  }}
                  onMouseMove={() => setActive(i)}
                >
                  {it.entry.isDir ? (
                    <Folder size={13} className="filemenu__icon filemenu__icon--dir" />
                  ) : (
                    <FileText size={13} className="filemenu__icon" />
                  )}
                  <span className="slashmenu__name slashmenu__name--file">
                    {it.entry.name}
                    {it.entry.isDir ? "/" : ""}
                  </span>
                </button>
              )
            }
          />
        )
      )}
      {(attachments.length > 0 || workspaceRefs.length > 0 || sessionRefs.length > 0) && (
        <div className="composer-context" aria-label={t("composer.contextItems")}>
          {sortComposerAttachments(attachments).map((a) => {
            const imageOnly = a.status === "ready" && Boolean(a.previewUrl) && attachments.every((item) => item.status === "ready" && item.previewUrl) && workspaceRefs.length === 0 && sessionRefs.length === 0;
            return (
            <div
              className={`composer-context__item${a.previewUrl ? " composer-context__item--image" : " composer-context__item--attachment"}${a.status !== "ready" ? ` composer-context__item--${a.status}` : ""}${imageOnly ? " composer-context__item--image-only" : ""}`}
              key={a.id}
            >
              <Tooltip label={a.error || a.path || attachmentName(a)}>
                <span className="composer-context__label">
                  {a.status === "pending" ? (
                    <><span className="composer-context__fileicon composer-context__fileicon--pending"><FileText size={20} /></span><span className="composer-context__main"><span className="composer-context__name">{attachmentName(a)}</span><span className="composer-context__meta">{t("common.loading")}</span></span></>
                  ) : a.status === "failed" ? (
                    <><span className="composer-context__fileicon composer-context__fileicon--failed"><X size={18} /></span><span className="composer-context__main"><span className="composer-context__name">{attachmentName(a)}</span><span className="composer-context__meta">{a.error || t("composer.attachImageFailed")}</span></span></>
                  ) : a.previewUrl ? (
                    <span className="composer-context__thumb">
                      <img src={a.previewUrl} alt="" draggable={false} />
                    </span>
                  ) : (
                    <>
                      <span className="composer-context__fileicon">
                        <FileText size={20} />
                      </span>
                      <span className="composer-context__main">
                        <span className="composer-context__name">{attachmentName(a)}</span>
                        <span className="composer-context__meta">{attachmentExt(attachmentName(a)) || t("msg.fileAttachment")}</span>
                      </span>
                    </>
                  )}
                </span>
              </Tooltip>
              {a.status === "failed" && (
                <button className="composer-context__retry" type="button" onClick={() => retryAttachment(a)} aria-label={t("composer.retryAttachment")}><RefreshCw size={13} /></button>
              )}
              <Tooltip label={t("composer.removeImage")} className="composer-context__remove-trigger">
                <button
                  className="composer-context__remove"
                  type="button"
                  onClick={() => removeAttachment(a.id)}
                >
                  <X size={14} />
                </button>
              </Tooltip>
            </div>
            );
          })}
          {workspaceRefs.map((ref) => (
            <div
              className={`composer-context__item composer-context__item--workspace${ref.isDir ? " composer-context__item--folder" : " composer-context__item--file"}`}
              key={workspaceReferenceKey(ref)}
            >
              <Tooltip label={formatWorkspaceReference(ref.path, ref.isDir)}>
                <span className="composer-context__label">
                  {ref.isDir ? <Folder size={15} /> : <FileText size={15} />}
                  <span>{ref.isDir ? `${baseName(ref.path)}/` : baseName(ref.path)}</span>
                </span>
              </Tooltip>
              <Tooltip label={t("composer.removeReference")} className="composer-context__remove-trigger">
                <button
                  className="composer-context__remove"
                  type="button"
                  onClick={() => removeWorkspaceReference(ref)}
                >
                  <X size={13} />
                </button>
              </Tooltip>
            </div>
          ))}
          {sessionRefs.map((ref) => (
            <div
              className="composer-context__item composer-context__item--session"
              key={ref.path}
            >
              <Tooltip label={ref.preview || ref.title}>
                <span className="composer-context__label">
                  <MessageSquare size={15} />
                  <span>
                    {ref.title}
                    {typeof ref.turns === "number" ? ` (${ref.turns} 轮)` : ""}
                  </span>
                </span>
              </Tooltip>
              <Tooltip label={t("composer.removeSessionReference")}>
                <button
                  type="button"
                  onClick={() => removeSessionRef(ref.path)}
                >
                  <X size={13} />
                </button>
              </Tooltip>
            </div>
          ))}
        </div>
      )}
      <div
        className={composerCardClass}
      >
        <div
          className={`composer${dragOver ? " composer--dragover" : ""}${disabled ? " composer--disabled" : ""}${shellModeActive ? " composer--shell" : ""}`}
          style={{ position: "relative" }}
          onClick={focusComposerSurface}
          onDrop={onDrop}
          onDragOver={onDragOver}
          onDragLeave={onDragLeave}
        >
          <span className="composer__caret">{shellModeActive ? "$" : "›"}</span>
          <textarea
            ref={taRef}
            className="composer__input"
            {...completion.aria}
            value={text}
            onChange={(e) => {
              setText(e.target.value);
              if (!composingRef.current) completion.request(e.currentTarget, e.nativeEvent);
              if (composerPrompt) setComposerPrompt(null);
            }}
            onSelect={rememberCaret}
            onClick={rememberCaret}
            onKeyUp={rememberCaret}
            onFocus={rememberCaret}
            onBlur={completion.dismiss}
            onPaste={onPaste}
            onKeyDown={onKeyDown}
            onCompositionStart={() => {
              composingRef.current = true;
              completion.dismiss();
            }}
            onCompositionEnd={(e) => {
              composingRef.current = false;
              lastCompositionEndAt.current = Date.now();
              completion.request(e.currentTarget);
            }}
            style={textareaStyle}
            placeholder={modelUnavailable ? t("composer.chooseModel") : disabled ? t("common.loading") : goalModeOn && !activeGoal ? t("composer.goalInputPlaceholder") : t("composer.placeholder")}
            rows={1}
            disabled={disabled}
          />
          {completion.overlay}
          {composerPrompt && (
            <span className="composer__prompt" role="status">
              {composerPrompt}
            </span>
          )}
        </div>
        <div className={`${composerMetaClass}${uiStyle === "modern" ? " composer-meta--modern" : " composer-meta--classic"}`}>
          <div className="composer-meta__params">
            <div className="composer-meta__control composer-meta__control--intent">
              <Tooltip label={t("composer.intentMenuTitle")} disabled={intentMenuOpen || intentMenuClosing}>
                <button
                  ref={intentMenuAnchorRef}
                  type="button"
                  className={`composer-action-trigger${intentMenuOpen || intentMenuClosing ? " composer-action-trigger--open" : ""}`}
                  onClick={() => (intentMenuOpen || intentMenuClosing ? closeIntentMenu() : openIntentMenu())}
                  disabled={disabled}
                  aria-haspopup="menu"
                  aria-expanded={intentMenuOpen && !intentMenuClosing}
                  aria-label={t("composer.intentMenuTitle")}
                  title={intentMenuOpen || intentMenuClosing ? undefined : t("composer.intentMenuTitle")}
                >
                <Plus size={18} />
                </button>
              </Tooltip>
            </div>
            {showToolApprovalControls && uiStyle === "modern" && <div className="composer-meta__control composer-meta__control--approval composer-meta__control--approval-modern">
              <button
                ref={approvalMenuAnchorRef}
                type="button"
                className={`composer-modern-access${approvalMenuOpen ? " composer-modern-access--open" : ""}`}
                onClick={() => setApprovalMenuOpen((open) => !open)}
                disabled={disabled}
                aria-haspopup="menu"
                aria-expanded={approvalMenuOpen}
                aria-label={t("composer.accessMenuTitle")}
                title={t("composer.accessMenuTitle")}
              >
                {toolApprovalMode === "ask" ? <Shield size={15} /> : toolApprovalMode === "auto" ? <ShieldCheck size={15} /> : <ShieldAlert size={15} />}
                <span>{toolApprovalMode === "ask" ? t("composer.modeAsk") : toolApprovalMode === "auto" ? t("composer.modeNormal") : t("composer.modeYolo")}</span>
                <ChevronDown size={12} />
              </button>
            </div>}
            {showToolApprovalControls && uiStyle === "classic" && <div className="composer-meta__control composer-meta__control--approval">
              <div className="composer-modebar composer-modebar--approval composer-approval-full" data-mode={toolApprovalMode} title={t("composer.accessMenuTitle")}>
                <span className="composer-modebar__thumb" aria-hidden="true" />
                <button
                  type="button"
                  className={`composer-modebar__item composer-modebar__item--ask${toolApprovalMode === "ask" ? " composer-modebar__item--active" : ""}`}
                  onClick={() => chooseApprovalMode("ask")}
                  disabled={disabled}
                  aria-pressed={toolApprovalMode === "ask"}
                  title={t("composer.accessAskTitle")}
                >
                  <Shield size={14} />
                  <span>{t("composer.modeAsk")}</span>
                </button>
                <button
                  type="button"
                  className={`composer-modebar__item composer-modebar__item--auto${toolApprovalMode === "auto" ? " composer-modebar__item--active" : ""}`}
                  onClick={() => chooseApprovalMode("auto")}
                  disabled={disabled}
                  aria-pressed={toolApprovalMode === "auto"}
                  title={t("composer.accessAutoTitle")}
                >
                  <ShieldCheck size={14} />
                  <span>{t("composer.modeNormal")}</span>
                </button>
                <button
                  type="button"
                  className={`composer-modebar__item composer-modebar__item--yolo${toolApprovalMode === "yolo" ? " composer-modebar__item--active" : ""}`}
                  onClick={() => chooseApprovalMode("yolo")}
                  disabled={disabled}
                  aria-pressed={toolApprovalMode === "yolo"}
                  title={t("composer.accessYoloTitle")}
                >
                  <ShieldAlert size={14} />
                  <span>{t("composer.modeYolo")}</span>
                </button>
              </div>
              <button
                ref={approvalMenuAnchorRef}
                type="button"
                className={`composer-approval-compact composer-approval-compact--${toolApprovalMode}${approvalMenuOpen ? " composer-approval-compact--open" : ""}`}
                onClick={() => setApprovalMenuOpen((open) => !open)}
                disabled={disabled}
                aria-haspopup="menu"
                aria-expanded={approvalMenuOpen}
                aria-label={t("composer.accessMenuTitle")}
                title={t("composer.accessMenuTitle")}
              >
                {toolApprovalMode === "ask" ? <Shield size={16} /> : toolApprovalMode === "auto" ? <ShieldCheck size={16} /> : <ShieldAlert size={16} />}
              </button>
            </div>}
            {uiStyle === "classic" && <div className="composer-meta__control composer-meta__control--model">
              <ModelSwitcher label={modelLabel} tabId={tabId} onPick={onSwitchModel} />
            </div>}
            {uiStyle === "classic" && hasEffort && (
              <div className="composer-meta__control composer-meta__control--effort">
                <EffortSwitcher onRefresh={onRefreshEffort} effort={effort} disabled={Boolean(disabled)} saving={effortSaving} running={running} onPick={onSetEffort} />
              </div>
            )}
            {uiStyle === "classic" && intentChips.length > 0 && (
              <div className="composer-meta__control composer-meta__control--intent-chips">
                {intentChips.map((chip) => (
                  <Tooltip key={chip.key} label={chip.title}>
                    <button
                      type="button"
                      className={`composer-mode-chip composer-mode-chip--${chip.key}`}
                      onClick={chip.onClick}
                      disabled={disabled}
                      title={chip.title}
                      aria-label={chip.title}
                    >
                      <span className="composer-mode-chip__icon composer-mode-chip__icon--mode" aria-hidden="true">
                        {chip.icon}
                      </span>
                      <span className="composer-mode-chip__icon composer-mode-chip__icon--dismiss" aria-hidden="true">
                        <X size={11} />
                      </span>
                      <span className="composer-mode-chip__label">{chip.label}</span>
                    </button>
                  </Tooltip>
                ))}
              </div>
            )}
            {uiStyle === "classic" && hasEffort && (
              <div className="composer-meta__control composer-meta__control--more">
                <Tooltip label={t("composer.moreControls")} disabled={moreMenuOpen || moreMenuClosing}>
                  <button
                    ref={moreMenuAnchorRef}
                    type="button"
                    className={`composer-more-trigger${moreMenuOpen || moreMenuClosing ? " composer-more-trigger--open" : ""}`}
                    onClick={() => (moreMenuOpen || moreMenuClosing ? closeMoreMenu() : openMoreMenu())}
                    disabled={disabled}
                    aria-haspopup="menu"
                    aria-expanded={moreMenuOpen && !moreMenuClosing}
                    aria-label={t("composer.moreControls")}
                    title={moreMenuOpen || moreMenuClosing ? undefined : t("composer.moreControls")}
                  >
                    <MoreHorizontal size={16} />
                    <span>{t("topicBar.more")}</span>
                  </button>
                </Tooltip>
              </div>
            )}
          </div>
        </div>
        {uiStyle === "modern" && (
          <div className="composer-modern-status" role="status" aria-live="polite">
            {runActivity && <span className="composer-modern-status__text" tabIndex={0} title={runActivity}>{runActivity}</span>}
          </div>
        )}
        <div className={`composer-card__actions${uiStyle === "modern" ? " composer-card__actions--modern" : " composer-card__actions--classic"}`}>
          {uiStyle === "modern" && <div className="composer-modern-parameters">
            <div className="composer-modern-parameter composer-modern-parameter--effort">
              <EffortSwitcher onRefresh={onRefreshEffort} effort={effort} disabled={Boolean(disabled)} saving={effortSaving} running={running} onPick={onSetEffort} showDefault />
            </div>
            <div className="composer-modern-parameter composer-modern-parameter--model">
              <ModelSwitcher label={modelLabel} tabId={tabId} onPick={onSwitchModel} showTooltip />
            </div>
          </div>}
		  {uiStyle === "classic" && promptModes.length > 0 && <div className="composer-enhanced">
            <Tooltip label={promptModeLabel}>
              <button
                ref={promptModeMenuAnchorRef}
                type="button"
                className={`composer-enhanced__button composer-enhanced__button--${promptMode}${promptModeMenuOpen || promptModeMenuClosing ? " composer-enhanced__button--open" : ""}${promptModeSwitching ? " composer-enhanced__button--switching" : ""}`}
                onClick={() => (promptModeMenuOpen || promptModeMenuClosing ? closePromptModeMenu() : openPromptModeMenu())}
                disabled={disabled || promptModeLocked}
                aria-haspopup="listbox"
                aria-expanded={promptModeMenuOpen && !promptModeMenuClosing}
                aria-busy={promptModeSwitching}
                aria-label={`${t("composer.promptMode.title")}: ${promptModeLabel}`}
              >
                <Sparkles size={14} />
                <span>{promptModeLabel}</span>
                <ChevronDown size={13} />
              </button>
            </Tooltip>
		  </div>}
          {runActivity ? (
            <div className="composer-runstatus" role={uiStyle === "classic" ? "status" : undefined} aria-live={uiStyle === "classic" ? "polite" : undefined}>
              <Tooltip label={paused ? t("composer.resume") : t("composer.pause")}>
                <button className="composer-runstatus__pause" type="button" onClick={onTogglePause} disabled={!onTogglePause} aria-label={paused ? t("composer.resume") : t("composer.pause")}>
                  {paused ? <Play size={14} strokeWidth={uiStyle === "modern" ? 1.7 : 2.2} /> : <Pause size={15} strokeWidth={uiStyle === "modern" ? 1.7 : 2.2} />}
                </button>
              </Tooltip>
              {uiStyle === "classic" && <>
                <span className="composer-runstatus__dot" />
                <span className="composer-runstatus__text">{runActivity}</span>
              </>}
              <Tooltip label={t(cancelSlow ? "composer.stopRetry" : "composer.stop")}>
                <button
                  className={`composer-runstatus__primary composer-runstatus__primary--stop${cancelRequested ? " composer-runstatus__primary--stopping" : ""}`}
                  type="button"
                  onClick={handleCancel}
                  disabled={cancelRequested && !cancelSlow}
                  aria-label={t(cancelSlow ? "composer.stopRetry" : "composer.stop")}
                  aria-busy={cancelRequested}
                >
                  <span className="composer-runstatus__primary-icon" aria-hidden="true">
                    <Square size={11} fill="currentColor" strokeWidth={1.8} />
                  </span>
                </button>
              </Tooltip>
            </div>
          ) : (
            <>
              <Tooltip label={t(promptModeSwitching ? "runtimeSwitch.switching" : "composer.send")}>
                <button
                  className="composer__btn composer__btn--send"
                  type="button"
                  aria-label={t("composer.send")}
                  onClick={() => void submit()}
                  disabled={submitting || promptModeSwitching || pendingPaste > 0 || (!hasSendableContent && !(goalModeOn && !activeGoal)) || disabled}
                >
                  <ArrowUp size={16} />
                </button>
              </Tooltip>
            </>
          )}
        </div>
      </div>
    </div>
  );
}
