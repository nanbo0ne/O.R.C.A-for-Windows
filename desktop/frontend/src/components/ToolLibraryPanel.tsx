import { exitDelay } from "../lib/windowsMotion";
import { useDeferredClose } from "../lib/useMountTransition";
import { useCallback, useEffect, useRef, useState } from "react";
import { RefreshCw } from "lucide-react";
import { app } from "../lib/bridge";
import { useT } from "../lib/i18n";
import type { ToolLibrarySettings } from "../lib/types";
import type { DictKey } from "../locales/en";
import { ModalCloseButton } from "./ModalCloseButton";

type ToolLibraryKey = keyof ToolLibrarySettings;

// Optional only for the standalone development mock and older Wails hosts.
declare module "../lib/bridge" {
  interface AppBindings {
    PatchToolLibrarySettings?(changes: Partial<ToolLibrarySettings>): Promise<void>;
  }
}

const legacyKeys: Record<ToolLibraryKey, string> = {
  threadManagementEnabled: "ThreadManagementEnabled",
  webSearchEnabled: "WebSearchEnabled",
  replRuntimeEnabled: "REPLRuntimeEnabled",
  documentToolsEnabled: "DocumentToolsEnabled",
  hostSystemToolsEnabled: "HostSystemToolsEnabled",
  conversationSearchEnabled: "ConversationSearchEnabled",
  proactiveToolUseEnabled: "ProactiveToolUseEnabled",
};

const keys = Object.keys(legacyKeys) as ToolLibraryKey[];

const rows: Array<{ key: ToolLibraryKey; title: DictKey; desc: DictKey }> = [
  { key: "threadManagementEnabled", title: "toolLibrary.threadManagement", desc: "toolLibrary.threadManagementDesc" },
  { key: "webSearchEnabled", title: "toolLibrary.webSearch", desc: "toolLibrary.webSearchDesc" },
  { key: "replRuntimeEnabled", title: "toolLibrary.replRuntime", desc: "toolLibrary.replRuntimeDesc" },
  { key: "documentToolsEnabled", title: "toolLibrary.documentTools", desc: "toolLibrary.documentToolsDesc" },
  { key: "hostSystemToolsEnabled", title: "toolLibrary.hostSystemTools", desc: "toolLibrary.hostSystemToolsDesc" },
  { key: "conversationSearchEnabled", title: "toolLibrary.conversationSearch", desc: "toolLibrary.conversationSearchDesc" },
  { key: "proactiveToolUseEnabled", title: "toolLibrary.proactiveToolUse", desc: "toolLibrary.proactiveToolUseDesc" },
];

// Old Wails builds returned Go field names. Project onto the seven wire
// keys in both directions: never send a second, stale spelling of a flag.
function normalizeSettings(value: unknown): ToolLibrarySettings | null {
  if (value === null || typeof value !== "object") return null;
  const source = value as Record<string, unknown>;
  const settings = {} as ToolLibrarySettings;
  for (const key of keys) {
    const name = Object.prototype.hasOwnProperty.call(source, key) ? key : legacyKeys[key];
    if (!Object.prototype.hasOwnProperty.call(source, name) || typeof source[name] !== "boolean") return null;
    settings[key] = source[name];
  }
  return settings;
}

function sameSettings(a: ToolLibrarySettings, b: ToolLibrarySettings) {
  return keys.every((key) => a[key] === b[key]);
}

export async function syncToolLibrarySettings(draft?: ToolLibrarySettings, baseline?: ToolLibrarySettings) {
  const submitted = draft === undefined ? undefined : normalizeSettings(draft);
  if (submitted === null) return { settings: null, matches: false, error: "" };
  const changes: Partial<ToolLibrarySettings> = {};
  if (submitted) {
    const original = normalizeSettings(baseline);
    if (!original) return { settings: null, matches: false, error: "" };
    for (const key of keys) {
      if (original[key] !== submitted[key]) changes[key] = submitted[key];
    }
    if (Object.keys(changes).length) {
      if (app.PatchToolLibrarySettings) {
        await app.PatchToolLibrarySettings(changes);
      } else if (typeof window === "undefined" || !window.go?.main?.App) {
        // The standalone mock has no user/project layers. Real hosts must
        // never fall back to writing an entire workspace snapshot.
        await app.SetToolLibrarySettings(submitted);
      } else {
        return { settings: null, matches: false, error: "" };
      }
    }
  }
  // Only compare edited keys; another tab may have changed other preferences.
  try {
    const settings = normalizeSettings(await app.GetToolLibrarySettings());
    const matches = !!settings && keys.every((key) => changes[key] === undefined || changes[key] === settings[key]);
    return { settings, matches, error: "" };
  } catch (e) {
    return { settings: null, matches: false, error: String((e as Error)?.message ?? e) };
  }
}

