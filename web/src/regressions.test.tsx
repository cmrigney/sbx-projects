// @vitest-environment jsdom
import { act, useState } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, expect, it, vi } from "vitest";
import { Sheet, attachProblem, maxFileBytes, maxFiles, withUniqueNames } from "./components";
import { safeName, uniqueName } from "./names";
import names from "../../internal/api/testdata/names.json";
import { AppProvider, useApp } from "./store";
import { Client, type Sandbox, type ServerEvent } from "./api";
import { NewProject } from "./views/NewProject";
import { NewSandbox } from "./views/NewSandbox";
import { ReplySheet } from "./views/Sheets";
import { inlineImages, inlinePath } from "./views/ReplyImages";
import { APIError } from "./api";

vi.mock("./api", async (original) => ({
  ...await original<typeof import("./api")>(),
  savedToken: () => "test",
  serverInfo: () => new Promise(() => {}),
}));

let root: Root;
let host: HTMLDivElement;
let emit: (e: ServerEvent) => void;
let app: ReturnType<typeof useApp>;
function Probe() { app = useApp(); return null; }
const sandbox = (busy: boolean) => ({ name: "test", busy }) as Sandbox;
beforeEach(() => {
  Object.assign(globalThis, { IS_REACT_ACT_ENVIRONMENT: true });
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
  vi.spyOn(Client.prototype, "events").mockImplementation((callback) => {
    emit = callback;
    return new Promise(() => {});
  });
});
afterEach(async () => {
  await act(async () => root.unmount());
  host.remove();
  vi.restoreAllMocks();
});

it("keeps input focus on rerenders, uses the latest close callback, and restores focus", async () => {
  const trigger = document.createElement("button");
  document.body.append(trigger);
  trigger.focus();
  const close = vi.fn();
  let update: (value: string) => void;
  function Form() {
    const [value, setValue] = useState("");
    update = setValue;
    return <Sheet title="New" label="New" onClose={() => close(value)}><input value={value} onChange={e => setValue(e.target.value)} /></Sheet>;
  }
  await act(async () => root.render(<Form />));
  const input = host.querySelector("input")!;
  input.focus();
  await act(async () => update("typed"));
  expect(document.activeElement).toBe(input);
  window.dispatchEvent(new KeyboardEvent("keydown", { key: "Escape" }));
  expect(close).toHaveBeenCalledWith("typed");
  await act(async () => root.render(null));
  expect(document.activeElement).toBe(trigger);
  trigger.remove();
});

for (const method of ["act", "create", "markSeen"] as const) {
  for (const event of ["sandbox", "removed", "snapshot", "unrelated", "none"] as const) {
    it(`${method} preserves ${event} streamed state before the response`, async () => {
      await act(async () => root.render(<AppProvider><Probe /></AppProvider>));
      await act(async () => emit({ type: "snapshot", sandboxes: [sandbox(true)] }));
      let resolve!: (s: Sandbox) => void;
      const response = new Promise<Sandbox>(r => { resolve = r; });
      vi.spyOn(app.client!, "create").mockReturnValue(response);
      vi.spyOn(app.client!, "seen").mockReturnValue(response);
      let request: Promise<unknown>;
      await act(async () => {
        request = method === "act" ? app.act("test", () => response)
          : method === "create" ? app.create({} as Parameters<typeof app.create>[0]) : app.markSeen("test");
      });
      await act(async () => {
        if (event === "sandbox") emit({ type: "sandbox", sandbox: sandbox(false) });
        if (event === "removed") emit({ type: "removed", name: "test" });
        if (event === "snapshot") emit({ type: "snapshot", sandboxes: [] });
        if (event === "unrelated") emit({ type: "sandbox", sandbox: { ...sandbox(false), name: "other" } });
        resolve(sandbox(true));
        await request;
      });
      if (event === "removed" || event === "snapshot") expect(app.sandboxes.test).toBeUndefined();
      else expect(app.sandboxes.test.busy).toBe(event !== "sandbox");
    });
  }
}

