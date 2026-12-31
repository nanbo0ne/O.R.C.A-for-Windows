import { useLayoutEffect, useRef, useState, type ReactNode } from "react";

type Props = {
  open: boolean;
  enabled?: boolean;
  children: () => ReactNode;
};

export function MotionChat({ open, enabled = true, children }: Props) {
  if (!enabled || typeof document === "undefined" || document.documentElement?.dataset?.study !== "a") {
    return open ? children() : null;
  }
  return <Fold open={open}>{children}</Fold>;
}

function Fold({ open, children }: Props) {
  const frame = useRef<HTMLDivElement>(null);
  const [retained, setRetained] = useState(open);

  useLayoutEffect(() => {
    if (open) {
      setRetained(true);
      return;
    }
    if (!retained) return;
    // Only wait for this frame, never nested folds or running status icons.
    const transitions = frame.current?.getAnimations?.() ?? [];
    if (!transitions.length) {
      setRetained(false);
      return;
    }
    let cancelled = false;
    Promise.allSettled(transitions.map((effect) => effect.finished)).then(() => {
      if (!cancelled) setRetained(false);
    });
    return () => { cancelled = true; };
  }, [open, retained]);

  return (
    <div ref={frame} className="motion-chat" data-open={open} inert={!open} aria-hidden={!open}>
      <div className="motion-chat__clip">{(open || retained) && children()}</div>
    </div>
  );
}
