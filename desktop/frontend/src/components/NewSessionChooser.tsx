import { exitDelay } from "../lib/windowsMotion";
import { useEffect, useMemo, useRef, useState } from "react";
import { ArrowUpRight, Folder, FolderOpen, FilePenLine, Globe, Search, Sparkles, X } from "lucide-react";
import { app } from "../lib/bridge";
import { loadComposerDraft } from "../lib/composerDraftPersistence";
import type { ProjectNode, TabMeta } from "../lib/types";
import { useT } from "../lib/i18n";
import { useMountTransition } from "../lib/useMountTransition";

type NewSessionScope = "global" | "project";

interface ProjectChoice {
  key: string;
  label: string;
  root: string;
}

function collectProjects(nodes: ProjectNode[]): ProjectChoice[] {
  const out: ProjectChoice[] = [];
  const seen = new Set<string>();
  const visit = (node: ProjectNode) => {
    if (node.kind === "project" && node.root && !seen.has(node.root)) {
      seen.add(node.root);
      out.push({ key: node.key || node.root, label: node.label || node.root, root: node.root });
    }
    for (const child of node.children ?? []) visit(child);
  };
  for (const node of nodes) visit(node);
  return out;
}

function rootTail(root: string): string {
  const cleaned = root.replace(/[\\/]+$/, "");
  const parts = cleaned.split(/[\\/]/).filter(Boolean);
  return parts[parts.length - 1] || root;
}

export function NewSessionChooser({
  open,
  onClose,
  onChoose,
  onResumeDraft,
  onPickProjectFolder,
}: {
  open: boolean;
  onClose: () => void;
  onChoose: (scope: NewSessionScope, workspaceRoot: string) => Promise<void> | void;
  onResumeDraft: (tabId: string) => Promise<void>;
  onPickProjectFolder: () => Promise<void> | void;
}) {
  const t = useT();
  const { mounted, status } = useMountTransition(open, exitDelay(180));
  const [projects, setProjects] = useState<ProjectChoice[]>([]);
  const [drafts, setDrafts] = useState<Array<{ tab: TabMeta; preview: string }>>([]);
  const [query, setQuery] = useState("");
  const [busyKey, setBusyKey] = useState<string | null>(null);
  const searchRef = useRef<HTMLInputElement>(null);

  useEffect(() => {
    if (!open) return;
    let cancelled = false;
    setQuery("");
    setBusyKey(null);
    requestAnimationFrame(() => searchRef.current?.focus());
    setDrafts([]);
    void app.ListTabs().then((tabs) => {
      if (cancelled) return;
      setDrafts((tabs ?? []).flatMap(tab => {
        if (!tab.draft || tab.active) return [];
        const saved = loadComposerDraft(tab.id);
        const preview = saved?.text.trim() || tab.goal?.trim() || "";
        if (!preview && !tab.draftHasPages && !saved?.attachments.length && !saved?.sessionRefs.length && !saved?.workspaceRefs.length) return [];
        return [{ tab, preview: preview.replace(/\s+/g, " ").slice(0, 120) }];
      }));
    }).catch(() => { /* Drafts are optional; the folder picker still works. */ });
    void app.ListProjectTree()
      .then((nodes) => {
        if (!cancelled) setProjects(collectProjects(Array.isArray(nodes) ? nodes : []));
      })
      .catch(() => {
        if (!cancelled) setProjects([]);
      });
    return () => {
      cancelled = true;
    };
  }, [open]);

  useEffect(() => {
    if (!mounted) return;
    const onKey = (event: KeyboardEvent) => {
      if (event.key === "Escape") {
        event.preventDefault();
        onClose();
      }
    };
    document.addEventListener("keydown", onKey);
    return () => document.removeEventListener("keydown", onKey);
  }, [mounted, onClose]);

  const filteredProjects = useMemo(() => {
    const q = query.trim().toLowerCase();
    if (!q) return projects;
    return projects.filter((project) => `${project.label}\n${project.root}`.toLowerCase().includes(q));
  }, [projects, query]);

  if (!mounted) return null;

  const runChoice = async (key: string, action: () => Promise<void> | void) => {
    if (busyKey !== null) return;
    setBusyKey(key);
    try {
      await action();
    } finally {
      setBusyKey(null);
    }
  };

  const choose = (scope: NewSessionScope, workspaceRoot: string, key: string) =>
    runChoice(key, () => onChoose(scope, workspaceRoot));

  return (
    <div className="new-session-backdrop" data-state={status} onMouseDown={onClose}>
      <section className="new-session" data-state={status} role="dialog" aria-modal="true" aria-labelledby="new-session-title" onMouseDown={(event) => event.stopPropagation()}>
        <button className="new-session__close" type="button" aria-label={t("common.close")} onClick={onClose}>
          <X size={16} />
        </button>

        <div className="new-session__hero">
          <div className="new-session__mark" aria-hidden="true">
            <Sparkles size={20} />
          </div>
          <h2 id="new-session-title">{t("newSession.title")}</h2>
        </div>

        <button
          type="button"
          className="new-session__primary"
          disabled={busyKey !== null}
          onClick={() => void choose("global", "", "global")}
        >
          <span className="new-session__icon"><Folder size={17} /></span>
          <span className="new-session__body">
            <strong>{t("newSession.independent")}</strong>
            <span>{t("newSession.independentHint")}</span>
          </span>
          <ArrowUpRight size={16} />
        </button>

        {!query.trim() && drafts.length > 0 && (
          <>
            <div className="new-session__section-title">{t("newSession.resumeDraft")}</div>
            <div className="new-session__projects new-session__drafts">
              {drafts.map(({ tab, preview }) => (
                <button
                  key={tab.id}
                  className="new-session__project"
                  type="button"
                  disabled={busyKey !== null}
                  onClick={() => void runChoice(tab.id, () => onResumeDraft(tab.id))}
                >
                  <span className="new-session__icon">
                    {tab.draftHasPages ? <Globe size={16} /> : <FilePenLine size={16} />}
                  </span>
                  <span className="new-session__body">
                    <strong>{preview || (tab.draftHasPages ? t("newSession.browserDraft") : t("newSession.attachmentDraft"))}</strong>
                    <span>{tab.scope === "project" ? tab.workspaceRoot : t("newSession.independent")}</span>
                  </span>
                </button>
              ))}
            </div>
          </>
        )}

        <div className="new-session__search">
          <Search size={15} />
          <input
            ref={searchRef}
            value={query}
            onChange={(event) => setQuery(event.currentTarget.value)}
            placeholder={t("newSession.searchPlaceholder")}
          />
        </div>

        <div className="new-session__section-title">{t("newSession.projects")}</div>
        <div className="new-session__projects">
          {filteredProjects.length > 0 ? (
            filteredProjects.map((project) => (
              <button
                key={project.key}
                type="button"
                className="new-session__project"
                disabled={busyKey !== null}
                onClick={() => void choose("project", project.root, project.key)}
              >
                <span className="new-session__icon new-session__icon--project"><FolderOpen size={17} /></span>
                <span className="new-session__body">
                  <strong>{project.label || rootTail(project.root)}</strong>
                  <span>{project.root}</span>
                </span>
              </button>
            ))
          ) : (
            <div className="new-session__empty">{projects.length === 0 ? t("newSession.noProjects") : t("newSession.noProjectMatches")}</div>
          )}
        </div>

        <button type="button" className="new-session__folder" disabled={busyKey !== null} onClick={() => void runChoice("pick-project", onPickProjectFolder)}>
          <FolderOpen size={16} />
          <span>{t("newSession.pickProjectFolder")}</span>
        </button>
      </section>
    </div>
  );
}
