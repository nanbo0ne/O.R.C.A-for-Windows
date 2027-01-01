import { useCallback, useLayoutEffect, useRef, useState, useSyncExternalStore } from "react";
import { app } from "./bridge";

const key = "orca.composer.nextPrompt";
let fallback: boolean | undefined;
function isEnabled() {
  if (fallback !== undefined) return fallback;
  try { return localStorage.getItem(key) !== "false"; } catch { return true; }
}
function subscribe(notify: () => void) {
  const sync = (e: StorageEvent) => {
    if (e.key === key || e.key === null) { fallback = undefined; notify(); }
  };
  window.addEventListener(key, notify);
  window.addEventListener("storage", sync);
  return () => {
    window.removeEventListener(key, notify);
    window.removeEventListener("storage", sync);
  };
}
function toggle() {
  const value = !isEnabled();
  try {
    localStorage.setItem(key, String(value));
    fallback = undefined;
  } catch { fallback = value; }
  window.dispatchEvent(new Event(key));
}

export function useNextPromptPreference() {
  const enabled = useSyncExternalStore(subscribe, isEnabled, () => true);
  return { enabled, toggle };
}

export function useNextPrompt(tabId: string | undefined, session: number | undefined,
  turn: string | undefined, model: string | undefined, blocked: boolean, settling: boolean) {
  const { enabled } = useNextPromptPreference();
  const [suggestion, setSuggestion] = useState("");
  const seen = useRef({ tabId, session, turn });
  const pendingTurn = useRef<{ model?: string; expires: number } | null>(null);
  const cancel = useRef<(() => void) | null>(null);
  const dismiss = useCallback(() => {
    pendingTurn.current = null;
    cancel.current?.();
    setSuggestion("");
  }, []);

  useLayoutEffect(() => {
    const previous = seen.current;
    seen.current = { tabId, session, turn };
    setSuggestion("");
    if (previous.tabId !== tabId || previous.session !== session || !enabled ||
        blocked || !tabId || !turn || !app.PredictNextPrompt) {
      pendingTurn.current = null;
      return;
    }
    // A fast reply can precede the submit acknowledgement or model metadata.
    // Never re-arm on a restored turn, manual edit, provider change or opt-in.
    if (previous.turn !== turn) pendingTurn.current = { model, expires: Date.now() + 3000 };
    const candidate = pendingTurn.current;
    if (!candidate || candidate.expires < Date.now() || (candidate.model && candidate.model !== model)) {
      pendingTurn.current = null;
      return;
    }
    if (!model) return;
    candidate.model = model;
    if (settling) return;
    const request = crypto.randomUUID();
    let pending = false;
    let stale = false;
    // Let queued sends and session changes settle first. No editor text
    // crosses this boundary, even if a request was already in flight.
    const timer = window.setTimeout(async () => {
      if (pendingTurn.current !== candidate) return;
      pendingTurn.current = null;
      pending = true;
      try {
        const text = (await app.PredictNextPrompt!(tabId, model, request)).trim();
        if (!stale && text && !/[\r\n]/.test(text) && !/^[!/@]/.test(text)) setSuggestion(text);
      } catch {
        // A suggestion is optional and must not disrupt the completed turn.
      } finally { pending = false; }
    }, 200);
    const stop = () => {
      if (stale) return;
      stale = true;
      cancel.current = null;
      window.clearTimeout(timer);
      if (pending) void app.CancelNextPrompt?.(tabId, request).catch(() => {});
    };
    cancel.current = stop;
    return stop;
  }, [enabled, tabId, session, turn, model, blocked, settling]);
  return { dismiss, suggestion: !blocked && !settling && enabled ? suggestion : "" };
}
