import { NavLink, Outlet, useLocation } from "react-router";
import { Bell, Code2, Home, LayoutGrid, LogOut, Search, Send, Settings, UserCog, Users, Webhook, type LucideIcon } from "lucide-react";
import { useQueryClient } from "@tanstack/react-query";
import { logout, type Me } from "./api";
import { t, type Key } from "./i18n";
import Switcher from "./Switcher";
import { ErrorBoundary } from "./ui/ErrorPage";
import { WorkspaceProvider, useWorkspace } from "./workspace";

const nav: { to: string; label: Key; icon: LucideIcon }[] = [
  { to: "/", label: "nav.overview", icon: Home },
  { to: "/setup", label: "nav.setup", icon: Settings },
  { to: "/send", label: "nav.send", icon: Send },
  { to: "/notifications", label: "nav.notifications", icon: Bell },
  { to: "/templates", label: "nav.templates", icon: LayoutGrid },
  { to: "/subscribers", label: "nav.subscribers", icon: Users },
  { to: "/webhooks", label: "nav.webhooks", icon: Webhook },
  { to: "/keys", label: "nav.keys", icon: Code2 },
  { to: "/members", label: "nav.members", icon: UserCog },
];

export default function Shell({ me }: { me: Me }) {
  return (
    <WorkspaceProvider>
      <Frame me={me} />
    </WorkspaceProvider>
  );
}

function Frame({ me }: { me: Me }) {
  const ws = useWorkspace();
  const location = useLocation();
  const prod = ws.env?.kind === "production";
  const queries = useQueryClient();
  async function signOut() {
    await logout();
    queries.removeQueries();
    window.location.assign("/login");
  }
  return (
    <div className="flex h-screen overflow-hidden">
      <aside className="relative flex w-64 shrink-0 flex-col overflow-hidden bg-gradient-to-b from-ink via-[#0a3a31] to-[#0b4337] text-mist">
        {/* soft light curves, as in the brand art */}
        <svg aria-hidden="true" className="pointer-events-none absolute -bottom-10 left-0 h-80 w-full opacity-40" viewBox="0 0 256 320" fill="none" preserveAspectRatio="none">
          <path d="M-20 300 C 80 220, 160 260, 280 120" stroke="url(#side)" strokeWidth="1.5" />
          <path d="M-20 320 C 90 250, 170 290, 280 160" stroke="url(#side)" strokeWidth="1" />
          <path d="M-20 340 C 100 280, 180 310, 280 200" stroke="url(#side)" strokeWidth="0.75" />
          <defs>
            <linearGradient id="side" x1="0" y1="1" x2="1" y2="0">
              <stop offset="0" stopColor="#2db496" stopOpacity="0" />
              <stop offset="0.6" stopColor="#2db496" />
              <stop offset="1" stopColor="#a7f3d0" stopOpacity="0" />
            </linearGradient>
          </defs>
        </svg>
        <div className="relative flex items-center gap-3 px-6 py-6">
          <img src="/favicon.svg" alt="" className="h-9 w-9 drop-shadow-lg" />
          <span className="text-2xl font-extrabold tracking-tight text-white">{t("app.name")}</span>
        </div>
        <nav className="relative mt-2 flex-1 space-y-1 overflow-y-auto pr-3">
          {nav.map((n) => (
            <NavLink
              key={n.to}
              to={n.to}
              end={n.to === "/"}
              className={({ isActive }) =>
                `group relative flex items-center gap-3 rounded-r-full py-3 pl-6 pr-4 text-[15px] font-bold tracking-tight transition ${
                  isActive ? "bg-gradient-to-r from-white/15 to-white/5 text-white shadow-[inset_0_1px_0_rgb(255_255_255/0.08)]" : "text-mist/90 hover:bg-white/5 hover:text-white"
                }`
              }
            >
              {({ isActive }) => (
                <>
                  {isActive && <span className="absolute left-0 top-1/2 h-8 w-1 -translate-y-1/2 rounded-r-full bg-emerald-300" />}
                  <n.icon className={`h-5 w-5 ${isActive ? "text-emerald-200" : "text-mist/80 group-hover:text-white"}`} strokeWidth={2.2} />
                  {t(n.label)}
                </>
              )}
            </NavLink>
          ))}
        </nav>
        <div className="relative m-3 rounded-2xl border border-white/10 bg-white/5 p-3 backdrop-blur">
          <div className="flex items-center gap-3">
            <span className="grid h-10 w-10 shrink-0 place-items-center rounded-full bg-gradient-to-br from-emerald-400 to-teal-600 text-base font-extrabold text-white shadow-lg">
              {me.email.slice(0, 1).toUpperCase()}
            </span>
            <div className="min-w-0">
              <div className="truncate text-sm font-bold text-white">{me.email}</div>
              <div className="text-xs font-semibold text-emerald-200">{me.owner ? t("shell.owner") : t("shell.member")}</div>
            </div>
          </div>
          <button onClick={signOut} className="mt-3 flex w-full items-center gap-2 border-t border-white/10 pt-3 text-sm font-bold text-mist/90 hover:text-white">
            <LogOut className="h-4 w-4" /> {t("shell.signOut")}
          </button>
        </div>
      </aside>
      <main className="relative flex-1 overflow-auto">
        <header className="sticky top-0 z-20 px-6 pt-4">
          <div
            className={`flex items-center gap-3 rounded-2xl border px-3 py-2.5 shadow-[0_8px_30px_-12px_rgb(8_46_39/0.25)] backdrop-blur-xl ${
              prod ? "border-ember/30 bg-ember/10" : "border-white/70 bg-white/60"
            }`}
          >
            <label className="flex w-full max-w-xs items-center gap-2 rounded-xl bg-white/70 px-3 py-2 text-sm text-ink/70">
              <Search className="h-4 w-4" />
              <input className="w-full bg-transparent font-medium outline-none placeholder:text-ink/60" placeholder={t("shell.search")} aria-label={t("shell.search")} />
              <kbd className="hidden rounded bg-ink/5 px-1.5 text-xs font-bold text-ink/60 sm:inline">⌘K</kbd>
            </label>
            <div className="ml-auto">
              <Switcher me={me} />
            </div>
          </div>
        </header>
        <div className="relative z-10 px-6 pb-8 pt-6">
          <ErrorBoundary key={location.pathname} onReset={() => queries.resetQueries()}>
            <Outlet />
          </ErrorBoundary>
        </div>
      </main>
    </div>
  );
}
