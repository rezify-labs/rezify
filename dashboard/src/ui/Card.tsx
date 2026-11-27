import { useId, type ReactNode } from "react";

// The dashboard's card: quiet white glass with a hairline border; on hover a thin border
// draws itself clockwise from the top-left corner.
export function GlassCard({ children, active, className = "" }: { children: ReactNode; glow?: string; active?: boolean; mark?: string; className?: string }) {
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

// Badge: a monogram tile; the provider's color shows only as a small accent bar.
export function Badge({ text, tint, small }: { text: string; tint: string; small?: boolean }) {
  return (
    <div className={`relative grid shrink-0 place-items-center overflow-hidden rounded-lg border border-ink/10 bg-gradient-to-b from-white to-mist font-semibold tracking-wide text-ink ${small ? "h-9 w-9 text-[10px]" : "h-11 w-11 text-[11px]"}`}>
      <span className={`absolute inset-x-0 bottom-0 h-0.5 bg-gradient-to-r ${tint}`} />
      {text}
    </div>
  );
}

export function Pill({ on, children }: { on: boolean; children: ReactNode }) {
  return (
    <span className={`inline-flex items-center gap-1.5 rounded-full border px-2 py-0.5 text-[11px] font-semibold ${on ? "border-pine/20 bg-pine/5 text-pine" : "border-ink/10 bg-white text-ink/70"}`}>
      <span className={`h-1.5 w-1.5 rounded-full ${on ? "bg-emerald-500" : "bg-ink/25"}`} /> {children}
    </span>
  );
}

export const btn = {
  primary: "inline-flex h-9 items-center gap-2 rounded-lg bg-ink px-3.5 text-sm font-semibold text-white shadow-[0_1px_2px_rgb(8_46_39/0.2),inset_0_1px_0_rgb(255_255_255/0.1)] transition hover:bg-pine disabled:opacity-50",
  secondary: "inline-flex h-9 items-center gap-2 rounded-lg border border-ink/10 bg-white px-3.5 text-sm font-semibold text-ink shadow-[0_1px_2px_rgb(8_46_39/0.05)] transition hover:bg-mist",
  danger: "inline-flex h-9 items-center gap-2 rounded-lg px-3 text-sm font-semibold text-ember transition hover:bg-ember/10",
};
export const input = "mt-1.5 w-full rounded-lg border border-ink/10 bg-white px-3 py-2 text-sm shadow-[0_1px_2px_rgb(8_46_39/0.04)] outline-none transition focus:border-pine/50 focus:ring-4 focus:ring-pine/10";
