import { useCallback, useEffect, useLayoutEffect, useRef, useState, type ReactNode } from "react";
import { createPortal } from "react-dom";

export const menuStudyA = () =>
  typeof document !== "undefined" && document.documentElement?.dataset?.study === "a";

export const anchoredPopoverCloseMs = () => menuStudyA() ? 115 : 140;

// The portal handles ordinary exits. Only a deferred command needs to lock
// the trigger, including keyboard opens, until the command has run.
export function useAnchoredMenu({ locked = false, onOpen, onDismiss, tabId }: {
  locked?: boolean;
  onOpen?: () => void;
  onDismiss?: () => void;
  tabId?: string;
} = {}) {
  const [open, setOpen] = useState(false);
  const [closing, setClosing] = useState(false);
  const timer = useRef<number | null>(null);
  const clearTimer = useCallback(() => {
    if (timer.current !== null) window.clearTimeout(timer.current);
    timer.current = null;
  }, []);

  const scope = menuStudyA() ? tabId : undefined;
  useLayoutEffect(() => {
    setOpen(false);
    setClosing(false);
    return clearTimer;
  }, [scope, clearTimer]);
  useEffect(() => {
    if (!locked) return;
    clearTimer();
    setOpen(false);
    setClosing(false);
  }, [locked, clearTimer]);

  function openMenu() {
    if (locked || (menuStudyA() && timer.current !== null)) return;
    clearTimer();
    setClosing(false);
    setOpen(true);
    onOpen?.();
  }

  function closeMenu(afterClose?: () => void) {
    const animated = menuStudyA();
    if (animated && timer.current !== null) return;
    onDismiss?.();
    clearTimer();
    if (animated) {
      setOpen(false);
      if (!afterClose) return;
      setClosing(true);
    } else {
      setClosing(true);
      window.requestAnimationFrame(() => setOpen(false));
    }
    const reduced = window.matchMedia("(prefers-reduced-motion: reduce)").matches;
    timer.current = window.setTimeout(() => {
      timer.current = null;
      setClosing(false);
      afterClose?.();
    }, reduced ? 0 : anchoredPopoverCloseMs());
  }

  return { open, closing, openMenu, closeMenu };
}

// Keep the last live element for the exit, never rebuild it from cleared
// selection, coordinates or file data. The portal must outlive its content.
export function MotionMenu({ children, portal = false }: { children: ReactNode; portal?: boolean }) {
  const active = menuStudyA();
  const visible = Boolean(children);
  const [held, setHeld] = useState<ReactNode>(null);
  useLayoutEffect(() => {
    if (active && visible) {
      setHeld(children);
      return;
    }
    if (!held) return;
    const reduced = window.matchMedia("(prefers-reduced-motion: reduce)");
    if (!active || reduced.matches) {
      setHeld(null);
      return;
    }
    const finish = () => setHeld(null);
    const timer = window.setTimeout(finish, 140);
    reduced.addEventListener("change", finish);
    return () => {
      window.clearTimeout(timer);
      reduced.removeEventListener("change", finish);
    };
  }, [active, visible, children, held]);

  if (!visible && !(active && held)) return null;
  const surface = active ? (
    <div style={{ display: "contents" }} data-motion-menu={visible ? "open" : "closing"}
      inert={!visible} aria-hidden={!visible || undefined}>
      {visible ? children : held}
    </div>
  ) : children;
  return portal ? createPortal(surface, document.body) : surface;
}
