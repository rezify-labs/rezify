import { NavLink, Outlet, useLocation } from "react-router";
import { Bell, Code2, Home, LayoutGrid, LogOut, Search, Send, Settings, UserCog, Users, Webhook, type LucideIcon } from "lucide-react";
import { useQueryClient } from "@tanstack/react-query";
import { logout, type Me } from "./api";
import { t, type Key } from "./i18n";
import Switcher from "./Switcher";
import { ErrorBoundary } from "./ui/ErrorPage";
import { Backdrop } from "./ui/Backdrop";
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
    window.location.assign(`${import.meta.env.BASE_URL}login`);
  }
  return (
    <div className="flex h-screen overflow-hidden">
      <aside className="relative flex w-64 shrink-0 flex-col overflow-hidden bg-ink text-mist">
        {/* shattered glass: faint cracked facets and a glossy sheen */}
        <div aria-hidden="true" className="pointer-events-none absolute inset-0 bg-cover bg-center" style={{ backgroundImage: `url(${import.meta.env.BASE_URL}shards.svg)` }} />
        <div aria-hidden="true" className="pointer-events-none absolute inset-0 bg-gradient-to-br from-white/[0.07] via-transparent to-white/[0.03]" />
        <div className="relative flex items-center gap-2.5 px-5 py-5">
          <img src={`${import.meta.env.BASE_URL}favicon.svg`} alt="" className="h-7 w-7" />
          <span className="text-lg font-semibold tracking-tight text-white">{t("app.name")}</span>
        </div>
        <nav className="relative mt-2 flex-1 space-y-0.5 overflow-y-auto px-3">
          {nav.map((n) => (
            <NavLink
              key={n.to}
              to={n.to}
              end={n.to === "/"}
              className={({ isActive }) =>
                `group relative flex items-center gap-3 rounded-lg px-3 py-2 text-sm font-semibold transition ${
                  isActive ? "bg-white/[0.08] text-white shadow-[inset_0_1px_0_rgb(255_255_255/0.06)]" : "text-mist/75 hover:bg-white/[0.04] hover:text-white"
                }`
              }
            >
              {({ isActive }) => (
                <>
                  <n.icon className={`h-4 w-4 ${isActive ? "text-emerald-300" : "text-mist/60 group-hover:text-white"}`} strokeWidth={2} />
                  {t(n.label)}
                </>
              )}
            </NavLink>
          ))}
        </nav>
        <div className="relative m-3 rounded-xl border border-white/[0.08] bg-white/[0.03] p-3">
          <NavLink to="/account" className="flex items-center gap-3 rounded-lg hover:bg-white/[0.04]" aria-label={t("account.title")}>
            <span className="grid h-8 w-8 shrink-0 place-items-center rounded-full bg-pine text-sm font-semibold text-white ring-1 ring-white/20">
              {me.email.slice(0, 1).toUpperCase()}
            </span>
            <div className="min-w-0">
              <div className="truncate text-[13px] font-semibold text-white">{me.email}</div>
              <div className="text-xs text-mist/60">{me.owner ? t("shell.owner") : t("shell.member")}</div>
            </div>
          </NavLink>
          <button onClick={signOut} className="mt-3 flex w-full items-center gap-2 border-t border-white/[0.08] pt-3 text-[13px] font-semibold text-mist/70 hover:text-white">
            <LogOut className="h-4 w-4" /> {t("shell.signOut")}
          </button>
        </div>
      </aside>
      <main className="relative flex-1 overflow-auto">
        <Backdrop />
        <header className="sticky top-0 z-20 px-6 pt-4">
          <div
            className={`flex items-center gap-3 rounded-xl border px-2.5 py-2 shadow-[0_1px_2px_rgb(8_46_39/0.04),0_8px_24px_-16px_rgb(8_46_39/0.2)] backdrop-blur-xl ${
              prod ? "border-ember/30 bg-ember/[0.06]" : "border-ink/[0.07] bg-white/80"
            }`}
          >
            <label className="flex w-full max-w-xs items-center gap-2 rounded-lg border border-ink/[0.07] bg-mist/60 px-3 py-1.5 text-sm text-ink/60">
              <Search className="h-4 w-4" />
              <input className="w-full bg-transparent outline-none placeholder:text-ink/50" placeholder={t("shell.search")} aria-label={t("shell.search")} />
              <kbd className="hidden rounded border border-ink/10 bg-white px-1.5 text-[10px] font-semibold text-ink/50 sm:inline">⌘K</kbd>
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
