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
  totpEnrollmentRequired?: boolean;
  requireTotp?: boolean;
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
export type Workflow = { key: string; category: string; lane?: string; critical?: boolean; templateKey: string; inbox?: boolean; frequencyCap?: { count: number; windowSeconds: number } };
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

export type Subscriber = { id: string; externalId: string; locale?: string; timezone?: string; attributes?: Record<string, unknown>; createdAt?: string; updatedAt?: string };
export type Device = { id: string; platform: string; provider: string; active: boolean; lastSeenAt?: string; appVersion?: string; manufacturer?: string };
export type NotificationSummary = { id: string; status: string; lane: string; createdAt: string; title?: string; audienceAll?: boolean; audienceCount?: number; deliveries?: Deliveries };
export type Deliveries = { sent?: string; invalid?: string; failed?: string; skipped?: string; held?: string; opened?: string };
export type NotificationDetail = { id: string; status: string; lane: string; createdAt: string; deliveries?: Deliveries };
export type Pending = { notification: NotificationDetail; requestedBy: string; content?: Content & { inbox?: boolean }; audience?: { all?: boolean; subscribers?: string[] } };
export type Audience = { all: true } | { subscribers: { externalIds: string[] } };

export const listSubscribers = (env: string, prefix: string, pageToken?: string) =>
  api<{ subscribers?: Subscriber[]; nextPageToken?: string }>("GET", `${envBase(env)}/subscribers${qs({ prefix, pageSize: 60, pageToken })}`).then(
    (r): Page<Subscriber> => ({ items: r.subscribers ?? [], next: r.nextPageToken }),
  );
export const listDevices = (env: string, externalId: string) =>
  api<{ devices?: Device[] }>("GET", `${envBase(env)}/subscribers/${encodeURIComponent(externalId)}/devices`).then((r) => r.devices ?? []);
export const listNotifications = (env: string, pageToken?: string) =>
  api<{ notifications?: NotificationSummary[]; nextPageToken?: string }>("GET", `${envBase(env)}/notifications${qs({ pageSize: 30, pageToken })}`).then(
    (r): Page<NotificationSummary> => ({ items: r.notifications ?? [], next: r.nextPageToken }),
  );
export const getNotification = (env: string, id: string) => api<NotificationDetail>("GET", `${envBase(env)}/notifications/${encodeURIComponent(id)}`);
export const estimateAudience = (env: string, audience: Audience) =>
  api<{ subscribers?: string; devices?: string; more?: boolean }>("POST", `${envBase(env)}/notifications:estimate`, { audience });
export const sendNotification = (env: string, body: { audience: Audience; content?: Content; workflow?: string; payload?: unknown; lane?: string; inbox?: boolean }) =>
  api<{ notification: NotificationDetail }>("POST", `${envBase(env)}/notifications`, body).then((r) => r.notification);
export const listApprovals = (env: string) => api<{ approvals?: Pending[] }>("GET", `${envBase(env)}/approvals`).then((r) => r.approvals ?? []);
export const decideApproval = (env: string, id: string, approve: boolean) =>
  api<{ notification: NotificationDetail }>("POST", `${envBase(env)}/approvals/${encodeURIComponent(id)}/${approve ? "approve" : "reject"}`, {});

export type Overview = {
  readiness?: { credentials?: string; subscribers?: string; devices?: string; templateVersions?: string; workflows?: string; keys?: string; webhooks?: string };
  series?: { at: string; sent?: string; invalid?: string; failed?: string }[];
  problems?: { provider: string; status: string; errorClass?: string; count?: string }[];
  health?: { pendingApprovals?: string; notifications24h?: string; failedNotifications24h?: string; failingWebhooks?: string };
};
export const getOverview = (env: string, range: "24h" | "7d") => api<Overview>("GET", `/v1/dashboard/environments/${env}/overview${qs({ range })}`);

export type WebhookEndpoint = {
  id: string;
  url: string;
  events?: string[];
  description?: string;
  enabled?: boolean;
  disabledReason?: string;
  createdAt?: string;
  updatedAt?: string;
  previousSecretExpiresAt?: string;
};
export type WebhookDelivery = {
  id: string;
  eventId: string;
  eventType: string;
  attempt: number;
  outcome: string;
  statusCode?: number;
  reason?: string;
  durationMs?: number;
  at: string;
  replay?: boolean;
};
export const webhookEvents = ["notification.accepted", "delivery.sent", "delivery.failed", "device.invalidated", "delivery.opened"] as const;

