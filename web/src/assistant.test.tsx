// @vitest-environment jsdom
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, expect, it, vi } from "vitest";
import { APIError, Client, type ChatEvent, type ChatItem, type ChatState, type Sandbox, type ServerEvent } from "./api";
import { applyChat, blocks, openAsk } from "./chat";
import { AppProvider } from "./store";
import { Assistant } from "./views/Assistant";

vi.mock("./api", async (original) => ({
  ...await original<typeof import("./api")>(),
  savedToken: () => "test",
  serverInfo: () => new Promise(() => {}),
}));

const state = (s: Partial<ChatState> = {}): ChatState => ({ chat: 1, status: "idle", sandbox: "sbx-assistant", model: "", models: null, limit: 6, ...s });
const item = (id: number, kind: ChatItem["kind"], rest: Partial<ChatItem> = {}): ChatItem => ({ id, kind, at: 1, ...rest });
const ask = item(3, "ask", { text: "Open a draft PR?", options: [{ id: "yes", label: "Open draft PR" }, { id: "no", label: "Don't" }] });

let root: Root;
let host: HTMLDivElement;
let emit: (e: ServerEvent) => void;
let chat: (e: ChatEvent) => void;
const button = (name: string) => [...host.querySelectorAll("button")].find((b) => b.getAttribute("aria-label") === name || b.textContent === name)!;
const click = (name: string) => act(async () => button(name).click());

beforeEach(() => {
  Object.assign(globalThis, { IS_REACT_ACT_ENVIRONMENT: true, matchMedia: () => ({ matches: false }) });
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
  vi.spyOn(Client.prototype, "events").mockImplementation((f) => { emit = f; return new Promise(() => {}); });
  vi.spyOn(Client.prototype, "chatEvents").mockImplementation((f) => { chat = f; return new Promise(() => {}); });
});
afterEach(async () => {
  await act(async () => root.unmount());
  host.remove();
  location.hash = "";
  vi.restoreAllMocks();
});
const render = (wide: boolean, viewing?: string) => act(async () => root.render(<AppProvider><Assistant wide={wide} viewing={viewing} /></AppProvider>));

it("replaces changed items, adds new ones, and starts over on a snapshot", () => {
  let c = applyChat(null, { type: "snapshot", state: state(), items: [item(1, "user", { text: "hi" }), item(2, "text", { text: "he" })] });
  c = applyChat(c, { type: "change", state: state(), items: [item(2, "text", { text: "hello" }), item(3, "notice")] });
  expect(c.items.map((i) => i.text)).toEqual(["hi", "hello", undefined]);
  expect(applyChat(c, { type: "snapshot", state: state({ chat: 2 }), items: null }).items).toEqual([]);
});

it("groups steps in a row with each sandbox once", () => {
  const b = blocks([item(1, "tool", { sandbox: "a" }), item(2, "tool", { sandbox: "a" }), item(3, "text"), item(4, "tool")]);
  expect(b.map((x) => (x.kind === "steps" ? x.steps.length : "item"))).toEqual([2, "item", 1]);
  expect(b[0]).toMatchObject({ sandboxes: ["a"] });
});

it("has an open question only while the assistant waits", () => {
  expect(openAsk({ state: state({ status: "waiting" }), items: [ask] })).toBe(ask);
  expect(openAsk({ state: state(), items: [ask] })).toBeUndefined();
});

it("shows no button with a server that has no assistant", async () => {
  vi.spyOn(Client.prototype, "chatEvents").mockRejectedValue(new APIError("This server has no assistant", 404));
  await render(true);
  expect(host.querySelector(".chat-button")).toBeNull();
});

it("sends what's typed with the open sandbox, and keeps the text when that fails", async () => {
  await render(true, "claude-a");
  await act(async () => chat({ type: "snapshot", state: state(), items: [] }));
  await click("Assistant");
  const input = host.querySelector("textarea")!;
  const type = (v: string) => act(async () => {
    Object.getOwnPropertyDescriptor(HTMLTextAreaElement.prototype, "value")!.set!.call(input, v);
    input.dispatchEvent(new Event("input", { bubbles: true }));
  });
  const send = vi.spyOn(Client.prototype as never, "call").mockRejectedValueOnce(new Error("offline")).mockResolvedValue({} as never);
  await type(" what's this? ");
  await click("Send");
  expect(send).toHaveBeenLastCalledWith("POST", "/v1/assistant/messages", { text: "what's this?", sandbox: "claude-a" });
  expect(input.value).toBe(" what's this? ");
  await click("Send");
  expect(input.value).toBe("");
});

