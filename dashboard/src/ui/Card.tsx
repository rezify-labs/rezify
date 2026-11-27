import { useId, type ReactNode } from "react";

// The dashboard's card: frosted glass, a colored glow, and a border that draws itself
// clockwise from the top-left corner on hover.
export function GlassCard({ children, glow = "from-pine to-teal-500", active, mark, className = "" }: { children: ReactNode; glow?: string; active?: boolean; mark?: string; className?: string }) {
  const stroke = `edge-${useId().replace(/:/g, "")}`;
  return (
    <section
      className={`group relative isolate flex flex-col overflow-hidden rounded-2xl border border-white/80 bg-gradient-to-br from-white/85 via-white/70 to-white/55 p-5 shadow-[0_8px_32px_-8px_rgb(8_46_39/0.25),inset_0_1px_0_rgb(255_255_255/0.7),inset_0_0_0_1px_rgb(255_255_255/0.15)] backdrop-blur-xl backdrop-saturate-150 transition duration-300 hover:-translate-y-1 hover:bg-white/80 hover:shadow-[0_20px_50px_-12px_rgb(8_46_39/0.35),inset_0_1px_0_rgb(255_255_255/0.8)] ${
        active ? "ring-2 ring-teal-300/70" : ""
      } ${className}`}
    >
      <svg aria-hidden="true" className="pointer-events-none absolute inset-0 h-full w-full">
        <defs>
          <linearGradient id={stroke} x1="0" y1="0" x2="1" y2="1">
            <stop offset="0%" stopColor="#0f5a4b" />
            <stop offset="60%" stopColor="#2db496" />
            <stop offset="100%" stopColor="#ff6a3d" />
          </linearGradient>
        </defs>
        <rect
          width="100%" height="100%" rx="16" fill="none" stroke={`url(#${stroke})`} strokeWidth="4" pathLength={100}
          className="[stroke-dasharray:100] [stroke-dashoffset:100] transition-[stroke-dashoffset] duration-700 ease-out group-hover:[stroke-dashoffset:0] motion-reduce:transition-none"
        />
      </svg>
      <div aria-hidden="true" className={`pointer-events-none absolute -right-10 -top-12 -z-10 h-36 w-36 rounded-full bg-gradient-to-br opacity-20 blur-3xl transition-opacity duration-300 group-hover:opacity-35 ${glow}`} />
      <div aria-hidden="true" className="pointer-events-none absolute -bottom-16 -left-10 -z-10 h-32 w-32 rounded-full bg-pine/15 blur-3xl" />
      {mark && (
        <span aria-hidden="true" className={`pointer-events-none absolute -bottom-2 right-3 -z-10 select-none bg-gradient-to-br bg-clip-text text-6xl font-black tracking-tighter text-transparent opacity-15 ${glow}`}>
          {mark}
        </span>
      )}
      {children}
    </section>
  );
}

export function Badge({ text, tint, small }: { text: string; tint: string; small?: boolean }) {
  return (
    <div className={`grid shrink-0 place-items-center rounded-xl bg-gradient-to-br font-extrabold tracking-wide text-white shadow-lg ring-2 ring-white/70 ${tint} ${small ? "h-10 w-10 text-[10px]" : "h-12 w-12 text-xs"}`}>
      {text}
    </div>
  );
}

export function Pill({ on, children }: { on: boolean; children: ReactNode }) {
  return on ? (
    <span className="inline-flex items-center gap-1.5 rounded-full bg-pine/10 px-2.5 py-0.5 text-xs font-bold text-pine">
      <span className="h-1.5 w-1.5 rounded-full bg-pine" /> {children}
    </span>
  ) : (
    <span className="inline-flex items-center gap-1.5 rounded-full bg-ink/10 px-2.5 py-0.5 text-xs font-bold text-ink/85">
      <span className="h-1.5 w-1.5 rounded-full bg-ink/30" /> {children}
    </span>
  );
}

export const btn = {
  primary: "inline-flex items-center gap-2 rounded-lg bg-ink px-4 py-2 text-sm font-bold text-white shadow-md hover:bg-pine disabled:opacity-50",
  secondary: "inline-flex items-center gap-2 rounded-lg border border-pine/20 bg-white/70 px-4 py-2 text-sm font-bold text-pine hover:bg-white",
  danger: "rounded-lg px-3 py-2 text-sm font-semibold text-ember hover:bg-ember/10",
};
export const input = "mt-1 w-full rounded-lg border border-pine/20 bg-white/80 px-3 py-2 text-sm outline-none focus:border-pine focus:ring-2 focus:ring-pine/20";
