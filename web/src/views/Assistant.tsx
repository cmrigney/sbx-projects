import { Suspense, lazy, memo, useCallback, useEffect, useLayoutEffect, useRef, useState } from "react";
import Markdown from "react-markdown";
import remarkGfm from "remark-gfm";
import { maxChatLimit, type ChatItem, type ChatState, type Client } from "../api";
import { blocks, openAsk, useChat, type Chat } from "../chat";
import { Icon, MessageBox, StatusMark, go, useKeys } from "../components";
import { useApp } from "../store";
import { ChatFiles, ChatImages } from "./ChatImages";

const TerminalView = lazy(() => import("./Terminal").then((m) => ({ default: m.TerminalView })));

/**
 * The assistant: a button in the corner, and the chat it opens. On a wide
 * screen the chat floats over the app, which stays usable; on a phone it
 * covers it, and going back closes it.
 */
export function Assistant({ wide, viewing }: { wide: boolean; viewing?: string }) {
  const { client } = useApp();
  const { chat, error } = useChat(client);
  const [open, setOpen] = useState(false);
  const [shell, setShell] = useState(false);
  const [seen, setSeen] = useState(0);
  // Whether opening the chat added a step to the browser's history.
  const pushed = useRef(false);

  const show = useCallback(() => {
    if (!wide) {
      history.pushState({ chat: true }, "");
      pushed.current = true;
    }
    setOpen(true);
  }, [wide]);
  const close = useCallback(() => {
    if (pushed.current) history.back();
    else setOpen(false);
  }, []);
  useEffect(() => {
    const onPop = () => {
      if (!pushed.current) return;
      pushed.current = false;
      setShell(false);
      setOpen(false);
    };
    window.addEventListener("popstate", onPop);
    return () => window.removeEventListener("popstate", onPop);
  }, []);
  useKeys({ a: show }, !!chat && !open);

  const last = chat?.items[chat.items.length - 1]?.id ?? 0;
  useEffect(() => {
    // What was there when the page loaded isn't news.
    if (open || (seen === 0 && last > 0)) setSeen(last);
  }, [open, last, seen]);

  if (!client || !chat) return null;
  const waiting = chat.state.status === "waiting";
  const news = !open && chat.state.status === "idle" && last > seen;
  return (
    <>
      {!open && (
        <button className="chat-button" onClick={show} aria-label={waiting ? "Assistant, needs an answer" : news ? "Assistant, new reply" : "Assistant"}>
          <Icon name="assistant" size={24} />
          {waiting ? <span className="chat-dot ask" /> : news ? <span className="chat-dot" /> : chat.state.status !== "idle" && <span className="chat-dot busy" />}
        </button>
      )}
      {open && (
        <ChatPanel
          client={client}
          chat={chat}
          error={error}
          wide={wide}
          viewing={!!viewing}
          onSend={(text, files) => client.chatSend(text, viewing ? { sandbox: viewing } : {}, files)}
          onClose={close}
          onSignIn={() => setShell(true)}
          onOpen={(name) => go({ page: "sandbox", name }, pushed.current)}
        />
      )}
      {shell && (
        <Suspense fallback={<div className="term-page" />}>
          <TerminalView sandbox={null} shell onClose={() => setShell(false)} />
        </Suspense>
      )}
    </>
  );
}

const suggestions = ["What needs me right now?", "Summarize what my agents did today", "Start a sandbox to…"];

