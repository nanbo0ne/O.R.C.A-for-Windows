// ContextPanel shows the active tab's context gauge, token usage, read files,
// and workspace changes. All visible text is routed through the i18n dictionary.
import { useCallback, useEffect, useId, useRef, useState } from "react";
import { windowsMotion } from "../lib/windowsMotion";
import { ChevronDown, FileText } from "lucide-react";
import { asArray } from "../lib/array";
import { occupancy, sessionMetrics } from "../lib/sessionMetrics";
import { app } from "../lib/bridge";
import { formatContextPanelMoney } from "../lib/contextPanelUsage";
import { useT, type Translator } from "../lib/i18n";
import type { DictKey } from "../locales/en";
import type { ContextInfo, ContextPanelInfo, WireUsage } from "../lib/types";

interface ContextPanelProps {
  tabId?: string;
  context?: ContextInfo;
  usage?: WireUsage;
  sessionTokens?: number;
  sessionCost?: number;
  sessionCurrency?: string;
  refreshKey?: number;
  onOpenWorkspaceMode?: (mode: "files" | "changed") => void;
  onOpenWorkspaceFile?: (path: string) => void;
  onOpenWorkspaceFileList?: (paths: string[]) => void;
  onOpenWorkspaceChangeList?: (changes: ContextFileRow[]) => void;
  onOpenWorkspaceChangeFile?: (path: string) => void;
}


function fmtTime(ms?: number): string {
  if (!ms) return "";
  return new Date(ms).toLocaleTimeString([], { hour: "2-digit", minute: "2-digit" });
}

function fmtDuration(ms: number, t: Translator): string {
  if (ms <= 0) return "-";
  const totalSeconds = Math.max(1, Math.round(ms / 1000));
  const minutes = Math.floor(totalSeconds / 60);
  const seconds = totalSeconds % 60;
  if (minutes <= 0) return t("context.durationSeconds", { seconds });
  return t("context.durationMinutesSeconds", { minutes, seconds });
}

interface HealthResult {
  tone: "good" | "notice" | "warn";
  shortKey: DictKey;
  vars: Record<string, string | number>;
}

type ContextFileRow = { key: string; path: string; meta: string; time: string; detail: string };

function contextHealth(usagePct: number, cachePct: number, readCount: number): HealthResult {
  if (usagePct >= 85) {
    return {
      tone: "warn",
      shortKey: "context.healthNearLimitShort",
      vars: { pct: usagePct },
    };
  }
  if (readCount >= 8) {
    return {
      tone: "notice",
      shortKey: "context.healthManyFilesShort",
      vars: { count: readCount },
    };
  }
  if (cachePct > 0 && cachePct < 50) {
    return {
      tone: "notice",
      shortKey: "context.healthLowCacheShort",
      vars: { pct: cachePct },
    };
  }
  return {
    tone: "good",
    shortKey: "context.healthGoodShort",
    vars: {},
  };
}

