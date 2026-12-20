import { createContext } from "react";

export interface PathHandlers {
  open: (path: string) => void;
  reveal: (path: string) => void;
  addToChat: (path: string) => void;
}

export const PathActions = createContext<PathHandlers | null>(null);

// A Markdown target is not proof of delivery. Both ordinary relative paths
// and present links go through the same tab-bound checks in the host.
export function localPathFromHref(href: string | undefined): string | null {
  const raw = (href ?? "").trim();
  const delivery = raw.startsWith("#orca-file/");
  const target = delivery ? raw.slice("#orca-file/".length) : raw.replace(/^\.\//, "");
  if (!delivery && (/[?#]/.test(target) || !/\.[a-z0-9]{1,12}$/i.test(target))) return null;
  try {
    const parts = target.split("/").map(decodeURIComponent);
    if (parts.some(p => !p || p.startsWith(".") || /[\\/:<>|"?*\p{Cc}\p{Cf}\u2028\u2029]/u.test(p) || /[. ]$/.test(p))) return null;
    return parts.join("/");
  } catch {
    return null;
  }
}