it("makes a project and opens the New sandbox form on it", async () => {
  location.hash = "#/new-project";
  await act(async () => root.render(<AppProvider><Probe /></AppProvider>));
  await act(async () => emit({ type: "snapshot", projects: [], sandboxes: [] }));
  vi.spyOn(app.client!, "projectOptions").mockResolvedValue({ dir: "~/Projects", canPublish: false });
  const made = vi.spyOn(app.client!, "newProject").mockResolvedValue({
    project: { id: 7, name: "tools", path: "/p/tools", defaultBranch: "main", layout: "feature", kits: [] },
  });
  await act(async () => root.render(<AppProvider><Probe /><NewProject /></AppProvider>));

  const segs = host.querySelectorAll<HTMLButtonElement>(".segmented button");
  await act(async () => segs[1].click());
  const url = host.querySelector<HTMLInputElement>('input[aria-label="Repository URL"]')!;
  await act(async () => {
    Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, "value")!.set!.call(url, "git@github.com:o/tools.git");
    url.dispatchEvent(new Event("input", { bubbles: true }));
  });
  expect(host.querySelector<HTMLInputElement>('input[aria-label="Project name"]')!.placeholder).toBe("tools");
  expect(host.querySelector('input[role="switch"]')).toBeNull();

  await act(async () => host.querySelector("form")!.requestSubmit());
  expect(made).toHaveBeenCalledWith({ name: "", cloneUrl: "git@github.com:o/tools.git", publish: false, task: "" });
  expect(app.projects.map((p) => p.id)).toEqual([7]);
  expect(location.hash).toBe("#/new?project=7");
});

it("names attached files as the Mac will in the sandbox", () => {
  for (const [name, want] of names.safe) expect(safeName(name)).toBe(want);
  for (const c of names.unique) {
    const taken = new Set<string>();
    expect(c.names.map((n) => uniqueName(safeName(n), taken))).toEqual(c.want);
  }
  const file = (name: string) => new File(["x"], name, { type: "image/png" });
  const named = withUniqueNames([file("image.png")], [file("image.png"), file("a b.txt"), file("a_b.txt")]).map((f) => f.name);
  expect(named).toEqual(["image.png", "image-2.png", "a_b.txt", "a_b-2.txt"]);
});

it("refuses more files than the Mac takes in one message", () => {
  const big = new File([new Uint8Array(maxFileBytes + 1)], "big.bin");
  expect(attachProblem([big])).toMatch(/MB/);
  expect(attachProblem(Array.from({ length: maxFiles + 1 }, (_, i) => new File(["x"], `${i}`)))).toMatch(/at most/);
  expect(attachProblem([new File(["x"], "ok")])).toBeNull();
});

it("sends attached files as a form and plain messages as JSON", async () => {
  const fetch = vi.spyOn(globalThis, "fetch").mockImplementation(async () => new Response("{}"));
  const c = new Client("t");
  await c.message("a b", "hi");
  await c.message("a b", "look", [new File(["x"], "shot.png")]);
  const [[url, plain], [, withFiles]] = fetch.mock.calls as [string, RequestInit][];
  expect(url).toBe("/v1/sandboxes/a%20b/messages");
  expect(plain.body).toBe(JSON.stringify({ text: "hi" }));
  expect((plain.headers as Record<string, string>)["Content-Type"]).toBe("application/json");
  const form = withFiles.body as FormData;
  expect(form.get("text")).toBe("look");
  expect((form.get("file") as File).name).toBe("shot.png");
  expect((withFiles.headers as Record<string, string>)["Content-Type"]).toBeUndefined();
});

