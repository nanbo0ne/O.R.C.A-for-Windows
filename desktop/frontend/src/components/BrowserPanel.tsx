import { useImperativeHandle, type Ref, useCallback, useEffect, useLayoutEffect, useRef, useState, type KeyboardEvent } from "react";
import { ArrowLeft, ArrowRight, Copy, Ellipsis, ExternalLink, Globe, Hand, MousePointerClick, Plus, RotateCw, Search, SquareStop, Trash2, X, ZoomIn, ZoomOut } from "lucide-react";
import { BrowserConsent } from "./BrowserConsent";
import { app, onBrowserChanged, onBrowserStateChanged, openExternal as openInSystemBrowser, setBrowserViewport, waitForDesktopTab, type BrowserDownload, type BrowserState, type BrowserUpload } from "../lib/bridge";
import { useT } from "../lib/i18n";
import { browserTaskError, browserTaskLabel } from "../lib/browserTask";
export interface BrowserPanelHandle {
  operate(op: "select" | "close" | "new", id?: string, url?: string): Promise<BrowserState | undefined>;
}
interface Props {
  ownerTabId: string;
  visible: boolean;
  obstructed?: boolean;
  onTaskStateChange?: (state: string) => void;
  onSnapshot?: (state: BrowserState) => void;
  panelHandle?: Ref<BrowserPanelHandle>;
  onCloseTab?: (id: string) => void;
}

const emptyBrowserState: BrowserState = { supported: false, tabs: [], activeTabId: "", busy: false, downloads: [], uploads: [] };

