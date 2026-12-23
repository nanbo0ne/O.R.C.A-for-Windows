import { useCallback, useEffect, useRef, useState } from "react";
import { Eraser, Send, Square } from "lucide-react";
import { app } from "../lib/bridge";
import { useT } from "../lib/i18n";
import type { SideChatMessage } from "../lib/types";
import { Markdown } from "./Markdown";

export function SideChatMessages({ messages, busy }: { messages: readonly SideChatMessage[]; busy: boolean }) {
  const t = useT();
  const listRef = useRef<HTMLDivElement>(null);
  const follow = useRef(true);

  useEffect(() => {
    if (busy) follow.current = true;
  }, [busy]);

  useEffect(() => {
    const list = listRef.current;
    if (list && follow.current) list.scrollTop = list.scrollHeight;
  }, [messages, busy]);

  useEffect(() => {
    const list = listRef.current;
    if (!list?.firstElementChild || typeof ResizeObserver === "undefined") return;
    // Deferred Markdown, highlighted code and a reopened dock can all change height.
    const observer = new ResizeObserver(() => {
      if (follow.current) list.scrollTop = list.scrollHeight;
    });
    observer.observe(list);
    observer.observe(list.firstElementChild);
    return () => observer.disconnect();
  }, []);

  return (
    <div
      className="side-chat__messages"
      ref={listRef}
      role="log"
      aria-label={t("sideChat.title")}
      onScroll={({ currentTarget: list }) => {
        if (list.clientHeight) follow.current = list.scrollHeight - list.scrollTop - list.clientHeight < 32;
      }}
    >
      <div>
        {!messages.length && !busy && <div className="side-chat__empty">{t("sideChat.empty")}</div>}
        {messages.map((message) => (
          <div className={`side-chat__msg side-chat__msg--${message.role}`} key={message.id}>
            <div className="side-chat__bubble">
              {message.role === "assistant" ? <Markdown text={message.content} /> : message.content}
            </div>
          </div>
        ))}
        {busy && (
          <div className="side-chat__msg side-chat__msg--assistant">
            <div className="side-chat__bubble side-chat__bubble--loading">{t("sideChat.loading")}</div>
          </div>
        )}
      </div>
    </div>
  );
}

export function SideChatPanel({ tabId }: { tabId?: string }) {
  const t = useT();
  const [messages, setMessages] = useState<SideChatMessage[]>([]);
  const [input, setInput] = useState("");
  const [busy, setBusy] = useState(false);
  const [err, setErr] = useState("");
  const safeMessages = Array.isArray(messages) ? messages : [];

  const load = useCallback(async () => {
    if (!tabId) {
      setMessages([]);
      return;
    }
    try {
      const next = await app.ListSideChat(tabId);
      setMessages(Array.isArray(next) ? next : []);
    } catch (e) {
      setMessages([]);
      setErr(String((e as Error)?.message ?? e));
    }
  }, [tabId]);

  useEffect(() => {
    setErr("");
    void load();
  }, [load]);

  const send = async () => {
    const text = input.trim();
    if (!tabId || !text || busy) return;
    setInput("");
    setBusy(true);
    setErr("");
    const optimistic: SideChatMessage = { id: `pending-${Date.now()}`, role: "user", content: text, createdAt: Date.now() };
    setMessages((current) => [...current, optimistic]);
    try {
      await app.SendSideChat(tabId, text);
    } catch (e) {
      setErr(String((e as Error)?.message ?? e));
    } finally {
      await load();
      setBusy(false);
    }
  };

  const stop = async () => {
    if (!tabId) return;
    try {
      await app.CancelSideChat(tabId);
    } catch (e) {
      setErr(String((e as Error)?.message ?? e));
    }
  };

  const clear = async () => {
    if (!tabId || busy) return;
    try {
      await app.ClearSideChat(tabId);
      setMessages([]);
      setErr("");
    } catch (e) {
      setErr(String((e as Error)?.message ?? e));
    }
  };

  return (
    <section className="side-chat" aria-label={t("sideChat.title")}>
      <header className="side-chat__head">
        <div>
          <h2>{t("sideChat.title")}</h2>
          <p>{t("sideChat.summary")}</p>
        </div>
        <button type="button" className="side-chat__icon" disabled={!tabId || busy || safeMessages.length === 0} onClick={() => void clear()} aria-label={t("sideChat.clear")} title={t("sideChat.clear")}>
          <Eraser size={14} />
        </button>
      </header>
      {err && <div className="side-chat__error" role="alert">{err}</div>}
      <SideChatMessages key={tabId} messages={safeMessages} busy={busy} />
      <form
        className="side-chat__composer"
        onSubmit={(event) => {
          event.preventDefault();
          void send();
        }}
      >
        <textarea
          value={input}
          disabled={!tabId}
          aria-label={t("sideChat.placeholder")}
          placeholder={t("sideChat.placeholder")}
          onChange={(event) => setInput(event.target.value)}
          onKeyDown={(event) => {
            if (event.key === "Enter" && !event.shiftKey && !event.nativeEvent.isComposing && event.keyCode !== 229) {
              event.preventDefault();
              void send();
            }
          }}
        />
        {busy ? (
          <button type="button" className="side-chat__send" onClick={() => void stop()} aria-label={t("sideChat.stop")} title={t("sideChat.stop")}>
            <Square size={14} />
          </button>
        ) : (
          <button type="submit" className="side-chat__send" disabled={!input.trim() || !tabId} aria-label={t("sideChat.send")} title={t("sideChat.send")}>
            <Send size={14} />
          </button>
        )}
      </form>
    </section>
  );
}