it("marks the button when it needs an answer, and answers", async () => {
  await render(true);
  await act(async () => chat({ type: "snapshot", state: state({ status: "waiting" }), items: [ask] }));
  await click("Assistant, needs an answer");
  const call = vi.spyOn(Client.prototype as never, "call").mockResolvedValue({} as never);
  await click("Don't");
  expect(call).toHaveBeenCalledWith("POST", "/v1/assistant/answer", { item: 3, option: "no" });
  await click("Stop");
  expect(call).toHaveBeenLastCalledWith("POST", "/v1/assistant/cancel");
  await act(async () => chat({ type: "change", state: state(), items: [{ ...ask, answer: "Don't" }] }));
  expect(button("Open draft PR")).toBeUndefined();
});

it("opens the sandbox on a card, as it is now", async () => {
  await render(true);
  await act(async () => emit({ type: "snapshot", projects: [], sandboxes: [{ name: "claude-a", title: "Fix it", state: "working", statusText: "Reading" } as Sandbox] }));
  await act(async () => chat({ type: "snapshot", state: state(), items: [item(1, "tool", { title: "Start a sandbox", status: "done", sandbox: "claude-a" })] }));
  await click("Assistant");
  const card = host.querySelector<HTMLButtonElement>(".chat-card")!;
  expect(card.textContent).toContain("Reading");
  await act(async () => card.click());
  expect(location.hash).toBe("#/s/claude-a");
});

it("offers to sign in only when that's what's wrong", async () => {
  await render(true);
  await act(async () => chat({ type: "snapshot", state: state(), items: [item(1, "error", { text: "Signed out", signIn: true }), item(2, "error", { text: "Broke" })] }));
  await click("Assistant");
  expect(host.querySelectorAll(".chat-error .btn").length).toBe(1);
});

it("shows pictures in a row together, and opens one full size", async () => {
  const image = (id: number, text: string) => item(id, "image", { text, image: { id: id * 10, width: 30, height: 20 } });
  const items = [image(1, "A"), image(2, "B"), item(3, "text", { text: "A is better" }), image(4, "C")];
  expect(blocks(items).map((b) => (b.kind === "images" ? b.images.length : b.kind))).toEqual([2, "item", 1]);

  Object.assign(URL, { createObjectURL: () => "blob:x", revokeObjectURL: () => {} });
  const read = vi.spyOn(Client.prototype as never as { blob: (p: string) => Promise<Blob> }, "blob").mockImplementation(async (p) => {
    if (p.endsWith("/20")) throw new APIError("gone", 404);
    return new Blob(["x"], { type: "image/jpeg" });
  });
  await render(true);
  await act(async () => chat({ type: "snapshot", state: state(), items }));
  await click("Assistant");
  expect(read.mock.calls.map((c) => c[0])).toEqual(["/v1/assistant/images/10", "/v1/assistant/images/20", "/v1/assistant/images/40"]);
  expect(host.querySelector(".chat-images")!.textContent).toContain("isn't kept anymore");
  await click("Open A");
  const box = document.querySelector(".lightbox")!;
  expect(box.querySelector("a")!.download).toBe("picture-10.jpg");
  await act(async () => window.dispatchEvent(new KeyboardEvent("keydown", { key: "Escape" })));
  expect(document.querySelector(".lightbox")).toBeNull();
  expect(host.querySelector(".chat")).not.toBeNull();
});

it("sends attached files with the message, and stops only with nothing to send", async () => {
  await render(true, "claude-a");
  await act(async () => chat({ type: "snapshot", state: state({ status: "working" }), items: [] }));
  await click("Assistant");
  expect(button("Stop")).toBeDefined();
  const picker = host.querySelector<HTMLInputElement>("input[type=file]")!;
  Object.defineProperty(picker, "files", { value: [new File(["x"], "my mockup.png")] });
  await act(async () => picker.dispatchEvent(new Event("change", { bubbles: true })));
  expect(button("Stop")).toBeUndefined();
  const send = vi.spyOn(Client.prototype as never, "call").mockRejectedValueOnce(new Error("offline")).mockResolvedValue({} as never);
  await click("Send");
  expect(host.querySelector(".attachment")!.textContent).toContain("my_mockup.png");
  await click("Send");
  const form = (send.mock.lastCall as unknown[])[2] as FormData;
  expect([form.get("text"), form.get("sandbox"), (form.get("file") as File).name]).toEqual(["", "claude-a", "my_mockup.png"]);
  expect(host.querySelector(".attachment")).toBeNull();
});

it("shows what was attached to a message", async () => {
  Object.assign(URL, { createObjectURL: () => "blob:x", revokeObjectURL: () => {} });
  vi.spyOn(Client.prototype as never as { blob: (p: string) => Promise<Blob> }, "blob").mockResolvedValue(new Blob(["x"]));
  await render(true);
  await act(async () => chat({ type: "snapshot", state: state(), items: [item(1, "user", { files: [{ name: "a.png", image: { id: 5, width: 3, height: 2 } }, { name: "b.pdf" }] })] }));
  await click("Assistant");
  expect(host.querySelector(".chat-file")!.textContent).toContain("b.pdf");
  expect(button("Open a.png")).toBeDefined();
  expect(host.querySelector(".chat-user")).toBeNull();
});
