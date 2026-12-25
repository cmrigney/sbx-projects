// These mirror the JSON in internal/api/views.go. Times are Unix seconds;
// zero times are left out.

export type SandboxState = "stopped" | "starting" | "working" | "needsYou" | "failed" | "ready" | "idle";

/** The TUI's groups, in the order it lists them. */
export const groups = ["needsYou", "working", "ready", "parked"] as const;
export type StatusGroup = (typeof groups)[number];

export const groupLabel: Record<StatusGroup, string> = {
  needsYou: "Needs you",
  working: "Working",
  ready: "Ready",
  parked: "Parked",
};

export function groupOf(state: SandboxState): StatusGroup {
  switch (state) {
    case "needsYou":
    case "failed":
      return "needsYou";
    case "working":
    case "starting":
      return "working";
    case "ready":
      return "ready";
    default:
      return "parked";
  }
}

export interface Project {
  id: number;
  name: string;
  path: string;
  remote?: string;
  defaultBranch: string;
  layout: string;
  kits: string[];
}

export interface Port {
  hostIP?: string;
  hostPort: number;
  sandboxPort: number;
  protocol: string;
}

export interface Sandbox {
  name: string;
  projectId: number;
  title: string;
  branch?: string;
  agent: string;
  agentLabel: string;
  model?: string;
  modelLabel?: string;
  /** The agent's reasoning level; absent when it's the agent's default. */
  effort?: string;
  effortLabel?: string;
  clone: boolean;
  source: string;
  running: boolean;
  agentUp: boolean;
  state: SandboxState;
  statusText: string;
  busy: boolean;
  unread: boolean;
  hasReply: boolean;
  reportsActivity: boolean;
  canPR: boolean;
  canCheckout: boolean;
  added: number;
  removed: number;
  files: number;
  cpus?: number;
  memoryMiB?: number;
  ports: Port[];
  kits: string[];
  mcps: string[];
  createdAt: number;
  activeAt?: number;
}

export type FeedKind = "plain" | "you" | "good" | "warn" | "bad";

export interface SandboxDetail extends Sandbox {
  activity: { at: number; text: string; path?: string; kind: FeedKind }[];
  changes: { path: string; added: number; removed: number; binary?: boolean }[];
  commits: { hash: string; at: number; subject: string }[];
  base: string;
  workspace: string;
  probedAt?: number;
}

export interface Reply {
  at: number;
  markdown: string;
  /** Image files the reply names, as paths in the sandbox. Read each with Client.image. */
  images: string[];
}

export interface Diff {
  files: { path: string; note?: string; lines: string[] }[];
  truncated?: boolean;
}

export interface Options {
  agents: { id: string; label: string; models: ModelOption[]; reportsActivity: boolean }[];
  mcpServers: { name: string; ready: boolean; status: string; detail?: string; nextStep?: string }[] | null;
  mcpError?: string;
  defaults: {
    agent: string;
    clone: boolean;
    kits: string[];
    mcps: string[];
    models: Record<string, string>;
    /** The last reasoning level per agent, which the picked model may not offer. */
    efforts?: Record<string, string>;
  };
}

export interface ModelOption {
  id: string;
  label: string;
  /** The reasoning levels offered with this model, Default ("") first; empty when there's no choice. */
  efforts?: { id: string; label: string }[];
}

export interface CreateRequest {
  projectId: number;
  agent: string;
  source: "branch" | "pr";
  value: string;
  task: string;
  clone: boolean;
  kits: string[];
  model: string;
  effort: string;
  mcps: string[];
}

export interface NewProjectRequest {
  /** The project's folder, made in the Mac's projects folder. Left empty, a clone is named after its URL. */
  name: string;
  cloneUrl: string;
  /** Creates a private GitHub repo for a new project. */
  publish: boolean;
  /** When set, starts a first sandbox with it. */
  task: string;
}