it("offers the picked model's reasoning levels and keeps a pick it lacks for later", async () => {
  await act(async () => root.render(<AppProvider><Probe /></AppProvider>));
  await act(async () => emit({ type: "snapshot", projects: [], sandboxes: [] }));
  const levels = (ultra: boolean) => [
    { id: "", label: "Default" }, { id: "high", label: "High" }, ...(ultra ? [{ id: "ultra", label: "Ultra" }] : []),
  ];
  vi.spyOn(app.client!, "options").mockResolvedValue({
    agents: [{ id: "codex", label: "Codex", reportsActivity: true, models: [
      { id: "", label: "Default", efforts: levels(false) },
      { id: "sol", label: "Sol", efforts: levels(true) },
      { id: "luna", label: "Luna", efforts: levels(false) },
    ] }],
    mcpServers: [],
    defaults: { agent: "codex", clone: true, kits: [], mcps: [], models: { codex: "luna" }, efforts: { codex: "ultra" } },
  });
  const made = vi.spyOn(app.client!, "create").mockResolvedValue({ name: "codex-x" } as Sandbox);
  await act(async () => root.render(<AppProvider><Probe /><NewSandbox project={1} /></AppProvider>));

  const [, model, reasoning] = host.querySelectorAll("select");
  expect(reasoning.value).toBe("");
  expect([...reasoning.options].map((o) => o.value)).toEqual(["", "high"]);
  await act(async () => {
    model.value = "sol";
    model.dispatchEvent(new Event("change", { bubbles: true }));
  });
  expect(host.querySelectorAll("select")[2].value).toBe("ultra");
  await act(async () => host.querySelector("form")!.requestSubmit());
  expect(made).toHaveBeenCalledWith(expect.objectContaining({ agent: "codex", model: "sol", effort: "ultra" }));
});

it("finds the images a reply shows itself, as the renderer reads them", () => {
  const md = [
    "![a](/tmp/a.png) and /tmp/b.png",
    "```\n![c](/tmp/c.png)\n```",
    "    ![indented](/tmp/indented.png)",
    "`![d](/tmp/d.png)` ![e]( </tmp/e f.png> ) ![g](/tmp/café.png)",
    "![raw spaces](/tmp/Login Screenshot.png)",
    "![by reference][shot]\n\n[shot]: /tmp/ref.png",
  ].join("\n\n");
  expect([...inlineImages(md)].sort()).toEqual(["/tmp/a.png", "/tmp/café.png", "/tmp/e f.png", "/tmp/ref.png"]);
  const paths = new Set(["/tmp/café.png", "/tmp/e f.png"]);
  expect(inlinePath("/tmp/caf%C3%A9.png", paths)).toBe("/tmp/café.png");
  expect(inlinePath("/tmp/e%20f.png", paths)).toBe("/tmp/e f.png");
  expect(inlinePath("/tmp/100%.png", paths)).toBeUndefined();
});

it("draws every image the reply names once, inline or after it", async () => {
  await act(async () => root.render(<AppProvider><Probe /></AppProvider>));
  await act(async () => emit({ type: "snapshot", projects: [], sandboxes: [sandbox(false)] }));
  // What the server lists for this reply: TestReplyImages has the same one.
  const images = ["/tmp/café.png", "/tmp/indented.png", "/tmp/a b.png", "/tmp/Login Screenshot.png", "/tmp/ref.png", "/tmp/login(1).png", "/tmp/Ref Shot.png", "/tmp/a_b.png", "/tmp/c&d.png"];
  vi.spyOn(app.client!, "reply").mockResolvedValue({
    at: 1,
    markdown: "![accent](/tmp/café.png)\n\n    ![code](/tmp/indented.png)\n\n![angle](</tmp/a b.png>)\n\n![raw](/tmp/Login Screenshot.png)\n\n![ref][r]\n\n![parens](/tmp/login(1).png)\n\n![spaced ref][s]\n\n![escaped](/tmp/a\\_b.png) ![entity](/tmp/c&amp;d.png)\n\n[r]: /tmp/ref.png\n[s]: </tmp/Ref Shot.png>",
    images,
  });
  vi.spyOn(app.client!, "seen").mockResolvedValue(sandbox(false));
  vi.spyOn(app.client!, "image").mockImplementation(async (_name, path) => new Blob([path], { type: "image/png" }));
  let n = 0;
  Object.assign(URL, { createObjectURL: () => `blob:test/${n++}`, revokeObjectURL: vi.fn() });
  await act(async () => root.render(<AppProvider><Probe /><ReplySheet sandbox={sandbox(false)} /></AppProvider>));

  for (const p of images) {
    expect(host.querySelectorAll(`.reply-image[title="${p}"]`).length, p).toBe(1);
  }
  const inline = [...host.querySelectorAll(".markdown .reply-image")].map((e) => e.getAttribute("title")).sort();
  expect(inline).toEqual(["/tmp/Ref Shot.png", "/tmp/a b.png", "/tmp/a_b.png", "/tmp/c&d.png", "/tmp/café.png", "/tmp/login(1).png", "/tmp/ref.png"]);
});

