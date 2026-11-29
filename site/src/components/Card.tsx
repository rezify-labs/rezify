import { useId, type ReactNode } from "react";

// The dashboard's GlassCard: quiet white glass, a hairline border, a teal hairline on top,
// and on hover a thin border that draws itself from the top-left corner.
export function GlassCard({ children, className = "", active }: { children: ReactNode; className?: string; active?: boolean }) {
  const stroke = `edge-${useId().replace(/:/g, "")}`;
  return (
    <section
      className={`group relative isolate flex flex-col overflow-hidden rounded-xl border bg-gradient-to-br from-white/90 via-[#f3faf7]/90 to-[#e6f4ee]/90 p-5 shadow-[0_1px_2px_rgb(8_46_39/0.04),0_8px_24px_-12px_rgb(8_46_39/0.12)] backdrop-blur-xl transition-shadow duration-300 hover:shadow-[0_1px_2px_rgb(8_46_39/0.04),0_16px_40px_-16px_rgb(8_46_39/0.22)] ${
        active ? "border-pine/30" : "border-pine/[0.12]"
      } ${className}`}
    >
      <svg aria-hidden="true" className="pointer-events-none absolute inset-0 h-full w-full">
        <defs>
          <linearGradient id={stroke} x1="0" y1="0" x2="1" y2="1">
            <stop offset="0%" stopColor="#0f5a4b" />
            <stop offset="100%" stopColor="#2db496" />
          </linearGradient>
        </defs>
        <rect
          width="100%" height="100%" rx="12" fill="none" stroke={`url(#${stroke})`} strokeWidth="2" pathLength={100}
          className="[stroke-dasharray:100] [stroke-dashoffset:100] transition-[stroke-dashoffset] duration-700 ease-out group-hover:[stroke-dashoffset:0] motion-reduce:transition-none"
        />
      </svg>
      <span aria-hidden="true" className="pointer-events-none absolute inset-x-0 top-0 h-px bg-gradient-to-r from-transparent via-teal-400/50 to-transparent" />
      {children}
    </section>
  );
}

// A dark band in the sidebar's style: ink with the shattered-glass texture.
export function InkPanel({ children, className = "" }: { children: ReactNode; className?: string }) {
  return (
    <div className={`relative isolate overflow-hidden rounded-2xl bg-ink text-mist shadow-[0_24px_60px_-30px_rgb(8_46_39/0.6)] ${className}`}>
      <div aria-hidden="true" className="pointer-events-none absolute inset-0 -z-10 bg-[url(/shards.svg)] bg-cover bg-center" />
      <div aria-hidden="true" className="pointer-events-none absolute inset-0 -z-10 bg-gradient-to-br from-white/[0.07] via-transparent to-white/[0.03]" />
      {children}
    </div>
  );
}

export function IconBox({ children, dark }: { children: ReactNode; dark?: boolean }) {
  return (
    <div
      className={`grid h-10 w-10 shrink-0 place-items-center rounded-lg border ${
        dark ? "border-white/10 bg-white/[0.06] text-emerald-300" : "border-pine/15 bg-white text-pine shadow-[0_1px_2px_rgb(8_46_39/0.06)]"
      }`}
    >
      {children}
    </div>
  );
}

export const btn = {
  primary:
    "inline-flex h-10 items-center justify-center gap-2 rounded-lg bg-ink px-4 text-sm font-semibold text-white shadow-[0_1px_2px_rgb(8_46_39/0.2),inset_0_1px_0_rgb(255_255_255/0.1)] transition hover:bg-pine",
  secondary:
    "inline-flex h-10 items-center justify-center gap-2 rounded-lg border border-ink/10 bg-white px-4 text-sm font-semibold text-ink shadow-[0_1px_2px_rgb(8_46_39/0.05)] transition hover:bg-mist",
  light:
    "inline-flex h-10 items-center justify-center gap-2 rounded-lg bg-white px-4 text-sm font-semibold text-ink transition hover:bg-mist",
  ghostDark:
    "inline-flex h-10 items-center justify-center gap-2 rounded-lg border border-white/15 px-4 text-sm font-semibold text-white transition hover:bg-white/[0.06]",
};

export function Eyebrow({ children, dark }: { children: ReactNode; dark?: boolean }) {
  return (
    <span
      className={`inline-flex items-center gap-2 rounded-full border px-3 py-1 text-xs font-semibold ${
        dark ? "border-white/10 bg-white/[0.06] text-emerald-200" : "border-pine/15 bg-white/70 text-pine"
      }`}
    >
      <span className={`h-1.5 w-1.5 rounded-full ${dark ? "bg-emerald-300" : "bg-emerald-500"}`} />
      {children}
    </span>
  );
}
