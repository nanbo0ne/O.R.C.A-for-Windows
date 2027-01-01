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

export function useNextPrompt(tabId: string | undefined, session: number | undefined,
  turn: string | undefined, model: string | undefined, blocked: boolean) {
  const enabled = useSyncExternalStore(subscribe, isEnabled, () => true);
  const [suggestion, setSuggestion] = useState("");
  const seen = useRef({ tabId, session, turn });
  const cancel = useRef<(() => void) | null>(null);
  const dismiss = useCallback(() => {
    cancel.current?.();
    setSuggestion("");
  }, []);

  useLayoutEffect(() => {
    const previous = seen.current;
    seen.current = { tabId, session, turn };
    setSuggestion("");
    if (previous.turn === turn || previous.tabId !== tabId || previous.session !== session ||
        !enabled || blocked || !tabId || !turn || !model || !app.PredictNextPrompt) return;
    const request = crypto.randomUUID();
    let pending = false;
    let stale = false;
    // Let queued sends and session changes settle first. No editor text
    // crosses this boundary, even if a request was already in flight.
    const timer = window.setTimeout(async () => {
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
  }, [enabled, tabId, session, turn, model, blocked]);
  return { enabled, toggle, dismiss, suggestion: !blocked && enabled ? suggestion : "" };
}
