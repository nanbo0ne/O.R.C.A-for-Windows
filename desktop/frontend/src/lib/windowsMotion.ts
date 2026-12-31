export function windowsMotion(): boolean {
  return typeof document !== "undefined" && document.documentElement?.dataset?.study === "a";
}

export function exitDelay(fallback = 0): number {
  return windowsMotion() ? 115 : fallback;
}