export interface NewProjectResult {
  project: Project;
  sandbox?: Sandbox;
  /** A step that failed after the project was added, such as publishing it. */
  warning?: string;
}

export interface ProjectOptions {
  /** Where new projects go on the Mac. */
  dir: string;
  /** Whether gh is installed and signed in on the Mac. */
  canPublish: boolean;
}

export interface ServerInfo {
  id: string;
  name: string;
  version: number;
  pairing: boolean;
}

export interface ServerEvent {
  type: "snapshot" | "sandbox" | "removed" | "projects" | "status" | "action";
  projects?: Project[];
  sandboxes?: Sandbox[];
  listError?: string;
  sandbox?: Sandbox;
  name?: string;
  ok?: boolean;
  message?: string;
}

/** One entry of the chat with the assistant. */
export interface ChatItem {
  id: number;
  kind: "user" | "text" | "tool" | "ask" | "image" | "notice" | "error";
  at: number;
  /** Markdown, in the assistant's own words. An image's caption. */
  text?: string;
  /** What a tool is doing. */
  title?: string;
  status?: "running" | "done" | "failed";
  /** A sandbox the tool started or worked with. */
  sandbox?: string;
  /** A picture the Mac keeps with the chat, read with Client.chatImage. */
  image?: ChatImage;
  /** What the user attached to a message. One with an image can be shown. */
  files?: { name: string; image?: ChatImage }[];
  options?: ChatOption[];
  /** The label of the option picked. An ask without one is open. */
  answer?: string;
  /** Signing in to the assistant's agent fixes this error. */
  signIn?: boolean;
}

export interface ChatImage {
  id: number;
  width: number;
  height: number;
}

export interface ChatOption {
  id: string;
  label: string;
}

export interface ChatState {
  /** Changes with each new conversation. */
  chat: number;
  status: "idle" | "starting" | "working" | "waiting";
  detail?: string;
  title?: string;
  sandbox: string;
  /** Empty for the agent's default. */
  model: string;
  models: ChatOption[] | null;
  /** How many of the sandboxes it started may run at once. */
  limit: number;
}

/** A snapshot has every item; a change has only those that changed. */
export interface ChatEvent {
  type: "snapshot" | "change";
  state: ChatState;
  items: ChatItem[] | null;
}

/** The API's MaxLimit. */
export const maxChatLimit = 20;

const terminalProtocol = "sbxp-terminal";

/** Close codes the terminal ends with; their reasons are written for people. */
export const terminalClose = { detached: 1000, unavailable: 4000, signedOut: 4001 } as const;

/** The API's version this app was written against. */
export const apiVersion = 1;

/** The Mac answered with an error, whose message is written for people. */
export class APIError extends Error {
  constructor(
    message: string,
    readonly status: number,
  ) {
    super(message);
  }
  get signedOut() {
    return this.status === 401;
  }
}

const tokenKey = "sbxp.token";

export function savedToken(): string | null {
  try {
    return localStorage.getItem(tokenKey);
  } catch {
    return null;
  }
}

export function saveToken(token: string | null) {
  try {
    if (token) localStorage.setItem(tokenKey, token);
    else localStorage.removeItem(tokenKey);
  } catch {
    // Private browsing: the token lasts until the tab closes.
  }
}

async function request<T>(token: string | null, method: string, path: string, body?: unknown, signal?: AbortSignal): Promise<T> {
  const headers: Record<string, string> = {};
  if (token) headers.Authorization = `Bearer ${token}`;
  // A form sets its own Content-Type, with the boundary between its parts.
  const form = body instanceof FormData;
  if (body !== undefined && !form) headers["Content-Type"] = "application/json";
  let res: Response;
  try {
    res = await fetch(path, { method, headers, body: body === undefined ? undefined : form ? body : JSON.stringify(body), signal });
  } catch (e) {
    if (signal?.aborted) throw e;
    throw new APIError("Can't reach the Mac. Check that sbx-projects api is running.", 0);
  }
  const text = await res.text();
  const data = text ? JSON.parse(text) : undefined;
  if (!res.ok) throw new APIError(data?.error ?? `The Mac answered ${res.status}`, res.status);
  return data as T;
}