export function normalizeAddress(input: string): string {
  const value = input.trim();
  if (/^(https?:\/\/|about:|file:\/\/)/i.test(value)) return value;
  if (value === "::1") return "http://[::1]";
  const localHost = /^(?:localhost|(?:[a-z0-9-]+\.)+localhost)(?::\d+)?(?:[/?#]|$)/i.test(value);
  const bracketedIPv6 = /^\[[0-9a-f:]+\](?::\d+)?(?:[/?#]|$)/i.test(value);
  const ipv4 = value.match(/^((?:\d{1,3}\.){3}\d{1,3})(?::\d+)?(?:[/?#]|$)/);
  const validIPv4 = Boolean(ipv4 && ipv4[1].split(".").every((octet) => Number(octet) <= 255));
  const localOrIP = localHost || bracketedIPv6 || validIPv4;
  if (localOrIP) return `http://${value}`;
  if (/^(?:[0-9a-f]{0,4}:){2,}[0-9a-f:.]+(?:[/?#].*)?$/i.test(value)) {
    const split = value.search(/[/?#]/);
    const host = split < 0 ? value : value.slice(0, split);
    const suffix = split < 0 ? "" : value.slice(split);
    return `https://[${host}]${suffix}`;
  }
  return `https://${value}`;
}

export function nextZoomFactor(current: number, direction: -1 | 1): number {
  return Math.max(0.5, Math.min(2, Math.round(((current || 1) + direction * 0.1) * 100) / 100));
}

export function browserTaskRunning(taskState?: string): boolean {
  const state = taskState?.trim().toLowerCase();
  return Boolean(state && !["idle", "completed", "complete", "cancelled", "canceled", "failed", "stopped", "done", "success", "succeeded", "error", "timedout", "timeout", "taken_over", "takenover"].includes(state));
}

export function uploadOrigin(upload: BrowserUpload): string {
  if (upload.origin) return upload.origin;
  try { return new URL(upload.url || "about:blank").origin; } catch { return upload.url || ""; }
}

export function normalizeBrowserState(input: BrowserState | null | undefined): BrowserState {
  const state = input && typeof input === "object" ? input : ({} as BrowserState);
  return {
    ...state,
    supported: Boolean(state.supported),
    tabs: Array.isArray(state.tabs) ? state.tabs : [],
    activeTabId: typeof state.activeTabId === "string" ? state.activeTabId : "",
    busy: Boolean(state.busy),
    downloads: Array.isArray(state.downloads) ? state.downloads : [],
    uploads: Array.isArray(state.uploads) ? state.uploads : [],
    taskState: state.taskState ?? "idle",
  };
}

export function BrowserPanel({ ownerTabId, visible, obstructed = false, onTaskStateChange, onSnapshot, panelHandle, onCloseTab }: Props) {
  const t = useT();
  const [snapshot, setSnapshot] = useState({ owner: ownerTabId, state: emptyBrowserState });
  // Effects from the first render after an owner change must not activate the
  // previous owner's tab before the layout-effect reset has been rendered.
  const state = snapshot.owner === ownerTabId ? snapshot.state : emptyBrowserState;
  const [address, setAddress] = useState("");
  const addressDraft = useRef<string | null>(null);
  const [findText, setFindText] = useState("");
  const [toolRow, setToolRow] = useState<"find" | "more" | null>(null);
  const moreOpen = toolRow === "more";
  const findOpen = toolRow === "find";
  const moreRef = useRef<HTMLButtonElement>(null);
  const [error, setError] = useState("");
  const [surfaceFailed, setSurfaceFailed] = useState(false);
  const [presentation, setPresentation] = useState(0);
  const [pendingAction, setPendingAction] = useState<{ kind: 'external' | 'manual'; tab: string; url: string } | null>(null);
  const [nativeCovered, setNativeCovered] = useState(false);
  const [, setVisibilityRevision] = useState(0);
  const [menuOpen, setMenuOpen] = useState(false);
  const ownerRef = useRef(ownerTabId);
  const mountedRef = useRef(false);
  const requestGeneration = useRef(0);
  const stateRequest = useRef<{ owner: string; generation: number; promise: Promise<void> } | null>(null);
  const pollRequest = useRef<{ owner: string; promise: Promise<void> } | null>(null);
  const commandRequest = useRef<{ owner: string; promise: Promise<BrowserState | undefined> } | null>(null);
  const initialActivationRequest = useRef<{ owner: string; dispatched: boolean } | null>(null);
  const [activationFailed, setActivationFailed] = useState(false);
  const [activatedOwner, setActivatedOwner] = useState("");
  const panelRef = useRef<HTMLDivElement>(null);
  const viewRef = useRef<HTMLDivElement>(null);
  const active = state.tabs.find((tab) => tab.id === state.activeTabId);
  const taskActive = browserTaskRunning(state.taskState);
  const clearPrompt = state.approval?.kind === "clear";
  const taskLabel = browserTaskLabel(t, state.taskState);
  const taskError = browserTaskError(t, error || state.error) ?? browserTaskError(t, active?.error);
  const alertMessage = taskError ?? (error || active?.error || state.error);
  const shown = visible && !obstructed && !menuOpen && typeof document !== "undefined" && !document.hidden;
  const pageReady = state.pageReady ?? !state.error;
  const openSaved = () => { if (active && !state.busy) void command("navigate", active.url, {}, active.id); };
  const hiddenReason = !visible ? "collapsed" : obstructed ? "overlay" : menuOpen ? "menu" : !shown ? "background"
    : !state.supported ? "unsupported" : !active ? "no-tab" : activatedOwner !== ownerTabId ? "activating"
    : state.approval || pendingAction ? "confirmation" : !pageReady || active.error ? "not-ready" : nativeCovered ? "picker" : "";
  const nativeVisible = !hiddenReason;

  useLayoutEffect(() => {
    if (ownerRef.current === ownerTabId) return;
    ownerRef.current = ownerTabId;
    requestGeneration.current++;
    stateRequest.current = null;
    pollRequest.current = null;
    commandRequest.current = null;
    initialActivationRequest.current = null;
    setActivationFailed(false);
    addressDraft.current = null;
    setActivatedOwner("");
    setAddress("");
    setFindText("");
    setToolRow(null);
    setSnapshot({ owner: ownerTabId, state: emptyBrowserState });
    setError("");
    setPendingAction(null);
    setNativeCovered(false);
  }, [ownerTabId]);

  useEffect(() => {
    mountedRef.current = true;
    return () => {
      mountedRef.current = false;
    };
  }, []);

  const refresh = useCallback(async () => {
    if (!ownerTabId) return;
    const activeCommand = commandRequest.current;
    if (activeCommand?.owner === ownerTabId) return activeCommand.promise.then(() => {});
    const pending = stateRequest.current;
    if (pending?.owner === ownerTabId && pending.generation === requestGeneration.current) return pending.promise;
    const generation = ++requestGeneration.current;
    const requestOwner = ownerTabId;
    let promise: Promise<void>;
    promise = (async () => {
      try {
        const next = normalizeBrowserState(await app.GetBrowserState(requestOwner));
        if (!mountedRef.current || ownerRef.current !== requestOwner || requestGeneration.current !== generation) return;
        setSnapshot({ owner: requestOwner, state: next }); setError("");
      } catch (e) {
        if (mountedRef.current && ownerRef.current === requestOwner && requestGeneration.current === generation) setError(e instanceof Error ? e.message : String(e));
      } finally {
        if (stateRequest.current?.generation === generation) stateRequest.current = null;
      }
    })();
    stateRequest.current = { owner: requestOwner, generation, promise };
    return promise;
  }, [ownerTabId]);

  const command = useCallback((op: string, value?: string, extra: { approvalId?: string; allow?: boolean } = {}, targetTabId?: string): Promise<BrowserState | undefined> => {
    if (!ownerTabId) return Promise.resolve(undefined);
    const generation = ++requestGeneration.current;
    const requestOwner = ownerTabId;
    const request = { owner: requestOwner, promise: Promise.resolve(undefined) as Promise<BrowserState | undefined> };
    const promise = (async () => {
      try {
        const taskId = op === "cancelTask" || op === "takeover" ? state.taskId : undefined;
        const next = normalizeBrowserState(await app.BrowserCommand(requestOwner, { op, tabId: op === "new" ? undefined : targetTabId ?? (state.activeTabId || undefined), taskId, value, ...extra }));
        if (!mountedRef.current || ownerRef.current !== requestOwner || requestGeneration.current !== generation) return undefined;
        setSnapshot({ owner: requestOwner, state: next }); setError(next.error ?? "");
        if ((op === "new" || op === "select" || op === "manualCopy") && next.supported && next.activeTabId && !next.error) {
          setActivationFailed(false);
          setActivatedOwner(requestOwner);
        }
        if (op === "navigate") setToolRow(null);
        return next;
      } catch (e) {
        if (mountedRef.current && ownerRef.current === requestOwner && requestGeneration.current === generation) setError(e instanceof Error ? e.message : String(e));
        return undefined;
      } finally {
        if (commandRequest.current === request) commandRequest.current = null;
      }
    })();
    request.promise = promise;
    commandRequest.current = request;
    return promise;
  }, [ownerTabId, state.activeTabId, state.taskId]);

  useImperativeHandle(panelHandle, () => ({
    operate: (op, id, url) => command(op, url, {}, id),
  }), [command]);
  useEffect(() => { onSnapshot?.(state); }, [onSnapshot, state]);
  useEffect(() => { void refresh(); }, [refresh]);
  useLayoutEffect(() => {
    if (visible) return;
    // A queued handoff is safe to abandon; a dispatched creation must not be replayed.
    if (!initialActivationRequest.current?.dispatched) initialActivationRequest.current = null;
    // A hidden panel stays mounted. Re-arm only after the last page is gone,
    // never during the close itself or on a failed/unknown snapshot.
    if (activatedOwner === ownerTabId && state.supported && !state.error && !state.tabs.length) {
      initialActivationRequest.current = null;
      setActivatedOwner("");
    }
  }, [visible, activatedOwner, ownerTabId, state.supported, state.error, state.tabs.length]);
  useEffect(() => {
    if (!visible || state.approval || !state.supported || !ownerTabId || activatedOwner === ownerTabId) return;
    // A live document only needs a viewport. Selecting it again races the
    // owner switch and can clear page errors or invalidate an observation.
    if ((state.manualOpen || state.pageReady || (state.busy && browserTaskRunning(state.taskState))) && state.tabs.some(tab => tab.id === state.activeTabId)) {
      setActivationFailed(false);
      setActivatedOwner(ownerTabId);
      return;
    }
    if (state.busy || activationFailed || initialActivationRequest.current?.owner === ownerTabId) return;
    const tabId = state.activeTabId || state.tabs[0]?.id;
    const request = { owner: ownerTabId, dispatched: false };
    initialActivationRequest.current = request;
    void waitForDesktopTab().then(async () => {
      if (!mountedRef.current || ownerRef.current !== ownerTabId || initialActivationRequest.current !== request) return;
      request.dispatched = true;
      const next = await command(tabId ? "select" : "new", undefined, {}, tabId);
      if (!mountedRef.current || ownerRef.current !== ownerTabId || initialActivationRequest.current !== request) return;
      // A lost acknowledgement may still have created a real tab. Never replay
      // that side effect on a timer; reconcile state before an explicit retry.
      if (!next?.supported || !next.activeTabId || next.error) setActivationFailed(true);
    });
  }, [activationFailed, activatedOwner, command, ownerTabId, state.activeTabId, state.approval, state.busy, state.manualOpen, state.pageReady, state.supported, state.tabs, state.taskState, visible]);
  useEffect(() => {
    const update = () => setVisibilityRevision((value) => value + 1);
    document.addEventListener("visibilitychange", update);
    return () => document.removeEventListener("visibilitychange", update);
  }, []);
  useEffect(() => {
    if (!visible) return;
    const update = () => {
      const surface = viewRef.current?.getBoundingClientRect();
      const open = [...document.querySelectorAll(".modern-chrome__menu[open], [role='menu'], .context-menu, [data-anchored-popover='active'], [role='dialog'], [role='alertdialog'], [role='listbox']")].some((element) => {
        // Our own confirmations already hide the surface. Keep polling so
        // a URL change or a revoked request can dismiss a stale prompt.
        if (panelRef.current?.contains(element)) return false;
        const details = element.closest("details");
        if (details && !details.open) return false;
        if ((element as HTMLElement).hidden || element.getAttribute("aria-hidden") === "true") return false;
        const rect = element.getBoundingClientRect();
        const overlapsSurface = Boolean(surface && rect.right > surface.left && rect.left < surface.right && rect.bottom > surface.top && rect.top < surface.bottom);
        return overlapsSurface && rect.width > 0 && rect.height > 0 && getComputedStyle(element).visibility !== "hidden" && getComputedStyle(element).display !== "none";
      });
      setMenuOpen(open);
    };
    const observer = new MutationObserver(update);
    observer.observe(document.body, { subtree: true, childList: true, attributes: true, attributeFilter: ["open", "class", "role", "data-ready", "aria-hidden", "hidden"] });
    const resizeObserver = new ResizeObserver(update);
    if (viewRef.current) resizeObserver.observe(viewRef.current);
    window.addEventListener("resize", update);
    update();
    return () => { observer.disconnect(); resizeObserver.disconnect(); window.removeEventListener("resize", update); };
  }, [visible]);
  useEffect(() => {
    // Hidden panels do not poll. An event during a read/command can be the
    // only signal that its return value is already out of date.
    let active = true;
    let queued = false;
    const invalidate = () => {
      if (!active || queued) return;
      const reading = stateRequest.current;
      const pending = commandRequest.current ?? (reading?.generation === requestGeneration.current ? reading : null);
      if (!pending || pending.owner !== ownerTabId) {
        void refresh();
        return;
      }
      queued = true;
      void pending.promise.then(() => {
        queued = false;
        invalidate();
      });
    };
    const changed = onBrowserChanged(invalidate);
    const update = onBrowserStateChanged(event => {
      if (event.ownerTabId === ownerTabId && ownerRef.current === ownerTabId) invalidate();
    });
    return () => { active = false; changed(); update(); };
  }, [refresh, ownerTabId]);
  useEffect(() => {
    if (!shown) return;
    const timer = window.setInterval(() => {
      if (pollRequest.current?.owner === ownerTabId) return;
      const promise = refresh().finally(() => { if (pollRequest.current?.promise === promise) pollRequest.current = null; });
      pollRequest.current = { owner: ownerTabId, promise };
    }, 1000);
    return () => window.clearInterval(timer);
  }, [ownerTabId, refresh, shown]);
  useLayoutEffect(() => {
    setSurfaceFailed(false);
    if (!state.supported) return;
    const panel = panelRef.current;
    if (!panel) return;
    let disposed = false;
    let revision = 0;
    let timer: number | undefined;
    let retried = false;
    const send = () => {
      const current = ++revision;
      window.clearTimeout(timer);
      const rect = viewRef.current?.getBoundingClientRect();
      const visibleNow = Boolean(nativeVisible && rect && rect.width > 0 && rect.height > 0);
      if (!state.supported) return;
      void setBrowserViewport(ownerTabId, {
        x: rect?.left ?? 0, y: rect?.top ?? 0, width: rect?.width ?? 0, height: rect?.height ?? 0,
        tabId: visibleNow ? state.activeTabId : undefined, scale: window.devicePixelRatio || 1, visible: visibleNow,
      }).then(() => {
        if (!disposed && current === revision) {
          retried = false;
          setSurfaceFailed(false);
        }
      }, () => {
        if (disposed || current !== revision || ownerRef.current !== ownerTabId || !visibleNow) return;
        // Re-presenting is idempotent. Never repeat a navigation, form
        // submission or tab creation to recover a lost surface.
        if (!retried) {
          retried = true;
          timer = window.setTimeout(send, 180);
        } else {
          setSurfaceFailed(true);
        }
      });
    };
    const observer = new ResizeObserver(send);
    observer.observe(panel);
    if (viewRef.current) observer.observe(viewRef.current);
    window.addEventListener("resize", send);
    send();
    return () => { disposed = true; window.clearTimeout(timer); observer.disconnect(); window.removeEventListener("resize", send); void setBrowserViewport(ownerTabId, { x: 0, y: 0, width: 0, height: 0, scale: window.devicePixelRatio || 1, visible: false }).catch(() => {}); };
  }, [ownerTabId, nativeVisible, state.activeTabId, state.supported, presentation]);
  useEffect(() => { if (addressDraft.current !== active?.id) setAddress(active?.url ?? ""); }, [active?.id, active?.url]);
  useEffect(() => { setToolRow(null); }, [visible, active?.id]);
  useLayoutEffect(() => {
    if (!visible || (pendingAction?.kind === 'manual' && state.busy) || state.approval || pendingAction?.tab !== active?.id || pendingAction?.url !== active?.url) setPendingAction(null);
  }, [visible, active?.id, active?.url, state.approval, state.busy, pendingAction]);
  useEffect(() => { onTaskStateChange?.(browserTaskRunning(state.taskState) ? state.taskState ?? "" : ""); }, [onTaskStateChange, state.taskState]);

  const navigate = () => {
    const input = address.trim();
    if (!input || state.busy) return;
    addressDraft.current = null;
    const url = normalizeAddress(input);
    void command("navigate", url);
  };
  const copyAddress = async () => {
    try { await navigator.clipboard.writeText(active?.url ?? address); } catch (e) { setError(e instanceof Error ? e.message : t("browser.copyFailed")); }
  };
  const confirmAddress = (kind: "external" | "manual") => {
    const url = active?.url;
    if (active && url && /^https?:\/\//i.test(url)) setPendingAction({ kind, tab: active.id, url });
  };
  const confirmAction = () => {
    const action = pendingAction;
    setPendingAction(null);
    if (!action || state.approval || action.tab !== active?.id || action.url !== active?.url) return;
    if (action.kind === "external") openInSystemBrowser(action.url);
    else if (!state.busy && !active.loading) void command("manualCopy", action.url, {}, action.tab);
  };
  const zoom = (step: -1 | 1) => {
    const factor = nextZoomFactor(active?.zoom || 1, step);
    void command("zoom", String(factor));
  };
  const formatBytes = (bytes: number) => {
    if (!Number.isFinite(bytes) || bytes < 0) return "0 B";
    if (bytes < 1024) return `${bytes} B`;
    const units = ["KB", "MB", "GB", "TB"];
    let value = bytes / 1024;
    let unit = 0;
    while (value >= 1024 && unit < units.length - 1) { value /= 1024; unit++; }
    return `${value.toFixed(value >= 100 ? 0 : value >= 10 ? 1 : 2)} ${units[unit]}`;
  };
  const downloadStatus = (status: string) => {
    const keys = {
      pending: "browser.downloadPending", queued: "browser.downloadPending", downloading: "browser.downloadDownloading",
      completed: "browser.downloadComplete", complete: "browser.downloadComplete", failed: "browser.downloadFailed",
      canceled: "browser.downloadCanceled", cancelled: "browser.downloadCanceled", blocked: "browser.downloadBlocked",
      denied: "browser.downloadDenied", timedout: "browser.downloadTimedOut", interrupted: "browser.downloadFailed",
      inprogress: "browser.downloadDownloading", transferring: "browser.downloadDownloading", finalizing: "browser.downloadFinalizing",
    } as const;
    const key = keys[status.toLowerCase() as keyof typeof keys];
    return key ? t(key) : status;
  };
  const uploadStatus = (upload: BrowserUpload) => {
    const keys: Record<string, "browser.uploadPreparing" | "browser.uploadPending" | "browser.uploadValidating" | "browser.uploadSelected" | "browser.uploadDenied" | "browser.uploadTimedOut" | "browser.uploadStale" | "browser.uploadFailed" | "browser.uploadCancelled" | "browser.uploadUncertain"> = {
      preparing: "browser.uploadPreparing", pending: "browser.uploadPending", validating: "browser.uploadValidating", selected: "browser.uploadSelected",
      denied: "browser.uploadDenied", timedout: "browser.uploadTimedOut", stale: "browser.uploadStale", failed: "browser.uploadFailed",
      cancelled: "browser.uploadCancelled", uncertain: "browser.uploadUncertain",
    };
    const key = keys[upload.status.toLowerCase()];
    return key ? t(key) : upload.status;
  };
  const chooseDownloadDestination = async (download: BrowserDownload) => {
    const requestOwner = ownerTabId;
    setNativeCovered(true);
    try {
      const path = await app.PickExportFile(download.filename || "download", "application/octet-stream");
      if (!path || ownerRef.current !== requestOwner) return;
      void command("download-approve", JSON.stringify({ id: download.id, path }), {}, download.tabId);
    } catch (e) { if (ownerRef.current === requestOwner) setError(e instanceof Error ? e.message : String(e)); }
    finally { if (ownerRef.current === requestOwner) setNativeCovered(false); }
  };
  const chooseUploadFile = async (upload: BrowserUpload) => {
    const requestOwner = ownerTabId;
    setNativeCovered(true);
    try { await command("upload-approve", upload.id, {}, upload.tabId); }
    finally { if (ownerRef.current === requestOwner) setNativeCovered(false); }
  };
  const closeTab = (id: string) => {
    if (onCloseTab) onCloseTab(id);
    else void command("close", undefined, {}, id);
  };
  const onPanelKeyDown = (event: KeyboardEvent<HTMLElement>) => {
    if (!visible || obstructed) return;
    if (event.key === "Escape" && (pendingAction || clearPrompt)) {
      event.preventDefault();
      event.stopPropagation();
      if (clearPrompt) void command("approve", undefined, { approvalId: state.approval?.id, allow: false });
      setPendingAction(null);
      return;
    }
    if (!(event.ctrlKey || event.metaKey) || event.altKey) {
      if (event.key === "Escape" && (moreOpen || findOpen)) {
        event.preventDefault();
        event.stopPropagation();
        setToolRow(null);
        moreRef.current?.focus();
        return;
      }
      if (event.key === "Escape" && taskActive) { event.preventDefault(); event.stopPropagation(); void command("cancelTask"); }
      return;
    }
    const key = event.key.toLowerCase();
    const handled: Record<string, () => void> = {
      l: () => { const input = panelRef.current?.querySelector<HTMLInputElement>(".browser-panel__address input"); input?.focus(); input?.select(); },
      t: () => { void command("new"); },
      w: () => { if (active && !event.repeat) closeTab(active.id); },
      r: () => { if (state.manualOpen) openSaved(); else void command("reload"); },
      f: () => {
        setToolRow("find");
        panelRef.current?.querySelector<HTMLInputElement>(".browser-panel__find input")?.select();
      },
      "+": () => zoom(1), "=": () => zoom(1), "-": () => zoom(-1),
    };
    const action = handled[key];
    if (action) {
      event.preventDefault();
      event.stopPropagation();
      if (state.manualOpen && ["f", "+", "=", "-"].includes(key)) return;
      if (!state.busy || key === "l") action();
    }
  };

  return <section className="browser-panel" ref={panelRef} aria-label={t("browser.title")} data-owner-tab-id={ownerTabId} data-native-visible={nativeVisible && !surfaceFailed} data-hidden-reason={hiddenReason || (surfaceFailed ? "surface" : undefined)} onKeyDown={onPanelKeyDown}>
    {!panelHandle && <div className="browser-panel__tabstrip" role="tablist" aria-label={t("browser.tabs")}>
      {state.tabs.map((tab) => <div className={`browser-panel__tab${tab.id === state.activeTabId ? " browser-panel__tab--active" : ""}`} key={tab.id}>
        <button type="button" role="tab" aria-selected={tab.id === state.activeTabId} title={tab.title || tab.url} onClick={() => void command("select", undefined, {}, tab.id)}>{tab.title || tab.url || t("browser.newTab")}</button>
        <button type="button" className="browser-panel__icon" aria-label={t("browser.closeTab")} title={t("browser.closeTab")} onClick={() => closeTab(tab.id)}><X size={13} /></button>
      </div>)}
      <button type="button" className="browser-panel__icon" title={t("browser.newTab")} aria-label={t("browser.newTab")} onClick={() => void command("new")}><Plus size={15} /></button>
    </div>}
    <div className="browser-panel__toolbar">
      <button type="button" className="browser-panel__icon" disabled={state.busy || !active?.canGoBack} title={t("browser.back")} aria-label={t("browser.back")} onClick={() => void command("back")}><ArrowLeft size={15} /></button>
      <button type="button" className="browser-panel__icon" disabled={state.busy || !active?.canGoForward} title={t("browser.forward")} aria-label={t("browser.forward")} onClick={() => void command("forward")}><ArrowRight size={15} /></button>
      <button type="button" className="browser-panel__icon" disabled={state.busy || state.manualOpen} title={active?.loading ? t("browser.stop") : t("browser.reload")} aria-label={active?.loading ? t("browser.stop") : t("browser.reload")} onClick={() => void command(active?.loading ? "stop" : "reload")}>{active?.loading ? <SquareStop size={14} /> : <RotateCw size={14} />}</button>
      <form className="browser-panel__address" onSubmit={(e) => { e.preventDefault(); navigate(); }}>
        <Globe size={14} aria-hidden="true" />
        <input aria-label={t("browser.address")} value={address} readOnly={state.busy}
          onChange={(e) => { addressDraft.current = active?.id ?? null; setAddress(e.target.value); }}
          onBlur={() => { addressDraft.current = null; setAddress(active?.url ?? ""); }}
          onKeyDown={(e) => {
            if (e.key !== "Escape") return;
            e.preventDefault(); e.stopPropagation(); addressDraft.current = null;
            setAddress(active?.url ?? ""); e.currentTarget.select();
          }} placeholder={t("browser.addressPlaceholder")} />
        <button type="button" title={t("browser.copyAddress")} aria-label={t("browser.copyAddress")} onClick={() => void copyAddress()}><Copy size={13} /></button>
      </form>
      {taskActive && <div className="browser-panel__task" role="group" aria-label={taskLabel}>
        <span role="status">{taskLabel}</span>
        <button type="button" className="browser-panel__icon" title={t("browser.stopTask")} aria-label={t("browser.stopTask")} onClick={() => void command("cancelTask")}><SquareStop size={15}/></button>
        <button type="button" className="browser-panel__icon" title={t("browser.takeover")} aria-label={t("browser.takeover")} onClick={() => void command("takeover")}><Hand size={15}/></button>
      </div>}
      <button type="button" ref={moreRef} className="browser-panel__icon browser-panel__more" title={t("browser.more")} aria-label={t("browser.more")} aria-expanded={moreOpen}
        onClick={() => setToolRow(moreOpen ? null : "more")}><Ellipsis size={17}/></button>
    </div>
    {/* A flyout over a native HWND would have to hide the page. Reflow the viewport instead. */}
    {moreOpen && <div className="browser-panel__tools" role="group" aria-label={t("browser.more")}>
      <button type="button" disabled={state.busy || state.manualOpen} className="browser-panel__icon" title={t("browser.find")} aria-label={t("browser.find")} onClick={() => setToolRow("find")}><Search size={14} /></button>
      <button type="button" disabled={state.busy || state.manualOpen} className="browser-panel__icon" title={t("browser.zoomOut")} aria-label={t("browser.zoomOut")} onClick={() => zoom(-1)}><ZoomOut size={14} /></button>
      <button type="button" disabled={state.busy || state.manualOpen} className="browser-panel__zoom" title={t("browser.resetZoom")} aria-label={t("browser.resetZoom")} onClick={() => void command("zoom", "1")}>{Math.round((active?.zoom || 1) * 100)}%</button>
      <button type="button" disabled={state.busy || state.manualOpen} className="browser-panel__icon" title={t("browser.zoomIn")} aria-label={t("browser.zoomIn")} onClick={() => zoom(1)}><ZoomIn size={14} /></button>
      <button type="button" disabled={state.busy || state.manualOpen || !active || active.loading || !/^https?:\/\//i.test(active.url)} className="browser-panel__icon" title={t("browser.manualCopy")} aria-label={t("browser.manualCopy")} onClick={() => { setToolRow(null); confirmAddress("manual"); }}><MousePointerClick size={14} /></button>
      <button type="button" disabled={!active || !/^https?:\/\//i.test(active.url)} className="browser-panel__icon" title={t("browser.openExternal")} aria-label={t("browser.openExternal")} onClick={() => { setToolRow(null); confirmAddress("external"); }}><ExternalLink size={14} /></button>
      <button type="button" disabled={state.busy || Boolean(state.approval)} className="browser-panel__icon" title={t("browser.clearData")} aria-label={t("browser.clearData")} onClick={() => { setToolRow(null); void command("clear"); }}><Trash2 size={14} /></button>
    </div>}
    {findOpen && <form className="browser-panel__find" onSubmit={(e) => { e.preventDefault(); void command("find", findText); }}><input autoFocus aria-label={t("browser.find")} value={findText} onChange={(e) => setFindText(e.target.value)} placeholder={t("browser.find")} /><button type="submit">{t("browser.findNext")}</button><button type="button" aria-label={t("browser.closeFind")} onClick={() => { setToolRow(null); moreRef.current?.focus(); }}><X size={14} /></button></form>}
    {alertMessage && <div className="browser-panel__error" role="alert">{alertMessage}</div>}
    {state.staleTabId && state.staleTabId === active?.id && !error && !state.error && !active.error &&
      <div className="browser-panel__notice" role="status">{t("browser.observationExpired")}</div>}
    {state.downloads.length > 0 && <section className="browser-panel__downloads" aria-label={t("browser.downloads")}>
      <h3>{t("browser.downloads")}</h3>
      <ul>{state.downloads.map((download) => {
        const hasTotal = download.totalBytes > 0;
        const progress = hasTotal ? Math.min(100, Math.round(download.bytesReceived / download.totalBytes * 100)) : null;
        const activeDownload = ["pending", "queued", "downloading", "inprogress", "transferring", "finalizing"].includes(download.status.toLowerCase()) || ["inprogress", "transferring", "finalizing"].includes((download.phase || "").toLowerCase());
        return <li key={download.id} className="browser-panel__download">
          <div className="browser-panel__download-heading"><strong title={download.filename}>{download.filename || t("browser.downloadUnnamed")}</strong><span>{downloadStatus(download.phase || download.status)}</span></div>
          <a href="#" onClick={(event) => event.preventDefault()} title={download.url}>{download.url}</a>
          {download.path && <div className="browser-panel__download-path" title={download.path}>{t("browser.downloadPath", { path: download.path })}</div>}
          <div className="browser-panel__download-progress">
            <progress max={hasTotal ? download.totalBytes : undefined} value={download.bytesReceived || undefined} />
            <span>{formatBytes(download.bytesReceived)}{hasTotal ? ` / ${formatBytes(download.totalBytes)} (${progress}%)` : ""}</span>
          </div>
          {download.error && <div className="browser-panel__download-error" role="alert">{download.error}</div>}
          <div className="browser-panel__download-actions">
            {download.requiresApproval && <><button type="button" onClick={() => void chooseDownloadDestination(download)}>{t("browser.downloadApprove")}</button><button type="button" onClick={() => void command("download-deny", download.id, {}, download.tabId)}>{t("browser.downloadDeny")}</button></>}
            {activeDownload && <button type="button" onClick={() => void command("download-cancel", download.id, {}, download.tabId)}>{t("browser.downloadCancel")}</button>}
          </div>
        </li>;
      })}</ul>
    </section>}
    {state.uploads.length > 0 && <section className="browser-panel__uploads" aria-label={t("browser.uploads")}>
      <h3>{t("browser.uploads")}</h3>
      <ul>{state.uploads.map((upload) => {
        const requestPending = ["pending", "preparing"].includes(upload.status.toLowerCase());
        return <li className="browser-panel__upload" key={upload.id}>
          <div className="browser-panel__download-heading"><strong>{uploadOrigin(upload)}</strong><span>{uploadStatus(upload)}</span></div>
          {upload.accept && <div>{t("browser.uploadAccept", { accept: upload.accept })}</div>}
          {upload.multiple && <div>{t("browser.uploadMultiple")}</div>}
          {upload.error && <div className="browser-panel__download-error" role="alert">{upload.error}</div>}
          {requestPending && <div className="browser-panel__download-actions"><button type="button" onClick={() => void chooseUploadFile(upload)}>{t("browser.uploadChoose")}</button><button type="button" onClick={() => void command("upload-deny", upload.id, {}, upload.tabId)}>{t("browser.uploadCancel")}</button></div>}
        </li>;
      })}</ul>
    </section>}
    <div className="browser-panel__viewport" ref={viewRef} aria-label={t("browser.nativeSurface")}>
      {state.approval && clearPrompt && <div className="browser-panel__approval" role="alertdialog" aria-modal="true" aria-label={t("browser.clearData")}>
        <div><strong>{t("browser.clearData")}</strong><p>{t("browser.clearConfirm")}</p></div>
        <button type="button" autoFocus onClick={() => void command("approve", undefined, { approvalId: state.approval?.id, allow: false })}>{t("common.cancel")}</button>
        <button type="button" onClick={() => void command("approve", undefined, { approvalId: state.approval?.id, allow: true })}><Trash2 size={14} />{t("browser.clearData")}</button>
      </div>}
      {state.approval && !clearPrompt && <BrowserConsent key={state.approval.id} request={state.approval}
        onDecision={allow => command("approve", undefined, { approvalId: state.approval?.id, allow })} />}
      {pendingAction && !state.approval && <div className="browser-panel__approval" role="alertdialog" aria-modal="true" aria-labelledby="browser-address-confirm">
        <div><strong id="browser-address-confirm">{t(pendingAction.kind === "manual" ? "browser.manualCopyConfirm" : "browser.openExternalConfirm", { url: pendingAction.url })}</strong></div>
        <button type="button" onClick={confirmAction}>{t("common.confirm")}</button>
        <button type="button" autoFocus onClick={() => setPendingAction(null)}>{t("common.cancel")}</button>
      </div>}
      {nativeVisible && surfaceFailed && <div className="browser-panel__recovery" role="alert">
        <Globe size={22} />
        <span>{t("browser.surfaceUnavailable")}</span>
        <button type="button" className="browser-panel__icon" title={t("browser.restoreSurface")} aria-label={t("browser.restoreSurface")}
          onClick={() => setPresentation(n => n + 1)}><RotateCw size={16}/></button>
      </div>}
      {state.supported && state.manualOpen && active && !state.busy && !state.approval && !pendingAction &&
        <div className="browser-panel__recovery">
          <Globe size={22} />
          <span>{t("browser.savedPaused")}</span>
          <button type="button" className="browser-panel__resume" onClick={openSaved}>
            <ArrowRight size={14}/>{t("browser.openSaved")}
          </button>
        </div>}
      {!taskError && state.supported && !state.manualOpen && active?.error && !state.approval && !pendingAction && !activationFailed &&
        <div className="browser-panel__recovery" role="status">
          <Globe size={22} /><span>{t("browser.pageUnavailable")}</span>
          {!state.busy && <button type="button" className="browser-panel__icon" title={t("browser.reload")} aria-label={t("browser.reload")}
            onClick={() => void command("reload")}><RotateCw size={16}/></button>}
        </div>}
      {!taskError && (!state.supported || activationFailed || (state.busy && !taskActive && !active?.error && !pageReady)) && !state.approval &&
        <div className="browser-panel__unsupported" role="status">
          <Globe size={23} />
          {activationFailed || (state === emptyBrowserState && error)
            ? <button type="button" className="browser-panel__icon" title={t("browser.retry")} aria-label={t("browser.retry")}
                onClick={() => void refresh().then(() => { initialActivationRequest.current = null; setActivationFailed(false); })}><RotateCw size={16} /></button>
            : <span>{state === emptyBrowserState ? t("common.loading") : state.busy ? t("browser.profileBusy") : state.error || t("browser.unsupported")}</span>}
        </div>}
    </div>
  </section>;
}
