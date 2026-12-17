import { useEffect, useRef, useState, type ReactNode } from "react";
import { Activity, Database, Download, Gauge, RefreshCw, ShieldAlert, Wallet } from "lucide-react";
import { AnchoredPopover } from "./AnchoredPopover";
import { useI18n } from "../lib/i18n";
import { formatCny, sessionMetrics, occupancy, receiptCoverage } from "../lib/sessionMetrics";
import { app, type WhaleStackSessionCostView } from "../lib/bridge";
import type { BalanceInfo, CollaborationMode, ContextInfo, JobView, ToolApprovalMode, UpdateInfo, WireUsage } from "../lib/types";

function seconds(ms?: number | null) {
  if (ms == null || !Number.isFinite(ms) || ms < 0) return "-";
  return ms > 0 && ms < 10 ? "<0.01 s" : (ms / 1000).toLocaleString(undefined, {maximumFractionDigits: 2}) + " s";
}

function compact(n: number) {
  if (n < 1000) return n.toString();
  return n >= 1000000 ? +(n / 1000000).toFixed(2) + "M" : +(n / 1000).toFixed(1) + "K";
}

export function StatPopover({ name, icon, summary, title, value, children, onOpen, tone = "" }: {
  name: string;
  icon: ReactNode;
  summary: ReactNode;
  title: string;
  value?: string;
  children: ReactNode;
  onOpen?: () => void;
  tone?: string;
}) {
  const ref = useRef<HTMLButtonElement>(null);
  const [open, setOpen] = useState(false);
  return <>
    <button ref={ref} type="button" aria-expanded={open} aria-haspopup="dialog" title={title}
      className={`session-rail__pill session-rail__pill--${name} ${tone}`}
      onClick={() => { if (!open) onOpen?.(); setOpen(!open); }}>
      {icon}{summary}
    </button>
    <AnchoredPopover anchorRef={ref} open={open} onClose={() => setOpen(false)} align="center" className="session-rail__popover">
      <section role="dialog" aria-label={title}>
        <header>{icon}<strong>{title}</strong><span>{value}</span></header>
        <dl>{children}</dl>
      </section>
    </AnchoredPopover>
  </>;
}

export function StatLine({ title, value, note }: { title: string; value: ReactNode; note?: string }) {
  return <><dt>{title}{note && <small>{note}</small>}</dt><dd>{value}</dd></>;
}

function currencySymbol(currency?: string): string | null {
  const value = currency?.trim();
  if (!value) return null;
  if (/^(cny|rmb|yuan|¥|￥)$/i.test(value)) return "¥";
  if (/^(usd|dollar|\$)$/i.test(value)) return "$";
  if (/^(eur|euro|€)$/i.test(value)) return "€";
  if (/^(gbp|pound|£)$/i.test(value)) return "£";
  return value;
}


