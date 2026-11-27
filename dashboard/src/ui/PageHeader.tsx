import type { LucideIcon } from "lucide-react";

// Every screen's header: a small icon, the title, one line of context, and actions.
export function PageHeader({ icon: Icon, title, subtitle, children }: { icon: LucideIcon; title: string; subtitle: string; children?: React.ReactNode }) {
  return (
    <div className="mb-8 flex flex-wrap items-end gap-4 border-b border-ink/[0.07] pb-6">
      <div className="min-w-0 flex-1">
        <div className="mb-3 inline-flex items-center gap-2 rounded-full border border-ink/10 bg-white/80 px-2.5 py-1 text-xs font-semibold text-pine">
          <Icon className="h-3.5 w-3.5" strokeWidth={2} /> {title}
        </div>
        <h1 className="text-3xl font-semibold tracking-tight text-ink">{title}</h1>
        <p className="mt-1.5 max-w-2xl text-[15px] text-ink/70">{subtitle}</p>
      </div>
      {children && <div className="flex items-center gap-2">{children}</div>}
    </div>
  );
}
