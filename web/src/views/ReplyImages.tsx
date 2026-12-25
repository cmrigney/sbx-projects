import { useEffect, useState } from "react";
import { createPortal } from "react-dom";
import remarkGfm from "remark-gfm";
import remarkParse from "remark-parse";
import { unified } from "unified";
import { APIError } from "../api";
import { useApp } from "../store";
import { Icon } from "../components";

/** How far along one image is: still coming, shown, deleted since, or failed. */
export type Loaded =
  | { state: "loading" }
  | { state: "ok"; url: string }
  | { state: "gone" }
  | { state: "error"; message: string };

/**
 * Reads the reply's images out of the sandbox as object URLs, as an <img>
 * can't send the token. The URLs are let go when the reply closes.
 */
export function useReplyImages(sandbox: string, paths: string[]): Record<string, Loaded> {
  const { client } = useApp();
  const [loaded, setLoaded] = useState<Record<string, Loaded>>({});
  const key = paths.join("\n");
  useEffect(() => {
    const list = key ? key.split("\n") : [];
    if (!client || list.length === 0) return;
    const ctrl = new AbortController();
    const urls: string[] = [];
    setLoaded(Object.fromEntries(list.map((p) => [p, { state: "loading" }])));
    for (const p of list) {
      client.image(sandbox, p, ctrl.signal).then(
        (blob) => {
          if (ctrl.signal.aborted) return;
          const url = URL.createObjectURL(blob);
          urls.push(url);
          setLoaded((l) => ({ ...l, [p]: { state: "ok", url } }));
        },
        (e: unknown) => {
          if (ctrl.signal.aborted) return;
          const gone = e instanceof APIError && e.status === 404;
          setLoaded((l) => ({ ...l, [p]: gone ? { state: "gone" } : { state: "error", message: e instanceof Error ? e.message : String(e) } }));
        },
      );
    }
    return () => {
      ctrl.abort();
      urls.forEach((u) => URL.revokeObjectURL(u));
    };
  }, [client, sandbox, key]);
  return loaded;
}

// The same parser the reply is rendered with, so the images it finds are
// the ones the renderer draws.
const parser = unified().use(remarkParse).use(remarkGfm);

type MdNode = { type: string; url?: string; identifier?: string; children?: MdNode[] };

/**
 * The image paths a reply shows where it writes them, as ![alt](path) or
 * ![alt][ref]. Image syntax in code, or that the parser doesn't take as an
 * image, isn't one, so those paths are left to the gallery.
 */
export function inlineImages(markdown: string): Set<string> {
  const urls = new Set<string>();
  const defs = new Map<string, string>();
  const refs: string[] = [];
  const walk = (n: MdNode) => {
    if (n.type === "image" && n.url) urls.add(n.url);
    else if (n.type === "imageReference" && n.identifier) refs.push(n.identifier);
    else if (n.type === "definition" && n.identifier && n.url) defs.set(n.identifier, n.url);
    n.children?.forEach(walk);
  };
  walk(parser.parse(markdown) as MdNode);
  for (const r of refs) {
    const url = defs.get(r);
    if (url) urls.add(url);
  }
  return urls;
}

/**
 * The path an <img> the renderer drew stands for, if it is one of paths.
 * The renderer percent-encodes the path into src, as /tmp/caf%C3%A9.png.
 */
export function inlinePath(src: string, paths: Set<string>): string | undefined {
  if (paths.has(src)) return src;
  try {
    const decoded = decodeURIComponent(src);
    if (paths.has(decoded)) return decoded;
  } catch {
    // Not percent-encoding after all.
  }
  return undefined;
}

const baseName = (p: string) => p.slice(p.lastIndexOf("/") + 1);

/** One image from the reply, shown at a size that fits the text. Tapping it opens it full screen. */
export function ReplyImage({ path, loaded, alt, onOpen }: { path: string; loaded?: Loaded; alt?: string; onOpen: (path: string) => void }) {
  const name = baseName(path);
  if (!loaded || loaded.state === "loading") {
    return (
      <span className="reply-image placeholder" title={path}>
        <span className="spinner" />
      </span>
    );
  }
  if (loaded.state === "gone") {
    return (
      <span className="reply-image missing" title={path}>
        <Icon name="file" size={16} /> {name} isn't in the sandbox anymore
      </span>
    );
  }
  if (loaded.state === "error") {
    return (
      <span className="reply-image missing" title={path}>
        <Icon name="warn" size={16} /> {name}: {loaded.message}
      </span>
    );
  }
  return (
    <button type="button" className="reply-image" title={path} aria-label={`Open ${alt || name}`} onClick={() => onOpen(path)}>
      <img src={loaded.url} alt={alt || name} />
    </button>
  );
}

/** The images the reply names but doesn't show itself, such as a path in a sentence. */
export function ReplyGallery({ paths, loaded, onOpen }: { paths: string[]; loaded: Record<string, Loaded>; onOpen: (path: string) => void }) {
  if (paths.length === 0) return null;
  return (
    <section className="reply-gallery" aria-label="Images">
      <h4>
        <Icon name="file" size={14} /> {paths.length === 1 ? "Image" : `${paths.length} images`}
      </h4>
      <div className="reply-gallery-grid">
        {paths.map((p) => (
          <figure key={p}>
            <ReplyImage path={p} loaded={loaded[p]} onOpen={onOpen} />
            <figcaption title={p}>{baseName(p)}</figcaption>
          </figure>
        ))}
      </div>
    </section>
  );
}

/** One image full screen, with a way to save it. Escape, the close button or a tap outside it close it. */
export function Lightbox({ path, title, url, onClose }: { path: string; title?: string; url: string; onClose: () => void }) {
  const name = title ?? baseName(path);
  useEffect(() => {
    // Before the sheet's own Escape, so only the image closes.
    const onKey = (e: KeyboardEvent) => {
      if (e.key !== "Escape") return;
      e.stopPropagation();
      onClose();
    };
    window.addEventListener("keydown", onKey, { capture: true });
    return () => window.removeEventListener("keydown", onKey, { capture: true });
  }, [onClose]);
  return createPortal(
    <div
      className="lightbox"
      role="dialog"
      aria-modal
      aria-label={name}
      onClick={(e) => {
        e.stopPropagation();
        onClose();
      }}
    >
      <header onClick={(e) => e.stopPropagation()}>
        {title ? <strong className="truncate">{title}</strong> : <code title={path}>{name}</code>}
        <a className="ghost" href={url} download={baseName(path)}>
          Save
        </a>
        <button className="ghost icon-btn" aria-label="Close" onClick={onClose}>
          <Icon name="close" size={18} />
        </button>
      </header>
      <img src={url} alt={name} onClick={(e) => e.stopPropagation()} />
    </div>,
    document.body,
  );
}
