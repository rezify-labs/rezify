/** The absolute URL when it is on this origin, else null. */
export function sameOriginUrl(raw: string | undefined, origin: string): string | null {
  if (!raw) return null;
  try {
    const u = new URL(raw, origin);
    return u.origin === origin && /^https?:$/.test(u.protocol) ? u.href : null;
  } catch {
    return null; // not a URL, or a page without an origin (file:)
  }
}

/** Only same-origin pages: a push must not send the user to another site. */
export function safeUrl(raw: string | undefined, origin: string, fallback: string): string {
  return sameOriginUrl(raw, origin) ?? new URL(fallback, origin).href;
}
