// A small client for the dashboard's REST paths. The session is an HttpOnly cookie the
// browser sends itself; every call also carries the CSRF token returned at sign-in.

const CSRF_KEY = "rezify.csrf";

export class ApiError extends Error {
  constructor(public status: number, message: string) {
    super(message);
  }
}

function csrf(): string {
  try {
    return sessionStorage.getItem(CSRF_KEY) ?? "";
  } catch {
    return "";
  }
}

export async function api<T>(method: string, path: string, body?: unknown): Promise<T> {
  const res = await fetch(path, {
    method,
    credentials: "same-origin",
    headers: { "Content-Type": "application/json", "X-Rezify-CSRF": csrf() },
    body: body === undefined ? undefined : JSON.stringify(body),
  });
  const text = await res.text();
  const data = text ? JSON.parse(text) : {};
  if (!res.ok) {
    throw new ApiError(res.status, data.message ?? res.statusText);
  }
  return data as T;
}

export type Me = {
  memberId: string;
  email: string;
  owner: boolean;
  totpEnabled: boolean;
  roles?: { appId: string; role: string }[];
};

export async function login(email: string, password: string, totpCode: string): Promise<void> {
  const r = await api<{ csrfToken: string }>("POST", "/v1/dashboard/login", { email, password, totpCode });
  try {
    sessionStorage.setItem(CSRF_KEY, r.csrfToken);
  } catch {
    // Without storage the session lasts until the page is reloaded.
  }
}

export async function logout(): Promise<void> {
  try {
    await api("POST", "/v1/dashboard/logout", {});
  } finally {
    try {
      sessionStorage.removeItem(CSRF_KEY);
    } catch {
      // nothing stored
    }
  }
}

export const getMe = () => api<Me>("GET", "/v1/dashboard/me");

export type Environment = { id: string; kind: "development" | "production"; publicKey: string };
export type App = { id: string; name: string; role?: string; environments?: Environment[] };

export const listApps = () => api<{ apps?: App[] }>("GET", "/v1/dashboard/apps").then((r) => r.apps ?? []);
export const createApp = (name: string) => api<{ app: App }>("POST", "/v1/dashboard/apps", { name }).then((r) => r.app);

export type Credential = { provider: string; fingerprint: string; updatedAt?: string };
export type TestResult = { outcome: string; messageId?: string; detail?: string };

const credBase = (env: string) => `/v1/dashboard/environments/${env}/credentials`;
export const listCredentials = (env: string) =>
  api<{ credentials?: Credential[] }>("GET", credBase(env)).then((r) => r.credentials ?? []);
export const setCredential = (env: string, provider: string, secret: string) =>
  api<{ credential: Credential }>("PUT", `${credBase(env)}/${provider}`, { secret }).then((r) => r.credential);
export const deleteCredential = (env: string, provider: string) => api("DELETE", `${credBase(env)}/${provider}`);
export const testSend = (env: string, provider: string, token: string) =>
  api<TestResult>("POST", `${credBase(env)}/${provider}/test`, { token });

export type ApiKey = {
  id: string;
  service: string;
  prefix: string;
  live: boolean;
  scopes: string[];
  lane: string;
  expiresAt?: string;
  revokedAt?: string;
  lastUsedAt?: string;
  createdAt: string;
  environments: number;
};

const keyBase = (env: string) => `/v1/dashboard/environments/${env}/keys`;
export const listKeys = (env: string) => api<{ keys?: ApiKey[] }>("GET", keyBase(env)).then((r) => r.keys ?? []);
export const createKey = (env: string, body: { service: string; scopes: string[]; lane: string; expiresInDays: number }) =>
  api<{ key: ApiKey; secret: string }>("POST", keyBase(env), body);
export const revokeKey = (env: string, id: string) => api("POST", `${keyBase(env)}/${id}/revoke`, {});

export type Content = { title?: string; body?: string; imageUrl?: string; data?: Record<string, string>; localized?: Record<string, { title?: string; body?: string; imageUrl?: string }> };
export type TemplateSummary = { key: string; version: number; title?: string; usesSubscriber?: boolean; updatedAt?: string };
export type TemplateVersion = { version: number; createdBy: string; createdAt: string };
export type Template = { key: string; version: number; content?: Content; usesSubscriber?: boolean; createdAt?: string };
export type Workflow = { key: string; category: string; lane?: string; critical?: boolean; templateKey: string; frequencyCap?: { count: number; windowSeconds: number } };
export type Preview = { title?: string; body?: string; imageUrl?: string; data?: Record<string, string>; usesSubscriber?: boolean };
export type Page<T> = { items: T[]; next?: string };

const envBase = (env: string) => `/v1/environments/${env}`;
const qs = (p: Record<string, string | number | undefined>) =>
  "?" + Object.entries(p).filter(([, v]) => v !== undefined && v !== "").map(([k, v]) => `${k}=${encodeURIComponent(String(v))}`).join("&");

// allPages follows next tokens, up to a bound, for screens that show a whole list.
export async function allPages<T>(get: (token?: string) => Promise<Page<T>>, maxPages = 20): Promise<Page<T>> {
  const items: T[] = [];
  let next: string | undefined;
  for (let i = 0; i < maxPages; i++) {
    const p = await get(next);
    items.push(...p.items);
    next = p.next || undefined;
    if (!next) break;
  }
  return { items, next };
}

export const listTemplates = (env: string, pageToken?: string) =>
  api<{ templates?: TemplateSummary[]; nextPageToken?: string }>("GET", `${envBase(env)}/templates${qs({ pageSize: 100, pageToken })}`).then(
    (r): Page<TemplateSummary> => ({ items: r.templates ?? [], next: r.nextPageToken }),
  );
export const listTemplateVersions = (env: string, key: string) =>
  api<{ versions?: TemplateVersion[] }>("GET", `${envBase(env)}/templates/${encodeURIComponent(key)}/versions${qs({ pageSize: 100 })}`).then((r) => r.versions ?? []);
export const getTemplate = (env: string, key: string, version = 0) =>
  api<{ template: Template }>("GET", `${envBase(env)}/templates/${encodeURIComponent(key)}${qs({ version: version || undefined })}`).then((r) => r.template);
export const saveTemplate = (env: string, key: string, content: Content) =>
  api<{ version: number }>("PUT", `${envBase(env)}/templates/${encodeURIComponent(key)}`, { content }).then((r) => r.version);
export const renderPreview = (env: string, body: { content: Content; payload?: unknown; subscriber?: unknown; locale?: string }) =>
  api<Preview>("POST", `${envBase(env)}/templates:preview`, body);
export const listWorkflows = (env: string, pageToken?: string) =>
  api<{ workflows?: Workflow[]; nextPageToken?: string }>("GET", `${envBase(env)}/workflows${qs({ pageSize: 100, pageToken })}`).then(
    (r): Page<Workflow> => ({ items: r.workflows ?? [], next: r.nextPageToken }),
  );
export const saveWorkflow = (env: string, w: Workflow) => api("PUT", `${envBase(env)}/workflows/${encodeURIComponent(w.key)}`, { workflow: w });
