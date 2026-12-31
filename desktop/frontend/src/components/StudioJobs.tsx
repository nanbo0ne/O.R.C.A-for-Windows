import { exitDelay } from "../lib/windowsMotion";
import { useDeferredClose } from "../lib/useMountTransition";
import { MotionChat } from "./MotionChat";
import { useCallback, useEffect, useId, useLayoutEffect, useRef, useState, type KeyboardEvent } from "react";
import { createPortal } from "react-dom";
import {
  ArrowUpRight, Ban, CheckCircle2, CircleAlert, ClockAlert, LoaderCircle,
  RefreshCw, Square, SquareTerminal, Timer, X,
} from "lucide-react";
import { useI18n, type Locale } from "../lib/i18n";
import {
  onStudioJobsChanged, readStudioBackgroundTimeout, saveStudioBackgroundTimeout,
  studioJobError, studioJobKey, studioJobRequest, StudioJobsIndex,
  type StudioJobError, type StudioJobPreview, type StudioJobSource, type StudioJobView,
} from "../lib/studioJobs";
import "./StudioJobs.css";

interface StudioJobsProps {
  tabs: { id: string; title: string }[];
  activeTabId: string;
  onActivateTab: (id: string) => void;
  onOpenChange?: (open: boolean) => void;
}

const copy = {
  zh: {
    title: "后台任务", running: "运行中", done: "已完成", failed: "失败", timed_out: "已超时", killed: "已停止",
    limit: "新命令时限", limitHint: "仅对之后启动的后台命令生效，不影响当前任务",
    limits: ["15 分钟", "30 分钟", "1 小时", "2 小时（默认）", "4 小时", "8 小时", "24 小时"],
    customLimit: (value: number) => `自定义：${value} 秒`, loadingLimit: "读取中…", savingLimit: "保存中…",
    limitReadError: "无法读取时限", limitSaveError: "未能保存时限", retry: "重试",
    loading: "正在读取任务…", empty: "暂无后台任务", refresh: "刷新任务", close: "关闭",
    current: "当前会话", untitled: "未命名会话", jump: "转到会话", job: "任务", exit: "退出码",
    stop: "停止任务", stopping: "正在停止…", disable: "仅取消自动继续", disabling: "正在取消…",
    disableHint: "取消这批任务的自动继续，保留运行中的进程",
    output: "查看输出", hide: "收起输出", reading: "正在读取输出…", noOutput: "暂无输出", truncated: "输出已截断",
    unavailable: "任务已结束或来源会话已失效", timeout: "请求超时，请刷新确认状态",
    listError: "无法读取任务列表", outputError: "无法读取输出", actionError: "操作失败，请刷新确认状态",
  },
  en: {
    title: "Background jobs", running: "Running", done: "Completed", failed: "Failed", timed_out: "Timed out", killed: "Stopped",
    limit: "New command time limit", limitHint: "Only applies to future background commands. Running jobs are unaffected.",
    limits: ["15 min", "30 min", "1 hour", "2 hours (default)", "4 hours", "8 hours", "24 hours"],
    customLimit: (value: number) => `Custom: ${value} s`, loadingLimit: "Loading…", savingLimit: "Saving…",
    limitReadError: "Could not load time limit", limitSaveError: "Could not save time limit", retry: "Retry",
    loading: "Loading jobs…", empty: "No background jobs", refresh: "Refresh jobs", close: "Close",
    current: "Current conversation", untitled: "Untitled conversation", jump: "Go to conversation", job: "Job", exit: "Exit code",
    stop: "Stop job", stopping: "Stopping…", disable: "Cancel auto-resume only", disabling: "Canceling…",
    disableHint: "Cancel auto-resume for this batch without stopping its processes",
    output: "View output", hide: "Hide output", reading: "Loading output…", noOutput: "No output yet", truncated: "Output truncated",
    unavailable: "Job finished or conversation no longer available", timeout: "Request timed out. Refresh to check the status.",
    listError: "Could not load jobs", outputError: "Could not load output", actionError: "Action failed. Refresh to check the status.",
  },
};

const timeLimits = [900, 1800, 3600, 7200, 14400, 28800, 86400];

