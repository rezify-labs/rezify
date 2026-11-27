import { NavLink, Outlet, useLocation } from "react-router";
import { useQueryClient } from "@tanstack/react-query";
import { logout, type Me } from "./api";
import { t, type Key } from "./i18n";
import Switcher from "./Switcher";
import { ErrorBoundary } from "./ui/ErrorPage";
import { WorkspaceProvider, useWorkspace } from "./workspace";

const nav: { to: string; label: Key }[] = [
  { to: "/", label: "nav.overview" },
  { to: "/setup", label: "nav.setup" },
  { to: "/send", label: "nav.send" },
  { to: "/notifications", label: "nav.notifications" },
  { to: "/templates", label: "nav.templates" },
  { to: "/subscribers", label: "nav.subscribers" },
  { to: "/webhooks", label: "nav.webhooks" },
  { to: "/keys", label: "nav.keys" },
  { to: "/members", label: "nav.members" },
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
      <aside className="flex w-60 shrink-0 flex-col bg-ink text-mist">
        <div className="flex items-center gap-2 px-5 py-5">
          <img src="/favicon.svg" alt="" className="h-7 w-7" />
          <span className="text-xl font-extrabold tracking-tight">{t("app.name")}</span>
        </div>
        <nav className="flex-1 px-3">
          {nav.map((n) => (
            <NavLink
              key={n.to}
              to={n.to}
              end={n.to === "/"}
              className={({ isActive }) =>
                `mb-0.5 block rounded-lg px-3 py-2 text-[15px] font-bold tracking-tight ${isActive ? "bg-pine text-white" : "text-mist hover:bg-white/10"}`
              }
            >
              {t(n.label)}
            </NavLink>
          ))}
        </nav>
        <div className="border-t border-white/10 px-5 py-4 text-sm">
          <div className="truncate text-mist/90">{me.email}</div>
          {me.owner && <div className="text-xs text-ember">{t("shell.owner")}</div>}
          <button onClick={signOut} className="mt-2 font-medium text-mist/90 hover:text-white">
            {t("shell.signOut")}
          </button>
        </div>
      </aside>
      <main className="relative flex-1 overflow-auto">
        {/* The brand mark as a watermark over the content area: 15% visible, behind
            everything, never catching clicks. */}
        <img
          src="/mark.svg"
          alt=""
          aria-hidden="true"
          className="pointer-events-none fixed left-[calc(50%+7.5rem)] top-1/2 -z-0 w-[22rem] max-w-[45vw] -translate-x-1/2 -translate-y-1/2 select-none opacity-15"
        />
        <header
          className={`relative z-10 flex items-center justify-end gap-2 border-b px-8 py-3 ${
            prod ? "border-ember/30 bg-ember/10 backdrop-blur-xl" : "border-white/50 bg-white/55 backdrop-blur-xl"
          }`}
        >
          <Switcher me={me} />
        </header>
        <div className="relative z-10 p-8">
          <ErrorBoundary key={location.pathname} onReset={() => queries.resetQueries()}>
            <Outlet />
          </ErrorBoundary>
        </div>
      </main>
    </div>
  );
}