export function ContextPanel({
  tabId,
  context,
  usage,
  sessionCost,
  sessionCurrency,
  refreshKey,
  onOpenWorkspaceMode,
  onOpenWorkspaceFile,
  onOpenWorkspaceFileList,
  onOpenWorkspaceChangeList,
  onOpenWorkspaceChangeFile,
}: ContextPanelProps) {
  const t = useT();
  const [infoState, setInfoState] = useState<{ tabId: string; info: ContextPanelInfo } | null>(null);
  const disclosure = windowsMotion();
  const legendId = useId();
  const [shownTab, showLegend] = useState<string | null>(null);
  const infoSignatureRef = useRef("");
  const refreshSeqRef = useRef(0);
  const activeTabIdRef = useRef(tabId);
  activeTabIdRef.current = tabId;

  useEffect(() => {
    infoSignatureRef.current = "";
    refreshSeqRef.current += 1;
    return () => {
      refreshSeqRef.current += 1;
    };
  }, [tabId]);

  const refresh = useCallback(async () => {
    if (!tabId) return;
    const requestedTabId = tabId;
    const requestSeq = ++refreshSeqRef.current;
    try {
      const next = await app.ContextPanel(requestedTabId);
      if (activeTabIdRef.current !== requestedTabId || refreshSeqRef.current !== requestSeq) return;
      const signature = JSON.stringify(next);
      if (signature !== infoSignatureRef.current) {
        infoSignatureRef.current = signature;
        setInfoState({ tabId: requestedTabId, info: next });
      }
    } catch {
      /* bridge unavailable */
    }
  }, [tabId]);

  // The panel is a summary, not a live meter: a slower sweep keeps it honest
  // without a request every few seconds, and a hidden window asks for nothing.
  useEffect(() => {
    const id = window.setInterval(() => {
      if (document.visibilityState === "visible") void refresh();
    }, 15000);
    return () => window.clearInterval(id);
  }, [refresh]);

  useEffect(() => {
    void refresh();
  }, [refresh, refreshKey]);

  const info = infoState && infoState.tabId === tabId ? infoState.info : null;
  const metrics = sessionMetrics(context, info);
  const { requests, cachePercent } = metrics;
  const windowUsage = occupancy(context, info);
  const unavailable = t("stats.unavailable");
  const labels = {
    system: t("context.system"), tools: t("context.tools"), reasoning: t("context.thinkingSource"),
    assistant: t("context.assistant"), user: t("context.user"), tool: t("context.tool"), other: t("context.unclassified"),
  };
  const shares = windowUsage.available ? windowUsage.composition : undefined;
  const segments = (Object.keys(labels) as (keyof typeof labels)[])
    .map(key => ({ key, value: shares?.[key] ?? 0 }))
    .filter(({ value }) => Number.isFinite(value) && value > 0);
  const total = segments.reduce((sum, item) => sum + item.value, 0);
  const percent = (n: number) => (100 * n / total).toLocaleString(undefined, { maximumSignificantDigits: 3 }) + "%";
  const breakdown = total ? t("context.sources") + ": " + segments.map(({key, value}) =>
    labels[key] + " " + percent(value)
  ).join(" · ") : unavailable;
  const compactPct = context?.compactRatio ? Math.round(context.compactRatio * 100) : 0;
  const expanded = total > 0 && shownTab === (tabId ?? "");
  // Round cumulative shares so that the displayed estimates add up to the usage.
  let sum = 0;
  const amounts = segments.map(({ value }) => {
    const before = Math.round(windowUsage.used * sum / total);
    sum += value;
    return Math.round(windowUsage.used * sum / total) - before;
  });
  const readFiles = asArray(info?.readFiles);
  const changedFiles = asArray(info?.changedFiles);
  const currency = (context?.sessionCurrency || info?.sessionCurrency || sessionCurrency || usage?.currency || "").trim();
  const cost = context?.costAvailable ? context.sessionCost ?? context.sessionCostUsd ?? sessionCost
    : info?.costAvailable ? info.sessionCost ?? info.sessionCostUsd : undefined;
  const elapsed = context?.elapsedMs ?? info?.elapsedMs ?? 0;
  const readRows = readFiles.map((f, i) => ({
    key: `${f.path}-${i}`,
    path: f.path,
    meta: `#${f.turn}`,
    time: fmtTime(f.time),
    detail: f.limit ? `${f.offset ?? 0}-${(f.offset ?? 0) + f.limit}${f.truncated ? " truncated" : ""}` : "",
  }));
  const changedRows = changedFiles.map((f, i) => ({
    key: `${f.path}-${i}`,
    path: f.path,
    meta: f.gitStatus || asArray(f.sources).join(", ") || "changed",
    time: fmtTime(f.latestTime),
    detail: asArray(f.turns).length > 0 ? `T${asArray(f.turns).join(",")}` : "",
  }));
  const health = contextHealth(windowUsage.pct ?? 0, cachePercent ?? 0, readRows.length);
  const track = (
    <span className="context-panel__usage-track" title={disclosure ? undefined : breakdown}
      role="img" aria-label={windowUsage.label + " · " + breakdown}>
      <span className="context-panel__usage-fill" style={{ width: Math.min(100, windowUsage.pct ?? 0) + "%" }}>
        {!total && <span className="context-panel__usage-segment context-panel__usage-segment--other" style={{ flex: 1 }} />}
        {segments.map(({key, value}) => (
          <span key={key} className={`context-panel__usage-segment context-panel__usage-segment--${key}`} style={{ flex: value + " 1 0%" }} />
        ))}
      </span>
      {compactPct > 0 && <span className="context-panel__compact-marker" style={{ left: Math.min(100, compactPct) + "%" }} />}
    </span>
  );
  const legend = (
    <>
      <SectionHeading title={t("context.sources")} meta={total ? (disclosure ? "tokens" : "") : unavailable} />
      <div className="context-panel__breakdown">
        {segments.map(({key, value}, index) => (
          <TokenLegend key={key} label={labels[key]} value={percent(value)} color={key}
            amount={disclosure ? amounts[index] : undefined} />
        ))}
      </div>
    </>
  );

  return (
    <div className="context-panel">
      <div className="context-panel__body">
        <section className="context-panel__overview">
          <section className="context-panel__usage" data-disclosed={expanded} data-available={!!total}>
            <SectionHeading title={t("context.windowTitle")} meta={windowUsage.label} />
            <div className="context-panel__usage-visual">
              <div className="context-panel__usage-copy">
                <strong>{windowUsage.available ? windowUsage.used.toLocaleString() : unavailable}</strong>
                {windowUsage.window > 0 && <span>/ {windowUsage.window.toLocaleString()} tokens</span>}
              </div>
              {windowUsage.window > 0 && (disclosure ? (
                <button type="button" className="usage-disclosure" disabled={!total}
                  aria-label={t("context.sources") + " · " + windowUsage.label} aria-controls={legendId}
                  aria-expanded={expanded} onClick={() => showLegend(expanded ? null : tabId ?? "")}>
                  {total > 0 && <ChevronDown className="usage-chevron" size={14} aria-hidden="true" />}
                  {track}
                </button>
              ) : track)}
              <div className="context-panel__usage-note">
                <span className={`session-health session-health--${health.tone}`}>{!windowUsage.available ? unavailable : windowUsage.estimated ? t(windowUsage.lastMeasured ? "stats.lastMeasured" : "stats.estimated") : t(health.shortKey, health.vars)}</span>
                {compactPct > 0 && <span>{t("stats.limit")} {compactPct}%</span>}
              </div>
            </div>
          </section>
          {disclosure && (
            <div id={legendId} className="usage-fold" aria-hidden={!expanded}>
              <div className="usage-clip">
                <section className="context-panel__section" aria-label={t("context.sources")}>{legend}</section>
              </div>
            </div>
          )}
          <section className={disclosure ? "context-panel__section usage-summary" : "context-panel__section"}
            aria-label={disclosure ? undefined : t("context.sources")}>
            {!disclosure && legend}
            <div className="context-panel__stats">
              {cachePercent != null && <MetricCard label={t("context.cacheHit")} value={cachePercent + "%"} tone="accent" />}
              <MetricCard label={t("context.requests")} value={requests ? String(requests) + (metrics.historyGap ? "+" : "") : "-"} />
              <MetricCard label={t("context.time")} value={fmtDuration(elapsed, t)} />
              {cost != null && currency && !context?.modelRef?.startsWith("鲸栈/") && <MetricCard label={t("context.sessionCost")} value={formatContextPanelMoney(cost, currency)} />}
            </div>
          </section>
          <PreviewSection
            title={t("context.referencedFiles")}
            meta={t("context.readMeta", { count: readRows.length })}
            action={t("context.viewAll")}
            onAction={() => {
              if (onOpenWorkspaceFileList) {
                onOpenWorkspaceFileList(readRows.map((row) => row.path));
                return;
              }
              onOpenWorkspaceMode?.("files");
            }}
            onRowAction={onOpenWorkspaceFile}
            rows={readRows.slice(0, 3)}
            empty={t("context.noReads")}
          />
          <PreviewSection
            title={t("context.sessionChanges")}
            meta={t("context.changedMeta", { count: changedRows.length })}
            action={t("context.viewAll")}
            onAction={() => {
              if (onOpenWorkspaceChangeList) {
                onOpenWorkspaceChangeList(changedRows);
                return;
              }
              onOpenWorkspaceMode?.("changed");
            }}
            onRowAction={onOpenWorkspaceChangeFile}
            rows={changedRows.slice(0, 3)}
            empty={t("context.noChanges")}
          />
        </section>
      </div>

    </div>
  );
}

