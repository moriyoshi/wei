import { session } from "./session";

export const BASE = "/wei/1.0";

export interface FieldError {
  pointer: string;
  reason: string;
  /** A machine-readable reason some fields carry, such as `plugin_off`. */
  code?: string;
}

export class ApiError extends Error {
  constructor(
    public status: number,
    message: string,
    public fields: FieldError[] = [],
    /** For 409: the operation that holds the machine. */
    public operation?: string,
    /** A machine-readable reason some errors carry, such as `screen_in_use`. */
    public code?: string,
    /** For `upload_offset`: how far the upload got. */
    public received?: number,
    /** For `already_decided`: the question as it stands, with the answer that was taken first. */
    public pending?: { decision?: string; scope?: string; decided_by?: string },
  ) {
    super(message);
    this.name = "ApiError";
  }
}

export interface RequestOptions {
  body?: unknown;
  /** Raw bytes (an upload piece), sent as application/octet-stream instead of JSON. */
  blob?: Blob;
  signal?: AbortSignal;
  query?: Record<string, string | number | string[] | undefined>;
  /** Skip the session header and the 401 handling (login itself). */
  anonymous?: boolean;
}

export function authHeaders(): Record<string, string> {
  return session.authHeaders();
}

export function apiURL(path: string, query?: RequestOptions["query"]): string {
  const q = new URLSearchParams();
  for (const [k, v] of Object.entries(query ?? {})) {
    if (Array.isArray(v)) for (const x of v) q.append(k, x);
    else if (v !== undefined) q.set(k, String(v));
  }
  const s = q.toString();
  return `${BASE}${path}${s ? `?${s}` : ""}`;
}

/** True when a proxy answered the call with a redirect (to its identity provider), which `redirect: "manual"` shows as opaque. */
const redirected = (res: Pick<Response, "type" | "status">) =>
  res.type === "opaqueredirect" || (res.status >= 300 && res.status < 400);

/** Who refused a 401 or 403 (or a redirect): a proxy in front of the daemon, one of the daemon's own rules, or its session check. */
function classify(res: Response, json: any) {
  if (redirected(res)) return session.proxyRedirect();
  if (session.foreign(res, json)) return;
  if (session.refused(json?.metadata?.code, json?.error)) return;
  if (res.status === 401) session.expire();
}

/** Call from anywhere that sees a response, so 401 always shows the login screen. */
export function handleStatus(status: number, res?: Response) {
  if (res && (status === 401 || status === 403 || redirected(res))) {
    void res
      .clone()
      .json()
      .catch(() => null)
      .then((j) => classify(res, j));
    return;
  }
  if (status === 401) session.expire();
}

export async function api<T = unknown>(method: string, path: string, o: RequestOptions = {}): Promise<T> {
  if (!o.anonymous && !session.token()) {
    session.expire();
    throw new ApiError(401, "You're signed out.");
  }
  let res: Response;
  try {
    res = await fetch(apiURL(path, o.query), {
      method,
      headers: {
        ...(o.anonymous ? session.originHeader() : authHeaders()),
        ...(o.body !== undefined ? { "Content-Type": "application/json" } : {}),
        ...(o.blob !== undefined ? { "Content-Type": "application/octet-stream" } : {}),
      },
      body: o.blob !== undefined ? o.blob : o.body !== undefined ? JSON.stringify(o.body) : undefined,
      signal: o.signal,
      cache: "no-store",
      credentials: session.credentials(),
      redirect: "manual",
    });
  } catch (e) {
    if (o.signal?.aborted) throw e;
    throw new ApiError(0, "Can't reach the daemon. Check that weid is running.");
  }
  if (redirected(res)) {
    session.proxyRedirect();
    throw new ApiError(0, "The proxy in front of the daemon wants you to sign in again. Reload the page.");
  }
  let json: any = null;
  try {
    json = await res.json();
  } catch {
    // Empty or non-JSON body: handled below.
  }
  if (!o.anonymous && (res.status === 401 || res.status === 403)) classify(res, json);
  if (!res.ok || json?.type === "error") throw apiError(res, json);
  return json?.metadata as T;
}

/** The error an error envelope (or none: `json` is null) makes. */
function apiError(res: Pick<Response, "status">, json: any): ApiError {
  return new ApiError(
    res.status,
    typeof json?.error === "string" && json.error ? json.error : `The daemon answered ${res.status}.`,
    Array.isArray(json?.metadata?.fields) ? json.metadata.fields : [],
    typeof json?.metadata?.operation === "string" ? json.metadata.operation : undefined,
    typeof json?.metadata?.code === "string" ? json.metadata.code : undefined,
    typeof json?.metadata?.received === "number" ? json.metadata.received : undefined,
    json?.metadata?.pending && typeof json.metadata.pending === "object" ? json.metadata.pending : undefined,
  );
}

export function fieldError(e: unknown, pointer: string): string | undefined {
  if (!(e instanceof ApiError)) return undefined;
  return e.fields.find((f) => f.pointer === pointer)?.reason;
}

/** The code of the field at `pointer`, when the daemon gave one (`plugin_off` at `/inspect`). */
export function fieldCode(e: unknown, pointer: string): string | undefined {
  if (!(e instanceof ApiError)) return undefined;
  return e.fields.find((f) => f.pointer === pointer)?.code;
}

/** One line a person can act on. */
export function describeError(e: unknown): string {
  if (e instanceof ApiError) {
    if (e.status === 409 && e.operation) return `${e.message} Another operation is running on it.`;
    if (e.status === 400 && e.fields.length > 0)
      return `${e.message} ${e.fields.map((f) => `${f.pointer}: ${f.reason}`).join("; ")}`;
    return e.message;
  }
  return e instanceof Error ? e.message : String(e);
}
