export const INLINE_COMPLETION_KEY = "orca.composer.inlineCompletion";
export const INLINE_COMPLETION_EVENT = "orca:inline-completion-changed";

// Only the preference is shared. Drafts, matches and history are never stored here.
let memoryOnly: boolean | undefined;

export function getInlineCompletionEnabled(): boolean {
  if (memoryOnly !== undefined) return memoryOnly;
  try {
    return window.localStorage.getItem(INLINE_COMPLETION_KEY) !== "false";
  } catch {
    return true;
  }
}

export function setInlineCompletionEnabled(enabled: boolean): void {
  try {
    window.localStorage.setItem(INLINE_COMPLETION_KEY, String(enabled));
    memoryOnly = undefined;
  } catch {
    memoryOnly = enabled;
  }
  window.dispatchEvent(new CustomEvent(INLINE_COMPLETION_EVENT, { detail: { enabled } }));
}

export function subscribeInlineCompletion(notify: () => void): () => void {
  const onStorage = (event: StorageEvent) => {
    if (event.key === INLINE_COMPLETION_KEY || event.key === null) {
      memoryOnly = undefined;
      notify();
    }
  };
  window.addEventListener(INLINE_COMPLETION_EVENT, notify);
  window.addEventListener("storage", onStorage);
  return () => {
    window.removeEventListener(INLINE_COMPLETION_EVENT, notify);
    window.removeEventListener("storage", onStorage);
  };
}