const hookBase = (env: string) => `${envBase(env)}/webhooks`;
export const listWebhooks = (env: string) => api<{ endpoints?: WebhookEndpoint[] }>("GET", hookBase(env)).then((r) => r.endpoints ?? []);
export const getWebhook = (env: string, id: string) => api<{ endpoint: WebhookEndpoint }>("GET", `${hookBase(env)}/${encodeURIComponent(id)}`).then((r) => r.endpoint);
export const createWebhook = (env: string, body: { url: string; events: string[]; description: string }) =>
  api<{ endpoint: WebhookEndpoint; secret: string }>("POST", hookBase(env), body);
export const updateWebhook = (env: string, id: string, body: { url: string; events: string[]; description: string; enabled?: boolean }) =>
  api<{ endpoint: WebhookEndpoint }>("PUT", `${hookBase(env)}/${encodeURIComponent(id)}`, body).then((r) => r.endpoint);
export const deleteWebhook = (env: string, id: string) => api("DELETE", `${hookBase(env)}/${encodeURIComponent(id)}`);
export const rotateWebhookSecret = (env: string, id: string, overlapSeconds: number) =>
  api<{ secret: string }>("POST", `${hookBase(env)}/${encodeURIComponent(id)}/rotate-secret`, { overlapSeconds }).then((r) => r.secret);
export const listWebhookDeliveries = (env: string, id: string, failedOnly: boolean, pageToken?: string) =>
  api<{ deliveries?: WebhookDelivery[]; nextPageToken?: string }>(
    "GET",
    `${hookBase(env)}/${encodeURIComponent(id)}/deliveries${qs({ pageSize: 50, pageToken, failedOnly: failedOnly ? "true" : undefined })}`,
  ).then((r): Page<WebhookDelivery> => ({ items: r.deliveries ?? [], next: r.nextPageToken }));
export const replayWebhookEvent = (env: string, id: string, eventId: string) => api("POST", `${hookBase(env)}/${encodeURIComponent(id)}/replay`, { eventId });

export type Role = "ROLE_ADMIN" | "ROLE_EDITOR" | "ROLE_VIEWER";
export type AppMember = { memberId: string; email: string; role: Role; owner?: boolean; disabled?: boolean; totpEnabled?: boolean; lastLoginAt?: string };
export type Member = { id: string; email: string; owner?: boolean; disabled?: boolean; totpEnabled?: boolean; createdAt?: string; lastLoginAt?: string };

export const listAppMembers = (app: string, afterId?: string) =>
  api<{ members?: AppMember[]; nextAfterId?: string }>("GET", `/v1/dashboard/apps/${app}/members${qs({ pageSize: 100, afterId })}`).then(
    (r): Page<AppMember> => ({ items: r.members ?? [], next: r.nextAfterId }),
  );
export const setRole = (app: string, member: string, role: Role) => api("PUT", `/v1/dashboard/apps/${app}/members/${member}`, { role });
export const removeRole = (app: string, member: string) => api("DELETE", `/v1/dashboard/apps/${app}/members/${member}`);
export const listMembers = (afterId?: string) =>
  api<{ members?: Member[]; nextAfterId?: string }>("GET", `/v1/dashboard/members${qs({ pageSize: 100, afterId })}`).then(
    (r): Page<Member> => ({ items: r.members ?? [], next: r.nextAfterId }),
  );
export const createMember = (email: string, password: string, owner: boolean) =>
  api<{ memberId: string }>("POST", "/v1/dashboard/members", { email, password, owner }).then((r) => r.memberId);
export const disableMember = (id: string) => api("POST", `/v1/dashboard/members/${id}:disable`, {});
export const setRequireTotp = (requireTotp: boolean) => api("PUT", "/v1/dashboard/settings/require-totp", { requireTotp });

export type Session = { id: string; ip?: string; userAgent?: string; createdAt?: string; lastSeenAt?: string; expiresAt?: string; current?: boolean };
export const listSessions = () => api<{ sessions?: Session[] }>("GET", "/v1/dashboard/sessions").then((r) => r.sessions ?? []);
export const revokeSession = (id: string) => api("POST", `/v1/dashboard/sessions/${id}:revoke`, {});
export const enrollTotp = () => api<{ provisioningUri: string }>("POST", "/v1/dashboard/totp:enroll", {}).then((r) => r.provisioningUri);
export const confirmTotp = (code: string) => api("POST", "/v1/dashboard/totp:confirm", { code });

export type Preferences = {
  preferences?: { category: string; channel?: string; enabled?: boolean }[];
  quietHours?: { startMinute?: number; endMinute?: number; timezone?: string };
};
export const getPreferences = (env: string, externalId: string) =>
  api<Preferences>("GET", `${envBase(env)}/subscribers/${encodeURIComponent(externalId)}/preferences`);
