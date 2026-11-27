import type { LucideIcon } from "lucide-react";

// Every screen's header: one compact row with the icon, title, context and actions.
export function PageHeader({ icon: Icon, title, subtitle, children }: { icon: LucideIcon; title: string; subtitle: string; children?: React.ReactNode }) {
  return (
    <div className="mb-6 flex flex-wrap items-center gap-3">
      <div className="grid h-10 w-10 shrink-0 place-items-center rounded-lg border border-pine/15 bg-white text-pine shadow-[0_1px_2px_rgb(8_46_39/0.06)]">
        <Icon className="h-5 w-5" strokeWidth={2} />
      </div>
      <div className="min-w-0 flex-1">
        <h1 className="text-xl font-semibold leading-tight tracking-tight text-ink">{title}</h1>
        <p className="truncate text-sm text-ink/65">{subtitle}</p>
      </div>
      {children && <div className="flex items-center gap-2">{children}</div>}
    </div>
  );
}