function NewCommandLimit() {
  const { locale } = useI18n();
  const t = copy[locale];
  const id = useId();
  const row = useRef<HTMLDivElement>(null);
  const [seconds, setSeconds] = useState<number>();
  const [state, setState] = useState<"loading" | "ready" | "saving" | "readError" | "saveError">("loading");

  useEffect(() => {
    if (state !== "loading") return;
    const controller = new AbortController();
    const { signal } = controller;
    void readStudioBackgroundTimeout(signal).then(value => {
      if (signal.aborted) return;
      setSeconds(value);
      setState("ready");
    }, () => { if (!signal.aborted) setState("readError"); });
    return () => controller.abort();
  }, [state]);

  // Retry disappears during the read. Restore focus only if it stayed here.
  useLayoutEffect(() => {
    const field = row.current!;
    if (field === document.activeElement) field.querySelector<HTMLElement>("select:enabled, button")?.focus();
  }, [state]);

  const saving = state === "saving";
  const failed = state === "readError";
  async function change(value: number) {
    if (seconds == null || saving || seconds === value || !timeLimits.includes(value)) return;
    setState("saving");
    try {
      await saveStudioBackgroundTimeout(value);
      setSeconds(value);
      setState("ready");
    } catch {
      setState("saveError");
    }
  }

  return <div ref={row} tabIndex={-1} className="studio-jobs__limit">
    <label htmlFor={id} title={t.limitHint}><Timer size={14} aria-hidden />{t.limit}</label>
    <select id={id} value={seconds ?? ""} title={t.limitHint} aria-description={t.limitHint}
      disabled={seconds == null} aria-disabled={saving || seconds == null} aria-busy={state === "loading" || saving}
      onKeyDown={e => { if (saving && e.key !== "Tab" && e.key !== "Escape") e.preventDefault(); }}
      onChange={e => void change(Number(e.currentTarget.value))}>
      {seconds == null && <option value="">{failed ? "-" : t.loadingLimit}</option>}
      {seconds != null && !timeLimits.includes(seconds) && <option value={seconds}>{t.customLimit(seconds)}</option>}
      {timeLimits.map((value, i) => <option key={value} value={value}>{t.limits[i]}</option>)}
    </select>
    {saving && <span role="status">{t.savingLimit}</span>}
    {(failed || state === "saveError") && <span className="studio-jobs__error" role="alert">
      <CircleAlert size={14} aria-hidden />{failed ? t.limitReadError : t.limitSaveError}
      {failed && <button type="button" onClick={() => { row.current?.focus(); setState("loading"); }}>
        <RefreshCw size={14} aria-hidden />{t.retry}
      </button>}
    </span>}
  </div>;
}

function Failure({ error, fallback }: { error: StudioJobError; fallback: string }) {
  const { locale } = useI18n();
  return <div className="studio-jobs__error" role="alert">
    <CircleAlert size={14} aria-hidden />{error === "failed" ? fallback : copy[locale][error]}
  </div>;
}

function JobOutput({ tabId, job, id }: { tabId: string; job: StudioJobView; id: string }) {
  const { locale } = useI18n();
  const t = copy[locale];
  const [result, setResult] = useState<StudioJobPreview | StudioJobError>();
  useEffect(() => {
    let current = true;
    setResult(undefined);
    void studioJobRequest(app => app.StudioJobOutput(tabId, job.id)).then(
      value => { if (current) setResult(value ?? "unavailable"); },
      error => { if (current) setResult(studioJobError(error)); },
    );
    return () => { current = false; };
  }, [tabId, job]);

  return <div id={id} className="studio-jobs__output" aria-busy={!result}>
    {!result ? <span role="status">{t.reading}</span>
      : typeof result === "string" ? <Failure error={result} fallback={t.outputError} />
      : <>
        {result.truncated && !job.truncated && <span className="studio-jobs__warning">{t.truncated}</span>}
        {result.output ? <pre tabIndex={0} dir="auto">{result.output}</pre> : <span>{t.noOutput}</span>}
      </>}
  </div>;
}

function startTime(ms: number, locale: Locale) {
  return new Date(ms).toLocaleString(locale === "zh" ? "zh-CN" : "en-US", {
    month: "short", day: "numeric", hour: "2-digit", minute: "2-digit", second: "2-digit", hour12: false,
  });
}

const statusIcon = { running: LoaderCircle, done: CheckCircle2, failed: CircleAlert, timed_out: ClockAlert, killed: Ban };

