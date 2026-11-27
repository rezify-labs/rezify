import type { LucideIcon } from "lucide-react";
import { Bell, Mail, MessageCircle, Send } from "lucide-react";

// Every screen's header: an icon tile, the title and a line under it, and the brand's
// notification art on wide screens.
export function PageHeader({ icon: Icon, title, subtitle, children }: { icon: LucideIcon; title: string; subtitle: string; children?: React.ReactNode }) {
  return (
    <div className="relative mb-8 flex flex-wrap items-center gap-5">
      <div className="grid h-20 w-20 shrink-0 place-items-center rounded-3xl bg-gradient-to-br from-emerald-100 to-teal-200/70 shadow-[0_10px_30px_-10px_rgb(15_90_75/0.4),inset_0_1px_0_white] ring-1 ring-white">
        <Icon className="h-10 w-10 text-ink" strokeWidth={2.4} />
      </div>
      <div className="min-w-0 flex-1">
        <h1 className="text-4xl font-extrabold tracking-tight text-ink">{title}</h1>
        <p className="mt-1 text-base font-medium text-ink/80">{subtitle}</p>
        <div className="mt-4 flex gap-1">
          <span className="h-1.5 w-20 rounded-full bg-gradient-to-r from-pine to-teal-400" />
          <span className="h-1.5 w-12 rounded-full bg-teal-200/70" />
        </div>
      </div>
      {children && <div className="flex items-center gap-2">{children}</div>}
      <Art />
    </div>
  );
}

function Tile({ icon: Icon, className }: { icon: LucideIcon; className: string }) {
  return (
    <div className={`absolute grid place-items-center rounded-2xl border border-white/80 bg-white/50 shadow-[0_10px_30px_-10px_rgb(15_90_75/0.45)] backdrop-blur-md ${className}`}>
      <Icon className="h-1/2 w-1/2 text-teal-600" strokeWidth={2.2} />
    </div>
  );
}

function Art() {
  return (
    <div aria-hidden="true" className="pointer-events-none relative hidden h-36 w-80 shrink-0 2xl:block">
      <div className="absolute inset-0 rounded-full bg-teal-300/30 blur-3xl" />
      <Tile icon={Send} className="left-4 top-10 h-16 w-16 animate-float [animation-delay:0.4s]" />
      <Tile icon={Mail} className="left-24 top-0 h-12 w-12 animate-float [animation-delay:1s]" />
      <div className="absolute left-36 top-2 grid h-32 w-32 animate-float place-items-center">
        <div className="absolute inset-4 rounded-full bg-gradient-to-br from-teal-400 to-ink opacity-30 blur-xl" />
        <Bell className="relative h-24 w-24 fill-teal-700 text-ink drop-shadow-2xl" strokeWidth={1.5} />
      </div>
      <Tile icon={MessageCircle} className="right-2 top-14 h-16 w-16 animate-float [animation-delay:1.6s]" />
    </div>
  );
}