function SectionHeading({ title, meta }: { title: string; meta?: string }) {
  return (
    <header className="context-panel__section-head">
      <h3>{title}</h3>
      {meta && <span>{meta}</span>}
    </header>
  );
}

function PreviewSection({
  title,
  meta,
  action,
  onAction,
  onRowAction,
  rows,
  empty,
}: {
  title: string;
  meta?: string;
  action: string;
  onAction: () => void;
  onRowAction?: (path: string) => void;
  rows: ContextFileRow[];
  empty: string;
}) {
  return (
    <section className="context-panel__preview">
      <header className="context-panel__preview-head">
        <h3>{title}</h3>
        {meta && <span>{meta}</span>}
        {rows.length > 0 && <button type="button" onClick={onAction}>{action}</button>}
      </header>
      <FileTable rows={rows} empty={empty} compact onRowAction={onRowAction} />
    </section>
  );
}

function TokenLegend({ label, value, color, amount }: { label: string; value: number | string; color: string; amount?: number }) {
  return (
    <div className="context-panel__legend-row">
      <span className={`context-panel__legend-dot context-panel__legend-dot--${color}`} />
      <span>{label}</span>
      {amount != null && <span className="usage-amount">{amount.toLocaleString()}</span>}
      <strong>{typeof value === "number" ? value.toLocaleString() : value}</strong>
    </div>
  );
}