it("reads a reply's images with the token and shows them inline, after it, or as gone", async () => {
  await act(async () => root.render(<AppProvider><Probe /></AppProvider>));
  await act(async () => emit({ type: "snapshot", projects: [], sandboxes: [sandbox(false)] }));
  vi.spyOn(app.client!, "reply").mockResolvedValue({
    at: 1,
    markdown: "Here: ![home page](/tmp/home.png)\n\nAlso saved /tmp/wide.png and /tmp/old.png.\n\n![remote](https://example.com/x.png)",
    images: ["/tmp/home.png", "/tmp/wide.png", "/tmp/old.png"],
  });
  vi.spyOn(app.client!, "seen").mockResolvedValue(sandbox(false));
  const image = vi.spyOn(app.client!, "image").mockImplementation(async (_name, path) => {
    if (path === "/tmp/old.png") throw new APIError("gone", 404);
    return new Blob([path], { type: "image/png" });
  });
  let n = 0;
  Object.assign(URL, { createObjectURL: () => `blob:test/${n++}`, revokeObjectURL: vi.fn() });

  await act(async () => root.render(<AppProvider><Probe /><ReplySheet sandbox={sandbox(false)} /></AppProvider>));
  expect(image.mock.calls.map((c) => c[1]).sort()).toEqual(["/tmp/home.png", "/tmp/old.png", "/tmp/wide.png"]);

  const inline = host.querySelector(".markdown .reply-image img") as HTMLImageElement;
  expect(inline.alt).toBe("home page");
  expect(inline.src).toMatch(/^blob:test\//);
  // An image the page would have to load from elsewhere is a link instead.
  expect(host.querySelector('.markdown a[href="https://example.com/x.png"]')?.textContent).toBe("remote");
  const captions = [...host.querySelectorAll(".reply-gallery figcaption")].map((f) => f.textContent);
  expect(captions).toEqual(["wide.png", "old.png"]);
  expect(host.querySelector(".reply-gallery .missing")?.textContent).toContain("isn't in the sandbox anymore");

  await act(async () => (host.querySelector(".markdown .reply-image") as HTMLButtonElement).click());
  const box = document.querySelector(".lightbox")!;
  expect(box.querySelector("img")!.getAttribute("src")).toBe(inline.getAttribute("src"));
  expect(box.querySelector("a[download]")!.getAttribute("download")).toBe("home.png");
  // Escape closes the image and never reaches the sheet, which would close too.
  const sheetSees = vi.fn();
  window.addEventListener("keydown", sheetSees);
  await act(async () => window.dispatchEvent(new KeyboardEvent("keydown", { key: "Escape" })));
  window.removeEventListener("keydown", sheetSees);
  expect(document.querySelector(".lightbox")).toBeNull();
  expect(sheetSees).not.toHaveBeenCalled();

  await act(async () => root.render(null));
  expect(URL.revokeObjectURL).toHaveBeenCalledTimes(2);
});
