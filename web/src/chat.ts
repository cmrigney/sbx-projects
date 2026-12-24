import { useCallback, useEffect, useState } from "react";
import { APIError, type ChatEvent, type ChatItem, type ChatState, type Client } from "./api";

export interface Chat {
  state: ChatState;
  items: ChatItem[];
}

/** Applies an event: a snapshot starts over, a change adds or replaces items. */
export function applyChat(prev: Chat | null, e: ChatEvent): Chat {
  const items = e.type === "snapshot" || !prev ? [] : [...prev.items];
  for (const it of e.items ?? []) {
    const i = items.findIndex((x) => x.id === it.id);
    if (i >= 0) items[i] = it;
    else items.push(it);
  }
  items.sort((a, b) => a.id - b.id);
  return { state: e.state, items };
}

/** The chat as blocks: steps in a row are one, with each sandbox they touched shown once, and so are pictures. */
export type Block = { kind: "item"; item: ChatItem } | { kind: "images"; id: number; images: ChatItem[] } | { kind: "steps"; id: number; steps: ChatItem[]; sandboxes: string[] };

export function blocks(items: ChatItem[]): Block[] {
  const out: Block[] = [];
  for (const item of items) {
    const last = out[out.length - 1];
    if (item.kind === "image" && item.image) {
      if (last?.kind === "images") last.images.push(item);
      else out.push({ kind: "images", id: item.id, images: [item] });
      continue;
    }
    if (item.kind !== "tool") {
      out.push({ kind: "item", item });
      continue;
    }
    let steps = last;
    if (steps?.kind !== "steps") {
      steps = { kind: "steps", id: item.id, steps: [], sandboxes: [] };
      out.push(steps);
    }
    steps.steps.push(item);
    if (item.sandbox && !steps.sandboxes.includes(item.sandbox)) steps.sandboxes.push(item.sandbox);
  }
  return out;
}

/** The oldest question still waiting for the user. */
export function openAsk(chat: Chat | null): ChatItem | undefined {
  return chat?.state.status === "waiting" ? chat.items.find((it) => it.kind === "ask" && !it.answer) : undefined;
}

/**
 * Follows the chat while the page is visible, whether or not it's open, so
 * the button can say when the assistant needs an answer. Chat is null until
 * the first event, and stays so with a server that has no assistant.
 */
export function useChat(client: Client | null) {
  const [chat, setChat] = useState<Chat | null>(null);
  const [error, setError] = useState<string>();
  const apply = useCallback((e: ChatEvent) => {
    setError(undefined);
    setChat((c) => applyChat(c, e));
  }, []);

  useEffect(() => {
    if (!client) return;
    let ctrl: AbortController | null = null;
    let timer: number | undefined;
    let failures = 0;
    const run = async () => {
      if (document.hidden) return;
      const mine = (ctrl = new AbortController());
      try {
        await client.chatEvents((e) => {
          failures = 0;
          apply(e);
        }, mine.signal);
      } catch (e) {
        if (mine.signal.aborted) return;
        // An older server, or one this browser must pair with again.
        if (e instanceof APIError && (e.status === 404 || e.signedOut)) {
          setChat(null);
          return;
        }
        failures++;
        setError(e instanceof Error ? e.message : String(e));
      }
      if (!mine.signal.aborted) timer = window.setTimeout(run, Math.min(1000 * Math.max(failures, 1), 10000));
    };
    const onVisibility = () => {
      clearTimeout(timer);
      ctrl?.abort();
      run();
    };
    document.addEventListener("visibilitychange", onVisibility);
    run();
    return () => {
      clearTimeout(timer);
      ctrl?.abort();
      document.removeEventListener("visibilitychange", onVisibility);
    };
  }, [client, apply]);

  return { chat, error };
}
