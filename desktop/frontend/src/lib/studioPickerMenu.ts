import { useCallback, useId, useLayoutEffect, useRef, useState } from "react";
import type { KeyboardEvent } from "react";
import { calculateAnchoredPopoverPosition } from "./anchoredPopoverPosition";

// Composer is also imported without a DOM by the desktop's Node tests.
if (typeof document !== "undefined") void import("../components/studioPicker.css");

const options = '[role="option"]:not(:disabled)';

type Action = "pick" | "refresh";

export function usePickerAction() {
  const [busy, setBusy] = useState<Action>();
  const [failure, setFailure] = useState<Action>();
  async function run(action: Action, callback: () => unknown) {
    if (busy) return;
    setFailure(undefined);
    setBusy(action);
    try {
      await callback();
    } catch {
      setFailure(action);
    } finally {
      setBusy(undefined);
    }
  }
  return { busy, failure, run };
}

export function useStudioPicker(locked = false) {
  const id = useId();
  const triggerRef = useRef<HTMLButtonElement>(null);
  const menuRef = useRef<HTMLDivElement>(null);
  const [expanded, setExpanded] = useState(false);
  const [space, setSpace] = useState(0);
  const open = expanded && !locked;

  const close = useCallback(() => {
    if (menuRef.current?.contains(document.activeElement)) triggerRef.current?.focus({ preventScroll: true });
    setExpanded(false);
  }, []);

  function show() {
    const rect = triggerRef.current?.getBoundingClientRect();
    if (locked || !rect) return;
    const available = Math.max(rect.top, window.innerHeight - rect.bottom) - 20;
    setSpace(Math.max(180, Math.floor(available)));
    setExpanded(true);
  }

  // AnchoredPopover debounces ResizeObserver to the next frame. When a short
  // placeholder is replaced by a long catalog, correct overflow before paint.
  useLayoutEffect(() => {
    if (!open) return;
    const popup = menuRef.current?.closest<HTMLElement>("[data-anchored-popover]");
    const anchor = triggerRef.current;
    if (!anchor || !popup || popup.dataset.ready !== "true") return;
    const height = popup.offsetHeight;
    if (popup.offsetTop + height <= window.innerHeight - 8) return;
    const { top } = calculateAnchoredPopoverPosition({
      anchor: anchor.getBoundingClientRect(), menu: new DOMRect(0, 0, popup.offsetWidth, height),
      align: "start", placement: "auto", offset: 8,
      viewportWidth: window.innerWidth, viewportHeight: window.innerHeight,
    });
    popup.style.top = `${top}px`;
  });

  useLayoutEffect(() => {
    if (locked) setExpanded(false);
    if (!open) return;
    let frame: number;
    function focusWhenReady() {
      const menu = menuRef.current;
      const target = menu?.querySelector<HTMLElement>("input") ??
        menu?.querySelector<HTMLElement>('[aria-selected="true"]') ??
        menu?.querySelector<HTMLElement>("button:not(:disabled)") ?? menu;
      // Reduced-motion CSS can still transition inherited visibility for a frame.
      if (!menu || !target || getComputedStyle(target).visibility !== "visible") {
        frame = requestAnimationFrame(focusWhenReady);
        return;
      }
      if (menu.contains(document.activeElement)) return;
      target.focus({ preventScroll: true });
      target.scrollIntoView({ block: "nearest" });
    }
    frame = requestAnimationFrame(focusWhenReady);
    const dismiss = (event: Event) => {
      const target = event.target;
      if (!(target instanceof Node) || triggerRef.current?.contains(target) ||
          menuRef.current?.closest("[data-anchored-popover]")?.contains(target)) return;
      setExpanded(false);
    };
    document.addEventListener("focusin", dismiss, true);
    document.addEventListener("pointerdown", dismiss, true);
    window.addEventListener("blur", close);
    return () => {
      cancelAnimationFrame(frame);
      document.removeEventListener("focusin", dismiss, true);
      document.removeEventListener("pointerdown", dismiss, true);
      window.removeEventListener("blur", close);
    };
  }, [open, locked, close]);

  function onKeyDown(event: KeyboardEvent<HTMLDivElement>) {
    // A key in a portal must not also act on the composer or global shortcuts.
    event.stopPropagation();
    if (!open || event.nativeEvent.isComposing || event.keyCode === 229 || event.defaultPrevented) return;
    if (event.key === "Escape") {
      event.preventDefault();
      close();
      return;
    }
    const menu = event.currentTarget;
    const target = document.activeElement;
    const items = Array.from(menu.querySelectorAll<HTMLButtonElement>(options));
    if (event.key === "Tab") {
      // The portal is at the end of body. Treat the listbox as one tab stop
      // and let native Tab continue from the trigger at either boundary.
      const option = items.find(item => item === target) ??
        items.find(item => item.getAttribute("aria-selected") === "true") ?? items[0];
      const stops = Array.from(menu.querySelectorAll<HTMLElement>("input,button:not(:disabled)"))
        .filter(item => !item.matches(options) || item === option);
      const next = stops[stops.findIndex(item => item === target) + (event.shiftKey ? -1 : 1)];
      if (!next) {
        close();
        return;
      }
      event.preventDefault();
      next.focus();
      return;
    }
    if (!items.length || event.altKey || event.metaKey || event.ctrlKey) return;
    const input = target instanceof HTMLInputElement;
    if (input && event.key === "Enter" && target.value.trim()) {
      event.preventDefault();
      // Identical model IDs can belong to different accounts or gateways.
      if (items.length === 1) items[0].click();
      else (items.find(item => item.getAttribute("aria-selected") === "true") ?? items[0]).focus();
      return;
    }
    const index = items.findIndex(item => item === target);
    let next: number;
    switch (event.key) {
      case "ArrowDown":
        next = input && !target.value.trim()
          ? Math.max(0, items.findIndex(item => item.getAttribute("aria-selected") === "true"))
          : (index + 1) % items.length;
        break;
      case "ArrowUp": next = index <= 0 ? items.length - 1 : index - 1; break;
      case "Home": if (input) return; next = 0; break;
      case "End": if (input) return; next = items.length - 1; break;
      default: return;
    }
    event.preventDefault();
    items[next].focus();
  }

  return {
    open, close, id, menuRef,
    trigger: {
      ref: triggerRef, "aria-controls": open ? id : undefined, "aria-expanded": open,
      onKeyDown(event: KeyboardEvent<HTMLButtonElement>) {
        if (event.key === "ArrowUp" || event.key === "ArrowDown") {
          event.preventDefault();
          show();
        }
      },
      onClick: () => open ? close() : show(),
    },
    panel: { ref: menuRef, id, tabIndex: -1, inert: !open, onKeyDown },
    popover: {
      open, anchorRef: triggerRef, onClose: close,
      style: space ? { maxHeight: `min(${space}px, var(--picker-limit), 100vh - 20px)` } : undefined,
    },
  };
}