/** A client for one Mac's API, with the token this browser paired with. */
export class Client {
  constructor(readonly token: string) {}

  private call<T>(method: string, path: string, body?: unknown, signal?: AbortSignal) {
    return request<T>(this.token, method, path, body, signal);
  }

  detail = (name: string, signal?: AbortSignal) => this.call<SandboxDetail>("GET", `/v1/sandboxes/${enc(name)}`, undefined, signal);
  reply = (name: string) => this.call<Reply>("GET", `/v1/sandboxes/${enc(name)}/reply`);
  seen = (name: string) => this.call<Sandbox>("POST", `/v1/sandboxes/${enc(name)}/seen`);
  diff = (name: string) => this.call<Diff>("GET", `/v1/sandboxes/${enc(name)}/diff`);
  /**
   * Reads an image the last reply names. An <img> can't send the token, so
   * the image comes back as a Blob to show through an object URL. A 404
   * means the file isn't in the sandbox anymore.
   */
  image = (name: string, path: string, signal?: AbortSignal) => this.blob(`/v1/sandboxes/${enc(name)}/image?path=${enc(path)}`, signal);
  /** Reads a picture shown in the chat with the assistant. A 404 means it isn't kept anymore. */
  chatImage = (id: number, signal?: AbortSignal) => this.blob(`/v1/assistant/images/${id}`, signal);
  private async blob(path: string, signal?: AbortSignal): Promise<Blob> {
    let res: Response;
    try {
      res = await fetch(path, { headers: { Authorization: `Bearer ${this.token}` }, signal });
    } catch (e) {
      if (signal?.aborted) throw e;
      throw new APIError("Can't reach the Mac. Check that sbx-projects api is running.", 0);
    }
    if (!res.ok) {
      const data = await res.json().catch(() => undefined);
      throw new APIError(data?.error ?? `The Mac answered ${res.status}`, res.status);
    }
    return res.blob();
  }
  /** Files are copied into the sandbox and the message names their paths there. */
  message = (name: string, text: string, files: File[] = []) => {
    if (files.length === 0) return this.call<Sandbox>("POST", `/v1/sandboxes/${enc(name)}/messages`, { text });
    const form = new FormData();
    form.append("text", text);
    for (const f of files) form.append("file", f, f.name);
    return this.call<Sandbox>("POST", `/v1/sandboxes/${enc(name)}/messages`, form);
  };
  openPR = (name: string) => this.call<Sandbox>("POST", `/v1/sandboxes/${enc(name)}/pr`);
  stop = (name: string) => this.call<Sandbox>("POST", `/v1/sandboxes/${enc(name)}/stop`);
  resume = (name: string) => this.call<Sandbox>("POST", `/v1/sandboxes/${enc(name)}/resume`);
  checkout = (name: string) => this.call<Sandbox>("POST", `/v1/sandboxes/${enc(name)}/checkout`);
  /** Without a host port, the sandbox's port number is used on the Mac too. */
  publishPort = (name: string, p: { sandboxPort: number; hostPort?: number; hostIP?: string; protocol?: string }) =>
    this.call<Sandbox>("POST", `/v1/sandboxes/${enc(name)}/ports`, p);
  unpublishPort = (name: string, p: Port) => this.call<Sandbox>("POST", `/v1/sandboxes/${enc(name)}/ports/unpublish`, p);
  remove = (name: string) => this.call<Sandbox>("DELETE", `/v1/sandboxes/${enc(name)}`);
  create = (r: CreateRequest) => this.call<Sandbox>("POST", "/v1/sandboxes", r);
  options = (project: number) => this.call<Options>("GET", `/v1/options?project=${project}`);
  newProject = (r: NewProjectRequest) => this.call<NewProjectResult>("POST", "/v1/projects", r);
  projectOptions = () => this.call<ProjectOptions>("GET", "/v1/project-options");