function RelayWallet({ tabId, requests, historyGap, running }: { tabId: string; requests: number; historyGap: boolean; running: boolean }) {
  const { t } = useI18n();
  const [bill, setBill] = useState<WhaleStackSessionCostView>();
  const [failed, setFailed] = useState(false);
  const fetchRef = useRef<() => void>(() => {});
  const active = useRef(running);
  active.current = running;

  useEffect(() => {
    let alive = true;
    let revision = 0;
    let busy = false;
    let queued = false;
    let timer: number | undefined;
    let last = 0;

    const refresh = async () => {
      if (!alive || document.hidden) return;
      if (busy) { queued = true; return; }
      window.clearTimeout(timer);
      busy = true;
      const start = revision;
      let interval = 45_000;
      try {
        const result = await app.WhaleStackSessionCost?.(tabId);
        if (!alive || start !== revision) return;
        if (result?.tabId !== tabId || !result.sessionId || result.currency !== "CNY" || result.scope !== "tracked_requests") {
          setBill(undefined);
          setFailed(true);
          return;
        }
        setBill(result);
        setFailed(!result.wallet?.supported);
        if (result.pendingRequests || result.reconcileRequests) interval = 5_000;
      } catch {
        if (alive && start === revision) { setBill(undefined); setFailed(true); }
      } finally {
        if (alive && start === revision) {
          last = Date.now();
          busy = false;
          timer = window.setTimeout(refresh, queued ? 120 : active.current ? 3_000 : interval);
          queued = false;
        }
      }
    };
    const identityChanged = () => {
      revision++;
      busy = queued = false;
      setBill(undefined);
      setFailed(false);
      void refresh();
    };
    const resume = () => { if (Date.now() - last > 2_000) void refresh(); };
    fetchRef.current = refresh;
    window.addEventListener("orca:whalestack-signed-in", identityChanged);
    document.addEventListener("visibilitychange", resume);
    window.addEventListener("focus", resume);
    return () => {
      alive = false;
      window.clearTimeout(timer);
      window.removeEventListener("orca:whalestack-signed-in", identityChanged);
      document.removeEventListener("visibilitychange", resume);
      window.removeEventListener("focus", resume);
    };
  }, [tabId]);
  useEffect(() => {
    const timer = window.setTimeout(() => fetchRef.current(), 150);
    return () => window.clearTimeout(timer);
  }, [tabId, requests, running]);

  const wallet = bill?.wallet?.supported && bill.wallet.currency === "CNY" ? bill.wallet : null;
  const pending = bill?.pendingRequests || 0;
  const missing = (bill?.unknownRequests || 0) + (bill?.reconcileRequests || 0);
  const { settled, historic, complete, disputed } = receiptCoverage(bill, requests, historyGap);
  const incomplete = !complete || pending > 0 || missing > 0;
  const chargeLabel = t(settled && incomplete ? "stats.partialSpend" : "stats.cost");
  const charge = settled ? formatCny(bill?.settled)
    : disputed || missing || failed || bill?.error ? t("stats.unknown")
    : pending || running ? t("stats.settling")
    : !bill ? "..." : t("stats.noReceipt");
  const details = (value?: string) => formatCny(value, 6);
  return <StatPopover name="wallet" icon={<Wallet size={14}/>} title={t("stats.walletTitle")}
    onOpen={() => fetchRef.current()}
    value={wallet?.billingExempt ? t("stats.exempt") : undefined}
    summary={<>
      <span>{t("stats.wallet")} {wallet ? formatCny(wallet.cashAvailable) : failed ? "-" : "..."}</span>
      <span>{chargeLabel} {charge}</span>
      {settled && pending > 0 && <span className="session-rail__extra">{t("stats.pending")}</span>}
    </>}>
    {wallet ? <>
      <StatLine title={t("stats.available")} value={details(wallet.cashAvailable)}/>
      <StatLine title={t("stats.ledger")} value={details(wallet.cashBalance)}/>
      <StatLine title={t("stats.held")} value={details(wallet.cashHeld)}/>
      <StatLine title={t("stats.gifts")} value={details(wallet.giftAvailable)}/>
      <StatLine title={t("stats.giftHeld")} value={details(wallet.giftHeld)}/>
      <StatLine title={t("stats.giftsScoped")} value={wallet.giftScopeKnown ? details(wallet.applicableGift) : t("stats.eligibleUnknown")}/>
    </> : <StatLine title={t("stats.wallet")} value={failed ? t("stats.walletUnavailable") : "..."}/>}
    <StatLine title={chargeLabel} note={bill?.requests ? t("stats.recorded", {done: bill.settledRequests, all: bill.requests}) : undefined}
      value={settled ? details(bill?.settled) : charge}/>
    {settled && bill && <>
      <StatLine title={t("stats.billCash")} value={details(bill.cashSettled)}/>
      <StatLine title={t("stats.billGift")} value={details(bill.giftSettled)}/>
    </>}
    {pending > 0 && <StatLine title={t("stats.pending")} value={pending}/>}
    {missing > 0 && <StatLine title={t("stats.unknown")} value={missing}/>}
    {(historic || (settled && incomplete)) && <StatLine title={t("stats.warnings")} value={t("stats.incomplete")}/>}
    {disputed ? <StatLine title={t("stats.unknown")} value={t(bill?.coverage === "identity_conflict" ? "stats.receiptConflict" : "stats.receiptAttribution")}/>
      : bill?.error && <StatLine title={t("stats.unknown")} value={t("stats.unavailableBill")}/>}
    <dt className="session-rail__refresh"><button type="button" title={t("stats.refresh")} onClick={() => fetchRef.current()}><RefreshCw size={12}/>{t("stats.refresh")}</button></dt>
  </StatPopover>;
}