export function ChatPanel({
  client,
  chat,
  error,
  wide,
  viewing,
  onSend,
  onClose,
  onSignIn,
  onOpen,
}: {
  client: Client;
  chat: Chat;
  error?: string;
  wide: boolean;
  /** Whether a sandbox is open behind the chat. */
  viewing: boolean;
  onSend: (text: string, files: File[]) => Promise<unknown>;
  onClose: () => void;
  onSignIn: () => void;
  onOpen: (sandbox: string) => void;
}) {
  const { fail } = useApp();
  const { state, items } = chat;
  const [text, setText] = useState("");
  const [settings, setSettings] = useState(false);
  const [confirmNew, setConfirmNew] = useState(false);
  const input = useRef<HTMLTextAreaElement>(null);
  const body = useRef<HTMLDivElement>(null);
  const follow = useRef(true);
  const busy = state.status !== "idle";
  const ask = openAsk(chat);

  const run = async (fn: () => Promise<unknown>) => {
    try {
      await fn();
      return true;
    } catch (e) {
      fail(e instanceof Error ? e.message : String(e));
      return false;
    }
  };

  // Keeps the newest words in view, unless the reader has scrolled up.
  useLayoutEffect(() => {
    const el = body.current;
    if (el && follow.current) el.scrollTop = el.scrollHeight;
  }, [chat, settings]);

  useEffect(() => {
    if (matchMedia("(pointer: fine)").matches) input.current?.focus();
  }, []);

  return (
    <section
      className={`chat ${wide ? "" : "chat-full"}`}
      role="dialog"
      aria-label="Assistant"
      onKeyDown={(e) => {
        if (e.key !== "Escape") return;
        e.stopPropagation();
        if (settings || confirmNew) {
          setSettings(false);
          setConfirmNew(false);
        } else onClose();
      }}
    >
      <header className="chat-bar">
        <span className="chat-mark"><Icon name="assistant" size={18} /></span>
        <strong className="truncate">{state.title || "Assistant"}</strong>
        <button className="icon-btn" onClick={() => (items.length ? setConfirmNew(true) : setText(""))} disabled={!items.length} aria-label="New chat" title="New chat">
          <Icon name="plus" size={20} />
        </button>
        <button className="icon-btn" onClick={() => setSettings(!settings)} aria-label="Assistant settings" aria-expanded={settings} title="Settings">
          <Icon name="gear" size={20} />
        </button>
        <button className="icon-btn" onClick={onClose} aria-label="Close" title="Close">
          <Icon name="close" size={20} />
        </button>
      </header>

      {confirmNew && (
        <div className="chat-strip" role="alertdialog" aria-label="Start a new chat?">
          <p>Start a new chat? This one is cleared. Sandboxes it started keep running.</p>
          <div className="button-row">
            <button className="btn small" onClick={() => setConfirmNew(false)}>Cancel</button>
            <button
              className="btn small primary"
              onClick={() => {
                setConfirmNew(false);
                run(client.chatNew);
              }}
            >
              New chat
            </button>
          </div>
        </div>
      )}
      {settings && <Settings state={state} onChange={(s) => run(() => client.chatSettings(s))} />}

      <div
        className="chat-body"
        ref={body}
        onScroll={(e) => {
          const el = e.currentTarget;
          follow.current = el.scrollHeight - el.scrollTop - el.clientHeight < 40;
        }}
      >
        {items.length === 0 && (
          <div className="chat-empty">
            <h3>What can I help with?</h3>
            <p>Ask about any of your projects, start sandboxes on them, or work something out that belongs to none.</p>
            {suggestions.map((s) => (
              <button
                key={s}
                onClick={() => {
                  setText(s.replace("…", " "));
                  input.current?.focus();
                }}
              >
                {s}
              </button>
            ))}
          </div>
        )}
        {blocks(items).map((b) =>
          b.kind === "images" ? (
            <ChatImages key={b.id} images={b.images} />
          ) : b.kind === "steps" ? (
            <div key={b.id} className="chat-steps">
              {b.steps.map((s) => (
                <Step key={s.id} item={s} />
              ))}
              {b.sandboxes.map((name) => (
                <SandboxCard key={name} name={name} onOpen={onOpen} />
              ))}
            </div>
          ) : (
            <Entry
              key={b.item.id}
              item={b.item}
              onAnswer={b.item.id === ask?.id ? (option) => run(() => client.chatAnswer(b.item.id, option)) : undefined}
              onSignIn={onSignIn}
            />
          ),
        )}
        {(state.status === "starting" || state.status === "working") && (
          <p className="chat-status" role="status">
            <span className="dots"><span /><span /><span /></span>
            {state.detail || "Working"}
          </p>
        )}
      </div>

      {error && <p className="chat-offline">{error}</p>}
      <MessageBox
        input={input}
        className="chat-composer"
        text={text}
        setText={setText}
        placeholder={viewing ? "Ask about this sandbox, or anything" : "Ask anything"}
        label="Message the assistant"
        onSend={(message, files) => {
          follow.current = true;
          return run(() => onSend(message, files));
        }}
        onStop={busy ? () => run(client.chatCancel) : undefined}
      />
    </section>
  );
}

