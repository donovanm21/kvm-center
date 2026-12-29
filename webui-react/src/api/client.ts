// Thin fetch wrapper that:
//   - sends session cookies (same-origin),
//   - surfaces 401 as a typed error the auth layer can catch,
//   - parses JSON once and hands back the narrowed type.
//
// All hooks/queries funnel through apiGet / apiPost so we have exactly
// one place to add cross-cutting concerns (retries, tracing, etc.).

export class UnauthorizedError extends Error {
  constructor() {
    super('not authenticated');
    this.name = 'UnauthorizedError';
  }
}

export class ApiError extends Error {
  status: number;
  constructor(status: number, message: string) {
    super(message);
    this.status = status;
    this.name = 'ApiError';
  }
}

/**
 * The reason of a refusal: {error} from the server, {message} from an agent, or
 * plain text, which agents send for some. HTTP/2 has no status text to fall
 * back to, and the page of a proxy says nothing in a message.
 */
async function errorOf(r: Response): Promise<ApiError> {
  const text = (await r.text().catch(() => '')).trim();
  let msg: string | undefined;
  try {
    const d = JSON.parse(text);
    msg = d?.error || d?.message;
  } catch {
    if (!text.startsWith('<')) msg = text.slice(0, 300);
  }
  return new ApiError(r.status, msg || `HTTP ${r.status} ${r.statusText}`.trim());
}

async function request<T>(method: string, path: string, body?: unknown): Promise<T> {
  const init: RequestInit = {
    method,
    credentials: 'same-origin',
    headers: body ? { 'Content-Type': 'application/json' } : undefined,
    body: body ? JSON.stringify(body) : undefined,
  };
  const r = await fetch(path, init);
  if (r.status === 401) throw new UnauthorizedError();
  if (!r.ok) throw await errorOf(r);
  // Some endpoints return 204/empty body.
  const text = await r.text();
  return (text ? JSON.parse(text) : undefined) as T;
}

export const apiGet = <T>(path: string) => request<T>('GET', path);
export const apiPost = <T>(path: string, body?: unknown) => request<T>('POST', path, body);
export const apiPut = <T>(path: string, body?: unknown) => request<T>('PUT', path, body);
export const apiDelete = <T>(path: string) => request<T>('DELETE', path);

// apiPostForm POSTs a multipart/form-data body. Used by the restore
// endpoint which uploads a backup tarball under field `backup`.
// Browser sets the multipart boundary header automatically when we
// pass a FormData instance and don't override Content-Type.
export async function apiPostForm<T>(path: string, form: FormData): Promise<T> {
  const r = await fetch(path, {
    method: 'POST',
    credentials: 'same-origin',
    body: form,
  });
  if (r.status === 401) throw new UnauthorizedError();
  if (!r.ok) throw await errorOf(r);
  const text = await r.text();
  return (text ? JSON.parse(text) : undefined) as T;
}