function JobRow({ tabId, job, source, index, expanded, toggle }: {
  tabId: string;
  job: StudioJobView;
  source: StudioJobSource;
  index: StudioJobsIndex;
  expanded: boolean;
  toggle: () => void;
}) {
  const { locale } = useI18n();
  const t = copy[locale];
  const outputId = useId();
  const Icon = statusIcon[job.status] ?? CircleAlert;
  const pending = source.action?.jobId === job.id ? source.action.kind : undefined;
  const busy = source.loading || !!source.action;
  return <li className="studio-jobs__job" aria-busy={!!pending}>
    <div className="studio-jobs__summary">
      <strong dir="auto">{job.label || job.kind || t.job}</strong>
      <span className="studio-jobs__status" data-status={job.status}>
        <Icon size={14} aria-hidden />{t[job.status] ?? job.status}
      </span>
    </div>
    <div className="studio-jobs__meta">
      <bdi>{job.id}</bdi>
      {job.startedAt > 0 && <span>{startTime(job.startedAt, locale)}</span>}
      {job.exitCode != null && <span>{t.exit} {job.exitCode}</span>}
      {job.truncated && <span className="studio-jobs__warning">{t.truncated}</span>}
    </div>
    <div className="studio-jobs__actions">
      <button type="button" disabled={source.loading && !expanded}
        aria-expanded={expanded} aria-controls={expanded ? outputId : undefined} onClick={toggle}>
        <SquareTerminal size={14} aria-hidden />{expanded ? t.hide : t.output}
      </button>
      {job.autoResume && <button type="button" disabled={busy} title={t.disableHint} aria-description={t.disableHint}
        onClick={() => void index.act(tabId, job, "disable")}>
        <Ban size={14} aria-hidden />{pending === "disable" ? t.disabling : t.disable}
      </button>}
      {job.status === "running" && <button type="button" disabled={busy} className="studio-jobs__stop"
        onClick={() => void index.act(tabId, job, "stop")}>
        <Square size={12} aria-hidden />{pending === "stop" ? t.stopping : t.stop}
      </button>}
    </div>
    <MotionChat open={expanded}>{() => <JobOutput tabId={tabId} job={job} id={outputId} />}</MotionChat>
  </li>;
}

interface DialogProps extends StudioJobsProps {
  index: StudioJobsIndex;
  sources: ReadonlyMap<string, StudioJobSource>;
  onDismiss: () => void;
}

function dialogKeyDown(event: KeyboardEvent<HTMLDialogElement>) {
  event.stopPropagation();
  if (event.key !== "Tab") return;
  // Native dialogs can still tab out into the browser chrome.
  const items = event.currentTarget.querySelectorAll<HTMLElement>('button:enabled, select:enabled, [tabindex="0"], [tabindex="-1"]:focus');
  const first = items[0], last = items[items.length - 1];
  if (event.target === event.currentTarget || event.target === (event.shiftKey ? first : last)) {
    event.preventDefault();
    (event.shiftKey ? last : first).focus();
  }
}