// Memoized, as every streamed word re-renders the chat.
const Entry = memo(
  function Entry({ item, onAnswer, onSignIn }: { item: ChatItem; onAnswer?: (option: string) => void; onSignIn: () => void }) {
    switch (item.kind) {
      case "user":
        return (
          <>
            {!!item.files?.length && <ChatFiles files={item.files} />}
            {item.text && <p className="chat-user">{item.text}</p>}
          </>
        );
      case "text":
        return (
          <div className="markdown chat-text">
            <Markdown
              remarkPlugins={[remarkGfm]}
              components={{
                a: ({ node: _, ...p }) => <a {...p} target="_blank" rel="noreferrer" />,
                table: ({ node: _, ...p }) => <div className="table-wrap"><table {...p} /></div>,
                // The page loads no images of its own.
                img: ({ src, alt }) => (src ? <a href={String(src)} target="_blank" rel="noreferrer">{alt || String(src)}</a> : <>{alt}</>),
              }}
            >
              {item.text ?? ""}
            </Markdown>
          </div>
        );
      case "ask":
        return (
          <div className="chat-ask">
            <p>{item.text}</p>
            {item.answer ? (
              <p className="muted small">{item.answer}</p>
            ) : (
              onAnswer && (
                <div className="button-row">
                  {item.options?.map((o, i) => (
                    <button key={o.id} className={`btn small ${i === 0 ? "primary" : ""}`} onClick={() => onAnswer(o.id)}>{o.label}</button>
                  ))}
                </div>
              )
            )}
          </div>
        );
      case "error":
        return (
          <div className="chat-error" role="alert">
            <p>{item.text}</p>
            {item.signIn && <button className="btn small" onClick={onSignIn}>Open a shell to sign in</button>}
          </div>
        );
      default:
        return <p className="chat-notice">{item.text}</p>;
    }
  },
  (a, b) => a.item === b.item && !a.onAnswer === !b.onAnswer,
);

function Step({ item }: { item: ChatItem }) {
  return (
    <div className={`chat-step ${item.status}`}>
      {item.status === "running" ? <span className="spinner small" /> : <span className="chat-step-mark" aria-label={item.status}>{item.status === "failed" ? "✗" : "✓"}</span>}
      <span>
        {item.title}
        {item.status === "failed" && item.text && <small>{item.text}</small>}
      </span>
    </div>
  );
}

/** A sandbox the assistant worked with, as it is now. */
function SandboxCard({ name, onOpen }: { name: string; onOpen: (name: string) => void }) {
  const { sandboxes, projects } = useApp();
  const s = sandboxes[name];
  if (!s) return <div className="chat-card gone">{name} is gone</div>;
  return (
    <button className="chat-card" onClick={() => onOpen(name)}>
      <StatusMark state={s.state} size={24} />
      <span>
        <strong className="truncate">{s.title || s.name}</strong>
        <small className="truncate">{[projects.find((p) => p.id === s.projectId)?.name, s.statusText].filter(Boolean).join(" · ")}</small>
      </span>
    </button>
  );
}

function Settings({ state, onChange }: { state: ChatState; onChange: (s: { model?: string; limit?: number }) => void }) {
  const models = state.models ?? [];
  return (
    <div className="chat-strip chat-settings">
      <label>
        Model
        <select value={state.model} onChange={(e) => onChange({ model: e.target.value })} disabled={!models.length}>
          <option value="">{models.length ? "Default" : "Known after the first message"}</option>
          {models.map((m) => (
            <option key={m.id} value={m.id}>{m.label}</option>
          ))}
        </select>
      </label>
      <label>
        Sandboxes it may run at once
        <select value={state.limit} onChange={(e) => onChange({ limit: Number(e.target.value) })}>
          {Array.from({ length: maxChatLimit }, (_, i) => i + 1).map((n) => (
            <option key={n}>{n}</option>
          ))}
        </select>
      </label>
    </div>
  );
}
