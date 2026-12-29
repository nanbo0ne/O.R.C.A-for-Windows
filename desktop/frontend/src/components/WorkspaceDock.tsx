import { useEffect, useLayoutEffect, useRef, useState, type ReactNode } from "react";
import { Activity, Clock, ExternalLink, Files, GitBranch, Globe, Maximize2, MessageSquareText, Minimize2, PanelRightClose, PanelsTopLeft, Plus, Search, X } from "lucide-react";
import { openExternal, type BrowserState } from "../lib/bridge";
import { externalBrowserUrl } from "../lib/externalBrowser";
import { useT } from "../lib/i18n";
import { BrowserPanel, normalizeAddress, type BrowserPanelHandle } from "./BrowserPanel";
import { SideChatPanel } from "./SideChatPanel";

export type RightDockMode = "context" | "new" | "files" | "changed" | "sideChat" | "browser" | "background";
type Tool = Exclude<RightDockMode, "new" | "context" | "browser">;
export type DockTabs = { tools: Tool[]; previous: RightDockMode };
const emptyTabs: DockTabs = { tools: [], previous: "new" };

type Props = {
  ownerTabId: string;
  mode: RightDockMode;
  tabs?: DockTabs;
  onTabsChange: (tabs: DockTabs) => void;
  visible: boolean;
  maximized: boolean;
  narrow: boolean;
  browserAvailable: boolean;
  externalBrowser?: boolean;
  obstructed: boolean;
  onBrowserState: (state: BrowserState) => void;
  onSelect: (mode: RightDockMode) => void;
  onCollapse: () => void;
  onMaximize: () => void;
  children: ReactNode;
};