export function ToolLibraryPanel({ onClose: finish }: { onClose: () => void }) {
  const { status, requestClose: onClose } = useDeferredClose(finish, exitDelay());
  const t = useT();
  const [settings, setSettings] = useState<ToolLibrarySettings | null>(null);
  const [saved, setSaved] = useState<ToolLibrarySettings | null>(null);
  const [busy, setBusy] = useState(true);
  const [err, setErr] = useState("");
  const [savedHint, setSavedHint] = useState("");
  const revision = useRef(0);

  const sync = useCallback(async (draft?: ToolLibrarySettings, baseline?: ToolLibrarySettings) => {
    const request = ++revision.current;
    setBusy(true);
    setErr("");
    setSavedHint("");
    try {
      const result = await syncToolLibrarySettings(draft, baseline);
      if (request !== revision.current) return;
      setSettings(result.settings);
      setSaved(result.settings);
      if (!result.settings) {
        setErr([t("toolLibrary.readFailed"), result.error].filter(Boolean).join(" "));
      } else if (draft) {
        if (result.matches) setSavedHint(t("toolLibrary.saved"));
        else setErr(t("toolLibrary.overridden"));
      }
    } catch (e) {
      if (request === revision.current) setErr(String((e as Error)?.message ?? e));
    } finally {
      if (request === revision.current) setBusy(false);
    }
  }, [t]);

  useEffect(() => {
    void sync();
    return () => { revision.current++; };
  }, [sync]);

  const dirty = settings !== null && saved !== null && !sameSettings(settings, saved);

  const toggle = (key: ToolLibraryKey) => {
    setSavedHint("");
    setErr("");
    setSettings((prev) => prev && { ...prev, [key]: !prev[key] });
  };

  return (
    <div data-state={status} className="management-modal-backdrop tool-library-modal-backdrop" onClick={(event) => { if (event.target === event.currentTarget) onClose(); }}>
      <div data-state={status} className="management-modal tool-library-modal">
        <header className="management-modal__head">
          <div>
            <div className="management-modal__title">{t("toolLibrary.title")}</div>
            <div className="management-modal__summary">{t("toolLibrary.summary")}</div>
          </div>
          <div className="management-modal__actions">
            <button type="button" className="automation-panel__icon" disabled={busy} onClick={() => void sync()} aria-label={t("toolLibrary.refresh")}>
              <RefreshCw size={14} />
            </button>
            <ModalCloseButton label={t("common.close")} onClick={onClose} />
          </div>
        </header>
        {err && <div className="banner banner--error">{err}</div>}
        {savedHint && <div className="banner banner--success">{savedHint}</div>}
        <div className="tool-library-panel" aria-busy={busy}>
          {!settings && busy && <span>{t("common.loading")}</span>}
          {settings && rows.map((row) => (
            <button
              type="button"
              key={row.key}
              disabled={busy}
              className={`tool-library-panel__row${settings[row.key] ? " tool-library-panel__row--on" : ""}`}
              onClick={() => toggle(row.key)}
              aria-pressed={settings[row.key]}
            >
              <span className="tool-library-panel__copy">
                <strong>{t(row.title)}</strong>
                <span>{t(row.desc)}</span>
              </span>
              <span className="tool-library-panel__switch" aria-hidden="true">
                <span />
              </span>
            </button>
          ))}
        </div>
        <footer className="tool-library-panel__footer">
          <span>{t("toolLibrary.effectHint")}</span>
          <div className="tool-library-panel__actions">
            <button type="button" className="btn btn--secondary btn--small" disabled={busy || !dirty} onClick={() => { setSettings(saved); setSavedHint(""); }}>
              {t("common.cancel")}
            </button>
            <button type="button" className="btn btn--primary btn--small" disabled={busy || !dirty} onClick={() => { if (settings && saved) void sync(settings, saved); }}>
              {t("common.save")}
            </button>
          </div>
        </footer>
      </div>
    </div>
  );
}