export function StatusBar({
  uiStyle = "classic",
  context,
  tabId,
  balance,
  jobs,
  running,
  collaborationMode,
  askWorkflowEnabled,
  stepThinkingEnabled,
  toolApprovalMode,
  sessionTokens,
  cost,
  currency,
  modelLabel,
  updateInfo,
  onOpenUpdate,
}: {
  uiStyle?: "modern" | "classic";
  context: ContextInfo;
  usage?: WireUsage;
  tabId?: string;
  balance?: BalanceInfo;
  jobs?: JobView[];
  running: boolean;
  collaborationMode: CollaborationMode;
  askWorkflowEnabled?: boolean;
  stepThinkingEnabled?: boolean;
  toolApprovalMode: ToolApprovalMode;
  sessionTokens?: number;
  cost?: number;
  currency?: string;
  modelLabel?: string;
  updateInfo?: UpdateInfo | null;
  onOpenUpdate?: () => void;
}) {

  const { t } = useI18n();
  const m = sessionMetrics(context);
  const { stats } = m;
  const missing = stats?.missing ?? [];
  const rounds = stats && !missing.includes("turnCount") ? t("stats.rounds", {n: stats.turnCount}) : t("stats.title");
  const steps = m.requests > 0 ? t("stats.steps", {n: m.requests}) + (m.historyGap ? "+" : "") : "";
  const durationSampleCount = stats?.modelDurationSampleCount || 0;
  const sample = (n?: number) => n && n < m.requests ? t("stats.samples", { count: n }) : undefined;
  const tps = stats?.outputTPS != null ? Math.round(stats.outputTPS).toLocaleString() + " tok/s" : "";
  const total = stats ? m.total : m.total || sessionTokens || 0;
  const tokens = total > 0 ? compact(total) + " tok" : t("stats.usage");
  const percent = m.cachePercent == null ? "" : m.cachePercent + "%";
  const ctx = occupancy(context);
  const costAvailable = context.costAvailable === true && cost != null && Number.isFinite(cost) && cost >= 0;
  const symbol = currencySymbol(currency);
  const costLabel = costAvailable && symbol ? symbol + cost.toFixed(2) : null;
  const balanceLabel = balance?.available ? balance.display : "";
  const relay = context.modelRef?.startsWith("鲸栈/") === true;
  const jobsList = jobs ?? [];
  const [expandedJobs, setExpandedJobs] = useState(false);
  useEffect(() => setExpandedJobs(false), [tabId]);
  return <div className={`statusbar session-rail session-rail--${uiStyle}`} data-running={running}>
    <div className="session-rail__main">
      <StatPopover name="speed" title={t("stats.title")} icon={<Gauge size={14}/>} value={[rounds, steps].filter(Boolean).join(" · ")}
        summary={<><span>{rounds}{steps && " " + steps}</span>{tps && <span className="session-rail__extra">· {tps}</span>}</>}>
        {modelLabel && <StatLine title={t("status.modelTitle")} value={modelLabel}/>}
        <StatLine title={t("stats.model")} value={durationSampleCount ? seconds(stats?.modelDurationMs) : "-"} note={sample(durationSampleCount)}/>
        <StatLine title={t("stats.calls")} value={stats && !missing.includes("toolCount") ? stats.toolCount : "-"}/>
        <StatLine title={t("stats.tool")} value={stats && !missing.includes("toolDurationMs") ? seconds(stats.toolDurationMs) : "-"}/>
        <StatLine title={t("stats.ttft")} value={seconds(stats?.averageTTFTMs)} note={sample(stats?.ttftSampleCount)}/>
        <StatLine title={t("stats.tps")} value={tps || "-"} note={sample(stats?.outputTPSSampleCount)}/>
      </StatPopover>
      <StatPopover name="tokens" title={t("stats.usage")} icon={<Database size={14}/>} value={total ? total.toLocaleString() + " tok" : "-"}
        summary={<><span>{tokens}</span>{percent && <span className="session-rail__extra">· {t("context.cacheHit")} {percent}</span>}{m.partial && <span title={t("stats.partial")}>*</span>}</>}>
        <StatLine title={t("context.cacheHit")} value={percent || "-"}/>
        <StatLine title={t("stats.input")} value={m.promptKnown ? m.prompt.toLocaleString() : "-"}/>
        <StatLine title={t("stats.uncached")} value={m.uncached?.toLocaleString() ?? "-"} note={m.cachedKnown && !m.cacheComplete ? t("stats.partial") : undefined}/>
        <StatLine title={t("stats.cached")} value={m.cached?.toLocaleString() ?? "-"} note={m.cachedKnown && !m.cacheComplete ? t("stats.partial") : undefined}/>
        <StatLine title={t("context.outputIncludesReasoning")} value={m.completionKnown ? m.completion.toLocaleString() : "-"}/>
        <StatLine title={t("context.reasoningSubset")} value={m.hasReasoning ? m.reasoning.toLocaleString() : "-"} note={m.partialReasoning ? t("stats.partial") : undefined}/>
        {ctx.available && <StatLine title={t("context.windowTitle")} note={t(ctx.lastMeasured ? "stats.lastMeasured" : ctx.estimated ? "stats.estimated" : "stats.mainPrompt")} value={ctx.used.toLocaleString() + (ctx.label ? " · " + ctx.label : "")}/>}
        {m.partial && stats && <StatLine title={t("stats.warnings")} value={m.historyGap || stats.usageRequestCount === m.requests ? t("stats.partial") : t("stats.loaded", {measured: stats.usageRequestCount, all: m.requests})}/>}
      </StatPopover>
    </div>
    {relay && tabId && <RelayWallet tabId={tabId} requests={m.requests} historyGap={!stats || m.historyGap} running={running}/>}
    {!relay && (balanceLabel || (costAvailable && costLabel !== null)) && <StatPopover name="wallet" title={t("stats.walletTitle")} icon={<Wallet size={13}/>}
      summary={<>{balanceLabel && <span>{t("stats.wallet")} {balanceLabel}</span>}{costLabel && <span>{t("stats.cost")} {costLabel}</span>}</>}>
      {balanceLabel && <StatLine title={t("stats.wallet")} value={balanceLabel}/>}
      {costLabel && cost != null && <StatLine title={t("stats.cost")} value={symbol + cost.toFixed(6)}/>}
    </StatPopover>}
    <div className="session-rail__flags">
      {toolApprovalMode === "yolo" && <span className="session-rail__danger" title={t("status.yoloTitle")}><ShieldAlert size={14}/><span>{t("composer.accessYolo")}</span></span>}
      {collaborationMode === "plan" && <span>{t("status.plan")}</span>}
      {collaborationMode === "goal" && <span>{t("composer.goalMode")}</span>}
      {askWorkflowEnabled && <span>{t("composer.askWorkflow")}</span>}
      {stepThinkingEnabled && <span>{t("composer.stepThinking")}</span>}
      {jobsList.length > 0 && <button type="button" className="session-rail__jobs" title={t("status.jobsTitle")} aria-expanded={expandedJobs} onClick={() => setExpandedJobs(!expandedJobs)}><Activity size={13}/>{jobsList.length}</button>}
      {expandedJobs && jobsList.length > 0 && <ul className="session-rail__job-list">{jobsList.map(j => <li key={j.id}>{j.label} · {j.status}</li>)}</ul>}
      {updateInfo?.available && onOpenUpdate && <button type="button" onClick={onOpenUpdate} aria-label={t("update.download", { version: updateInfo.latest })}><Download size={13}/></button>}
    </div>
  </div>;
}