export function WorkspaceDock({ ownerTabId, mode, tabs = emptyTabs, onTabsChange, visible, maximized, narrow, browserAvailable, externalBrowser, obstructed, onBrowserState, onSelect, onCollapse, onMaximize, children }: Props) {
  const t = useT();
  const { tools, previous } = tabs;
  const [browser, setBrowser] = useState<BrowserState>();
  const [address, setAddress] = useState("");
  const [opening, setOpening] = useState(false);
  const [problem, setProblem] = useState("");
  const browserRef = useRef<BrowserPanelHandle>(null);
  const stripRef = useRef<HTMLDivElement>(null);
  const jumpRef = useRef<HTMLInputElement>(null);
  const focusJump = useRef(false);
  const pending = useRef(false);
  const isOverview = mode === "context";
  const pages = browser?.tabs ?? [];
  const openTools = mode === "context" || mode === "new" || mode === "browser" || tools.includes(mode) ? tools : [...tools, mode];
  const currentView = useRef<{ mode: RightDockMode; fallback: Tool | "new" } | null>(null);
  useLayoutEffect(() => {
    currentView.current = visible ? { mode, fallback: openTools[openTools.length - 1] ?? "new" } : null;
    return () => { currentView.current = null; };
  }, [mode, openTools, visible]);
  const labels = {
    context: t("rightDock.overview"), new: t("dock.new"), files: t("rightDock.files"), changed: t("workspace.changedTab"),
    sideChat: t("rightDock.sideChat"), browser: t("rightDock.browser"), background: t("process.timeline.background"),
  };
  const icons = { files: Files, changed: GitBranch, sideChat: MessageSquareText, browser: Globe, background: Clock, new: Plus };
  useLayoutEffect(() => {
    if (mode !== "context" && (previous !== mode || openTools !== tools)) {
      onTabsChange({ tools: openTools, previous: mode });
    }
  }, [mode, previous, openTools, tools, onTabsChange]);
  useLayoutEffect(() => {
    // Only an explicit add should focus the address field, not restoring a conversation.
    if (focusJump.current && visible && !obstructed && mode === "new") jumpRef.current?.focus();
    focusJump.current = false;
  }, [mode, visible, obstructed]);
  useEffect(() => { if (mode !== "new") setProblem(""); }, [mode]);
  useEffect(() => {
    if (browser) onBrowserState(browser);
  }, [browser, onBrowserState]);
  useLayoutEffect(() => {
    const strip = stripRef.current;
    const selected = strip?.querySelector<HTMLElement>(".is-selected");
    if (!strip || !selected || !visible) return;
    const reveal = () => {
      const box = strip.getBoundingClientRect(), tab = selected.getBoundingClientRect();
      if (tab.left < box.left) strip.scrollLeft += tab.left - box.left;
      if (tab.right > box.right) strip.scrollLeft += tab.right - box.right;
    };
    reveal();
    const observer = new ResizeObserver(reveal);
    observer.observe(strip);
    return () => observer.disconnect();
  }, [mode, browser?.activeTabId, pages.length, openTools.length, visible]);

  const visit = async (op: "new" | "select" | "close", id?: string, url?: string) => {
    if (!visible || pending.current || !browserRef.current) return;
    const origin = currentView.current;
    pending.current = true;
    setOpening(true);
    setProblem("");
    try {
      const next = await browserRef.current.operate(op, id, url);
      const view = currentView.current;
      // Closing another tool can change the fallback while the bridge is busy.
      // A delayed creation or selection must not take over a newer view.
      if (!view || view.mode !== mode || (op !== "close" && view !== origin)) return;
      if (!next || next.error || !next.supported) {
        setProblem(next?.error || t("dock.noBrowser"));
        return;
      }
      if (op === "close") {
        if (mode === "browser" && !next.tabs.length) onSelect(view.fallback);
      } else {
        setAddress("");
        onSelect("browser");
      }
    } finally {
      pending.current = false;
      setOpening(false);
    }
  };
  const newPage = () => {
    const value = address.trim();
    const search = value && !/^(?:https?:|about:|localhost[:/]|\[|\d+\.|[^\s/]+\.[^\s]+)/i.test(value);
    void visit("new", undefined, !value ? undefined : search ? "https://www.bing.com/search?q=" + encodeURIComponent(value) : normalizeAddress(value));
  };
  const removeTool = (kind: Tool) => {
    const remaining = openTools.filter(item => item !== kind);
    onTabsChange({ tools: remaining, previous });
    if (mode === kind) onSelect(remaining[remaining.length - 1] ?? (pages.length ? "browser" : "new"));
  };
  const tab = (kind: Exclude<RightDockMode, "context">, key: string, label: string, selected: boolean, show: () => void, close: () => void, busy = false) => {
    const Icon = icons[kind];
    const controlled = kind === "browser" && browser?.controlledTabId === key;
    const viewport = kind === "browser" ? browser?.pageViewports?.[key] : null;
    const details = [label, controlled ? t("dock.controlled") : "", viewport ? `${viewport.width} × ${viewport.height}` : ""].filter(Boolean).join(" · ");
    return <div key={key} className={"dock-tab" + (selected ? " is-selected" : "")}>
      <button type="button" role="tab" aria-selected={selected} data-controlled={controlled} title={details} onClick={show}
        onKeyDown={event => {
          if (event.key === "Delete") { event.preventDefault(); close(); return; }
          const tabs = Array.from(stripRef.current?.querySelectorAll<HTMLButtonElement>('[role="tab"]') ?? []);
          const index = tabs.indexOf(event.currentTarget);
          if (index < 0 || !["ArrowRight", "ArrowLeft", "Home", "End"].includes(event.key)) return;
          event.preventDefault();
          tabs[event.key === "Home" ? 0 : event.key === "End" ? tabs.length - 1 : (index + (event.key === "ArrowRight" ? 1 : -1) + tabs.length) % tabs.length]?.focus();
        }}>
        <Icon size={15} className={busy ? "is-loading" : undefined}/><span>{label}</span>
      </button>
      <button type="button" className="dock-icon" aria-label={t("dock.closeTab", { name: label })} title={t("dock.closeTab", { name: label })} onClick={close}><X size={14}/></button>
    </div>;
  };
  const goBack = previous === "browser" && !pages.length ? tools[tools.length - 1] ?? "new" : previous;
  const action = (title: string, icon: ReactNode, fn: () => void, cls = "") =>
    <button type="button" title={title} aria-label={title} className={"dock-icon " + cls} onClick={fn}>{icon}</button>;
  return <aside className={"workbench-dock workbench-dock--" + mode} hidden={!visible} aria-label={t("rightDock.workbench")}>
    <header className="dock-header">
      {isOverview ? <>
        <h2><Activity size={16}/>{labels.context}</h2>
        {goBack !== "new" && action(t("dock.back"), <PanelsTopLeft size={16}/>, () => onSelect(goBack))}
      </> : <>
        {action(t("rightDock.toOverview"), <Activity size={16}/>, () => onSelect("context"))}
        <div className="dock-tabs" ref={stripRef} role="tablist" aria-label={t("dock.tabs")}
          onWheel={e => { if (e.deltaY && !e.deltaX) e.currentTarget.scrollLeft += e.deltaY; }}>
          {openTools.map(kind => tab(kind, kind, labels[kind], mode === kind, () => onSelect(kind), () => removeTool(kind)))}
          {pages.map(page => tab("browser", page.id, page.title || (page.url === "about:blank" ? labels.new : page.url) || labels.browser,
            mode === "browser" && page.id === browser?.activeTabId, () => {
              if (page.id === browser?.activeTabId) onSelect("browser");
              else void visit("select", page.id);
            }, () => void visit("close", page.id), page.loading))}
          {mode === "new" && tab("new", "new", labels.new, true, () => {}, () => onSelect(openTools[openTools.length - 1] ?? (pages.length ? "browser" : "context")))}
        </div>
      </>}
      {mode !== "new" && action(t("rightDock.addTab"), <Plus size={17}/>, () => { focusJump.current = true; onSelect("new"); }, "dock-add")}
      {!narrow && action(t(maximized ? "dock.restore" : "dock.maximize"), maximized ? <Minimize2 size={15}/> : <Maximize2 size={15}/>, onMaximize)}
      {action(t("rightDock.close"), <PanelRightClose size={16}/>, onCollapse)}
    </header>
    {problem && mode !== "browser" && <div className="dock-error" role="alert">{problem}{action(t("common.close"), <X size={14}/>, () => setProblem(""))}</div>}
    <div className="workbench-dock__body">
      {mode === "new" && <div className="dock-start">
        <div className="dock-start__content">
          {browserAvailable && <form onSubmit={e => {e.preventDefault(); if (address.trim()) newPage();}}>
            <Search size={17}/><input ref={jumpRef} aria-label={t("dock.jump")} value={address} placeholder={t("dock.jump")} onChange={e => setAddress(e.target.value)}/>
          </form>}
          {visible && !browserAvailable && externalBrowser && <ExternalBrowserForm inputRef={jumpRef} obstructed={obstructed} />}
          <h3>{t("dock.open")}</h3>
          <div className="dock-start__choices">
            {(["browser", "sideChat", "files", "changed", "background"] as const).map(kind => {
              if (kind === "browser" && !browserAvailable) return null;
              const Icon = icons[kind];
              return <button key={kind} type="button" disabled={kind === "browser" && opening}
                onClick={() => kind === "browser" ? newPage() : onSelect(kind)}>
                <Icon size={18}/><span>{labels[kind]}</span>
              </button>;
            })}
          </div>
        </div>
      </div>}
      {browserAvailable && ownerTabId && <div hidden={mode !== "browser"} className="dock-surface">
        <BrowserPanel ownerTabId={ownerTabId} visible={visible && mode === "browser"} obstructed={obstructed}
          panelHandle={browserRef} onSnapshot={setBrowser} onCloseTab={id => void visit("close", id)} />
      </div>}
      {mode === "browser" && !browserAvailable && <div className="browser-panel__unsupported">{t("dock.noBrowser")}</div>}
      {openTools.includes("sideChat") && <div hidden={mode !== "sideChat"} className="dock-surface"><SideChatPanel tabId={ownerTabId}/></div>}
      {visible && children}
    </div>
  </aside>;
}

function ExternalBrowserForm({ inputRef, obstructed }: { inputRef: React.RefObject<HTMLInputElement | null>; obstructed: boolean }) {
  const t = useT();
  const [error, setError] = useState<"browser.externalInvalid" | "browser.externalFailed" | null>(null);
  const open = () => {
    const input = inputRef.current;
    if (obstructed || !input) return;
    const url = externalBrowserUrl(input.value);
    if (!url) {
      setError("browser.externalInvalid");
      input.focus();
      return;
    }
    try {
      openExternal(url, { noReferrer: true });
      input.value = "";
      setError(null);
    } catch {
      setError("browser.externalFailed");
    }
  };
  return <>
    <h3><label htmlFor="external-browser-url">{t("browser.openExternal")}</label></h3>
    <form onSubmit={event => event.preventDefault()}>
      <Globe size={17} />
      <input id="external-browser-url" ref={inputRef} inputMode="url" placeholder="https://example.com"
        autoComplete="off" autoCapitalize="none" spellCheck={false} onChange={() => setError(null)}
        aria-invalid={error === "browser.externalInvalid"} />
      <button className="dock-icon" type="button" title={t("browser.openExternal")} aria-label={t("browser.openExternal")}
        disabled={obstructed} onClick={open}><ExternalLink size={17}/></button>
    </form>
    {error && <div className="dock-error" role="alert">{t(error)}</div>}
  </>;
}
