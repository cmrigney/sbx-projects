import { useEffect, useRef, useState } from "react";
import { APIError, type ChatImage, type ChatItem } from "../api";
import { Icon } from "../components";
import { useApp } from "../store";
import { Lightbox, type Loaded } from "./ReplyImages";

const extensions: Record<string, string> = { "image/jpeg": "jpg", "image/gif": "gif" };

/** Pictures the assistant showed together: one as large as fits, several side by side to compare. */
export function ChatImages({ images }: { images: ChatItem[] }) {
  // One shape for all of a group, so they line up.
  const first = images[0].image!;
  const ratio = first.width / first.height;
  return (
    <div className={`chat-images ${images.length > 1 ? "several" : ""}`}>
      {images.map((it) => (
        <Picture key={it.id} image={it.image!} caption={it.text ?? "Picture"} ratio={images.length > 1 ? Math.min(2, Math.max(0.5, ratio)) : ratio} />
      ))}
    </div>
  );
}

/** What the user attached: images as thumbnails, the rest by name. */
export function ChatFiles({ files }: { files: NonNullable<ChatItem["files"]> }) {
  return (
    <div className="chat-files">
      {files.map((f) =>
        f.image ? (
          <Picture key={f.name} image={f.image} caption={f.name} ratio={1} />
        ) : (
          <span key={f.name} className="chat-file">
            <Icon name="file" size={14} /> <span className="truncate">{f.name}</span>
          </span>
        ),
      )}
    </div>
  );
}

function Picture({ image, caption, ratio }: { image: ChatImage; caption: string; ratio: number }) {
  const { client } = useApp();
  const box = useRef<HTMLElement>(null);
  const [near, setNear] = useState(false);
  const [tries, setTries] = useState(0);
  const [loaded, setLoaded] = useState<Loaded & { type?: string }>({ state: "loading" });
  const [open, setOpen] = useState(false);
  const id = image.id;

  // A long chat has many, so each is read once it's about to be seen.
  useEffect(() => {
    if (!box.current || !("IntersectionObserver" in window)) return setNear(true);
    const seen = new IntersectionObserver((es) => es.some((e) => e.isIntersecting) && setNear(true), { rootMargin: "400px" });
    seen.observe(box.current);
    return () => seen.disconnect();
  }, []);

  useEffect(() => {
    if (!client || !near) return;
    const ctrl = new AbortController();
    let url: string | undefined;
    setLoaded({ state: "loading" });
    client.chatImage(id, ctrl.signal).then(
      (blob) => {
        if (ctrl.signal.aborted) return;
        url = URL.createObjectURL(blob);
        setLoaded({ state: "ok", url, type: blob.type });
      },
      (e: unknown) => {
        if (ctrl.signal.aborted) return;
        setLoaded(e instanceof APIError && e.status === 404 ? { state: "gone" } : { state: "error", message: e instanceof Error ? e.message : String(e) });
      },
    );
    return () => {
      ctrl.abort();
      if (url) URL.revokeObjectURL(url);
    };
  }, [client, near, id, tries]);

  return (
    <figure ref={box}>
      {/* Sized before it loads, so the chat doesn't jump. */}
      <div className="chat-image" style={{ aspectRatio: ratio, maxWidth: `${Math.round(360 * ratio)}px` }}>
        {loaded.state === "ok" ? (
          <button type="button" aria-label={`Open ${caption}`} onClick={() => setOpen(true)}>
            <img src={loaded.url} alt={caption} />
          </button>
        ) : loaded.state === "loading" ? (
          <span className="spinner" />
        ) : loaded.state === "gone" ? (
          <span className="chat-image-note">This picture isn't kept anymore</span>
        ) : (
          <button type="button" className="chat-image-note" onClick={() => setTries((n) => n + 1)}>
            <Icon name="warn" size={16} /> {loaded.message} Tap to try again.
          </button>
        )}
      </div>
      <figcaption>{caption}</figcaption>
      {open && loaded.state === "ok" && (
        <Lightbox path={`picture-${id}.${extensions[loaded.type ?? ""] ?? "png"}`} title={caption} url={loaded.url} onClose={() => setOpen(false)} />
      )}
    </figure>
  );
}