function MetricCard({ label, value, tone }: { label: string; value: string; tone?: "accent" | "good" | "notice" | "warn" }) {
  const toneClass = tone ? ` context-panel__metric--${tone}` : "";
  return (
    <div className={`context-panel__metric${toneClass}`}>
      <span>{label}</span>
      <strong>{value}</strong>
    </div>
  );
}

function FileTable({
  rows,
  empty,
  compact = false,
  onRowAction,
}: {
  rows: ContextFileRow[];
  empty: string;
  compact?: boolean;
  onRowAction?: (path: string) => void;
}) {
  if (rows.length === 0) return <div className="context-panel__empty">{empty}</div>;
  return (
    <div className={`context-panel__file-list${compact ? " context-panel__file-list--compact" : ""}`}>
      {rows.map((row) => {
        const content = (
          <>
            <span className="context-panel__file-main">
              <FileText size={14} />
              <span className="context-panel__file-copy">
                <span>{row.path}</span>
                {row.detail && <small>{row.detail}</small>}
              </span>
            </span>
            <span className="context-panel__file-meta">
              <span className="context-panel__file-turn">{row.meta}</span>
              {row.time && <span>{row.time}</span>}
            </span>
          </>
        );
        if (onRowAction) {
          return (
            <button
              className="context-panel__file-row context-panel__file-row--button"
              key={row.key}
              type="button"
              title={row.path}
              onClick={() => onRowAction(row.path)}
            >
              {content}
            </button>
          );
        }
        return (
          <div className="context-panel__file-row" key={row.key} title={row.path}>
            {content}
          </div>
        );
      })}
    </div>
  );
}