function JobsDialog({ tabs, activeTabId, onActivateTab, sources, index, onDismiss: finish }: DialogProps) {
  const { status: dialogPhase, requestClose: onDismiss } = useDeferredClose(finish, exitDelay());
  const { locale } = useI18n();
  const t = copy[locale];
  const dialog = useRef<HTMLDialogElement>(null);
  const titleId = useId();
  const [expanded, setExpanded] = useState<{ tabId: string; key: string }>();
  const loading = Array.from(sources.values()).some(source => source.loading);

  useLayoutEffect(() => {
    const panel = dialog.current!;
    panel.showModal();
    return () => panel.close();
  }, []);

  useLayoutEffect(() => {
    // A job event can remove or disable the focused action mid-keystroke.
    const panel = dialog.current!;
    const focused = document.activeElement;
    if (panel.open && (!panel.contains(focused) || focused?.matches(":disabled"))) {
      panel.focus({ preventScroll: true });
    }
  }, [sources, tabs]);

  useLayoutEffect(() => {
    if (!expanded) return;
    const { tabId, key } = expanded;
    if (!sources.get(tabId)?.jobs.some(job => studioJobKey(tabId, job) === key)) setExpanded(undefined);
  }, [expanded, sources]);

  const groups = tabs.flatMap(tab => {
    const source = sources.get(tab.id);
    if (!source || (!source.jobs.length && !source.error && !source.actionError)) return [];
    const title = tab.title.trim() || t.untitled;
    const duplicate = tabs.some(other => other.id !== tab.id && (other.title.trim() || t.untitled) === title);
    const display = duplicate ? title + " (" + tab.id + ")" : title;
    const jobs = [...source.jobs].sort((a, b) =>
      Number(b.status === "running") - Number(a.status === "running") || b.startedAt - a.startedAt);
    return <section key={tab.id} className="studio-jobs__source" aria-label={display} aria-busy={source.loading}>
      <div className="studio-jobs__heading">
        <button type="button" title={t.jump + ": " + display} aria-label={t.jump + ": " + display}
          onClick={() => { onDismiss(); onActivateTab(tab.id); }}>
          <bdi>{display}</bdi><ArrowUpRight size={14} aria-hidden />
        </button>
        {activeTabId === tab.id && <span>{t.current}</span>}
      </div>
      {source.error && <Failure error={source.error} fallback={t.listError} />}
      {source.actionError && <Failure error={source.actionError} fallback={t.actionError} />}
      {jobs.length > 0 && <ul>{jobs.map(job => {
        const key = studioJobKey(tab.id, job);
        const visible = expanded?.key === key;
        return <JobRow key={key} tabId={tab.id} job={job} source={source} index={index}
          expanded={visible} toggle={() => setExpanded(visible ? undefined : { tabId: tab.id, key })} />;
      })}</ul>}
    </section>;
  });

  return createPortal(
    <dialog data-state={dialogPhase} ref={dialog} className="studio-jobs" aria-labelledby={titleId} aria-modal="true"
      onCancel={e => { e.preventDefault(); onDismiss(); }}
      onClose={e => { if (!e.currentTarget.open) onDismiss(); }}
      onKeyDown={dialogKeyDown}
      onClick={e => { if (e.target === e.currentTarget) onDismiss(); }}>
      <div className="studio-jobs__panel">
        <header>
          <h2 id={titleId}>{t.title}</h2>
          <button type="button" aria-label={t.refresh} title={t.refresh} disabled={loading} onClick={() => index.refreshAll()}>
            <RefreshCw size={15} aria-hidden />
          </button>
          <button type="button" aria-label={t.close} title={t.close} onClick={onDismiss}><X size={16} aria-hidden /></button>
        </header>
        <div className="studio-jobs__body" aria-busy={loading}>
          <NewCommandLimit />
          {groups.length ? groups : <div className="studio-jobs__empty" role="status">{loading ? t.loading : t.empty}</div>}
        </div>
      </div>
    </dialog>,
    document.body,
  );
}

export function StudioJobs({ tabs, activeTabId, onActivateTab, onOpenChange }: StudioJobsProps) {
  const [open, setOpen] = useState(false);
  const [sources, setSources] = useState<ReadonlyMap<string, StudioJobSource>>(new Map());
  const [index] = useState(() => new StudioJobsIndex(setSources));

  // Hide the native browser before showing the dialog. Callback identity can
  // change on a parent render; only an actual dismissal or unmount releases it.
  const notify = useRef(onOpenChange);
  useLayoutEffect(() => { notify.current = onOpenChange; }, [onOpenChange]);
  useLayoutEffect(() => () => {
    index.clear();
    notify.current?.(false);
  }, [index]);
  const changeOpen = useCallback((next: boolean) => {
    if (next === open) return;
    notify.current?.(next);
    setOpen(next);
  }, [open]);

  useEffect(() => {
    const show = () => changeOpen(true);
    window.addEventListener("orca:open-jobs", show);
    return () => window.removeEventListener("orca:open-jobs", show);
  }, [changeOpen]);

  useLayoutEffect(() => {
    const off = onStudioJobsChanged(tabId => void index.refresh(tabId));
    if (open) index.refreshAll();
    return off;
  }, [index, open]);
  useLayoutEffect(() => index.setTabs(tabs), [index, tabs]);

  return <>
    {open && <JobsDialog tabs={tabs} activeTabId={activeTabId} onActivateTab={onActivateTab}
      index={index} sources={sources} onDismiss={() => changeOpen(false)} />}
  </>;
}
