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
