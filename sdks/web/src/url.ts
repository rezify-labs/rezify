/** Only same-origin pages: a push must not send the user to another site. */
export function safeUrl(raw: string | undefined, origin: string, fallback: string): string {
  const base = new URL(fallback, origin).href;
  if (!raw) return base;
  try {
    const u = new URL(raw, origin);
    return u.origin === origin ? u.href : base;
  } catch {
    return base;
  }
}
