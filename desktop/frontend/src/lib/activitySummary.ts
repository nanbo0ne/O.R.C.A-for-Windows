import type { DictKey, Translator } from "./i18n";
import type { Item } from "./useController";

type Tool = Extract<Item, { kind: "tool" }>;

// Only use the tool category, never arguments, output, or reasoning text.
function toolLabel(tool: Tool, done: boolean): DictKey {
  if (tool.isShell || tool.name === "bash") return done ? "activity.commandResult" : "activity.command";
  if (tool.name.startsWith("browser_") || tool.name === "web_fetch") return done ? "activity.browseResult" : "activity.browse";
  switch (tool.name) {
    case "web_search": return done ? "activity.searchResult" : "activity.search";
    case "read_file": return done ? "activity.readResult" : "activity.read";
    case "grep":
    case "glob":
    case "ls": return done ? "activity.filesResult" : "activity.files";
    case "edit_file":
    case "multi_edit":
    case "write_file": return done ? "activity.editResult" : "activity.edit";
    case "task": return done ? "activity.done" : "activity.delegate";
    default: return done ? "activity.done" : "process.compact.tool";
  }
}

export function activitySummary(t: Translator, items: readonly Item[], answering: boolean): string {
  let current: DictKey | undefined;
  let previous: DictKey | undefined;
  for (let i = items.length - 1; i >= 0; i--) {
    const item = items[i];
    if (item.kind === "user" || item.kind === "turn_stats") break;
    if (item.kind === "compaction" && item.pending) return t("process.compact.compacting");
    if (item.kind !== "tool" || item.parentId) continue;
    if (item.status === "running") current ??= toolLabel(item, false);
    else if (!previous) {
      previous = item.status === "error" ? "activity.failed" : item.status === "stopped" ? "activity.stopped" : toolLabel(item, true);
    }
  }
  if (!current && answering) return t("process.compact.answering");
  if (!previous) return t(current ?? "process.compact.thinking");
  return t("activity.sequence", { previous: t(previous), current: t(current ?? "activity.next") });
}