  /**
   * Opens the agent's terminal, or with shell a shell in the sandbox.
   * Browsers can't send headers on a WebSocket, so the token goes as a
   * second subprotocol. Output arrives as binary frames; send keystrokes as
   * binary frames and resizes as JSON text. Without a name, the terminal is
   * the assistant's.
   */
  terminal(name: string | null, cols: number, rows: number, shell = false): WebSocket {
    const scheme = location.protocol === "https:" ? "wss" : "ws";
    let url = `${scheme}://${location.host}/v1/${name === null ? "assistant" : `sandboxes/${enc(name)}`}/terminal?cols=${cols}&rows=${rows}`;
    if (shell) url += "&shell=1";
    const ws = new WebSocket(url, [terminalProtocol, `bearer.${this.token}`]);
    ws.binaryType = "arraybuffer";
    return ws;
  }

  /**
   * Reads the event stream until it ends. EventSource can't send the token,
   * so this reads the response body; each event is one "data:" line.
   */
  events(onEvent: (e: ServerEvent) => void, signal: AbortSignal): Promise<void> {
    return this.stream("/v1/events", onEvent, signal);
  }

  chatEvents(onEvent: (e: ChatEvent) => void, signal: AbortSignal): Promise<void> {
    return this.stream("/v1/assistant/events", onEvent, signal);
  }

  /** Sends a message, with what is open here so "this sandbox" means something. */
  chatSend = (text: string, viewing: { sandbox?: string } = {}, files: File[] = []) => {
    if (files.length === 0) return this.call<unknown>("POST", "/v1/assistant/messages", { text, ...viewing });
    const form = new FormData();
    form.append("text", text);
    if (viewing.sandbox) form.append("sandbox", viewing.sandbox);
    for (const f of files) form.append("file", f, f.name);
    return this.call<unknown>("POST", "/v1/assistant/messages", form);
  };
  chatCancel = () => this.call<unknown>("POST", "/v1/assistant/cancel");
  chatNew = () => this.call<unknown>("POST", "/v1/assistant/new");
  chatAnswer = (item: number, option: string) => this.call<unknown>("POST", "/v1/assistant/answer", { item, option });
  chatSettings = (s: { model?: string; limit?: number }) => this.call<unknown>("POST", "/v1/assistant/settings", s);

  private async stream<T>(path: string, onEvent: (e: T) => void, signal: AbortSignal): Promise<void> {
    let res: Response;
    try {
      res = await fetch(path, { headers: { Authorization: `Bearer ${this.token}` }, signal });
    } catch (e) {
      if (signal.aborted) throw e;
      throw new APIError("Can't reach the Mac. Check that sbx-projects api is running.", 0);
    }
    if (!res.ok || !res.body) {
      const data = await res.json().catch(() => undefined);
      throw new APIError(data?.error ?? `The Mac answered ${res.status}`, res.status);
    }
    const reader = res.body.pipeThrough(new TextDecoderStream()).getReader();
    let buf = "";
    for (;;) {
      const { value, done } = await reader.read();
      if (done) return;
      buf += value;
      let nl: number;
      while ((nl = buf.indexOf("\n")) >= 0) {
        const line = buf.slice(0, nl);
        buf = buf.slice(nl + 1);
        if (line.startsWith("data: ")) onEvent(JSON.parse(line.slice(6)));
      }
    }
  }
}

export const serverInfo = () => request<ServerInfo>(null, "GET", "/v1/server");

export const pair = (code: string, device: string) =>
  request<{ token: string; deviceId: string; server: { id: string; name: string } }>(null, "POST", "/v1/pair", { code, device });

const enc = encodeURIComponent;
