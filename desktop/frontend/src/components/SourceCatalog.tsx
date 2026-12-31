import { exitDelay } from "../lib/windowsMotion";
import { useDeferredClose } from "../lib/useMountTransition";
import { useEffect, useRef, useState } from "react";
import { Check, ChevronDown, ChevronUp, Plus, Search, X } from "lucide-react";
import { useI18n } from "../lib/i18n";

interface CatalogProps {
  available: string[];
  selected: string[];
  onApply: (models: string[]) => void;
  onDismiss: () => void;
}

export function SourceCatalog({ available, selected, onApply, onDismiss: finish }: CatalogProps) {
  const { status: dialogPhase, requestClose: onDismiss } = useDeferredClose(finish, exitDelay());
  const zh = useI18n().locale === "zh";
  const dialog = useRef<HTMLDialogElement>(null);
  const [query, setQuery] = useState("");
  const [draft, setDraft] = useState(() => new Set(selected));
  const [manual, setManual] = useState<string[]>([]);
  const ids = Array.from(new Set([...selected, ...manual, ...available]));
  const term = query.trim();
  const hits = ids.filter(id => id.toLowerCase().includes(term.toLowerCase()));
  const extra = [...new Set(term.split(/[,，\s]+/).filter(id => id && !ids.includes(id)))];
  const all = hits.length > 0 && hits.every(id => draft.has(id));
  const toggle = (items: string[], enable: boolean) => {
    const next = new Set(draft);
    for (const id of items) {
      if (enable) next.add(id);
      else next.delete(id);
    }
    setDraft(next);
  };

  useEffect(() => {
    const node = dialog.current!;
    node.showModal();
    node.querySelector("input")?.focus();
    return () => node.close();
  }, []);

  return <dialog data-state={dialogPhase} className="source-catalog" ref={dialog} aria-modal="true"
    aria-label={zh ? "选择模型" : "Select models"}
    onCancel={e => { e.preventDefault(); e.stopPropagation(); onDismiss(); }}
    onKeyDown={e => e.stopPropagation()}>
    <div className="source-catalog__row">
      <strong>{zh ? "选择模型" : "Select models"}</strong>
      <button type="button" className="btn btn--ghost" onClick={onDismiss} aria-label={zh ? "关闭" : "Close"}><X size={16}/></button>
    </div>
    <div className="source-catalog__search">
      <Search size={15}/>
      <input type="search" value={query} autoComplete="off" spellCheck={false}
        placeholder={zh ? "搜索模型或输入模型 ID" : "Search or enter a model ID"}
        onKeyDown={e => { if (e.key === "Enter") e.preventDefault(); }}
        onChange={e => setQuery(e.target.value)}/>
    </div>
    <div className="source-catalog__row">
      <span>{zh ? `已选 ${draft.size} 个模型` : `${draft.size} selected`}</span>
      <button type="button" className="btn btn--ghost btn--small" disabled={!hits.length} onClick={() => toggle(hits, !all)}>
        {all ? (zh ? "取消全选" : "Deselect all") : (zh ? "全选" : "Select all")}{term && (zh ? "匹配项" : " matches")}
      </button>
    </div>
    <div className="source-catalog__list">
      {!!extra.length && <button type="button" className="btn btn--ghost" onClick={() => {
        setManual([...manual, ...extra]); toggle(extra, true); setQuery("");
      }}><Plus size={15}/>{zh ? "手动添加" : "Add manually"} {extra.length === 1 ? extra[0] : extra.length}</button>}
      {hits.map(id => <label key={id}>
        <input type="checkbox" checked={draft.has(id)} onChange={e => toggle([id], e.target.checked)}/>
        <span>{id}</span>
      </label>)}
      {!hits.length && !term && <p>{zh ? "填写服务商提供的模型 ID" : "Enter an ID from the provider"}</p>}
    </div>
    <div className="source-catalog__actions">
      <button type="button" className="btn" onClick={onDismiss}>{zh ? "取消" : "Cancel"}</button>
      <button type="button" className="btn btn--primary" onClick={() => onApply([...draft])}><Check size={14}/>{zh ? "更新列表" : "Update list"}</button>
    </div>
  </dialog>;
}

export function SelectedModels({ ids, disabled, onChange }: {
  ids: string[]; disabled: boolean; onChange: (ids: string[]) => void;
}) {
  const zh = useI18n().locale === "zh";
  function move(index: number, by: number) {
    const copy = [...ids];
    copy.splice(index + by, 0, ...copy.splice(index, 1));
    onChange(copy);
  }
  return <div className="source-models">{ids.map((id, index) => <div key={id}>
    <span title={id}>{id}</span>
    {ids.length > 1 && <>
      <button type="button" disabled={disabled || !index} title={zh ? "上移" : "Move up"} onClick={() => move(index, -1)}><ChevronUp size={15}/></button>
      <button type="button" disabled={disabled || index === ids.length - 1} title={zh ? "下移" : "Move down"} onClick={() => move(index, 1)}><ChevronDown size={15}/></button>
    </>}
    <button type="button" disabled={disabled} title={zh ? "移除" : "Remove"} aria-label={(zh ? "移除 " : "Remove ") + id}
      onClick={() => onChange(ids.filter(v => v !== id))}><X size={15}/></button>
  </div>)}</div>;
}
