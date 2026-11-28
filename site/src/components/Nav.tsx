import { useEffect, useState } from "react";
import { Link, NavLink, useLocation } from "react-router";
import { ArrowUpRight, Menu, X } from "lucide-react";
import { DASHBOARD_URL } from "../config";
import { btn } from "./Card";

const links = [
  { to: "/#features", label: "Features" },
  { to: "/#how", label: "How it works" },
  { to: "/#business", label: "For business" },
  { to: "/#security", label: "Security" },
];

export function Nav() {
  const [open, setOpen] = useState(false);
  const { pathname, hash } = useLocation();
  useEffect(() => setOpen(false), [pathname, hash]);
  return (
    <header className="sticky top-0 z-40 px-3 pt-3 sm:px-5">
      <div className="mx-auto flex h-14 max-w-6xl items-center gap-3 rounded-xl border border-pine/[0.12] bg-white/80 px-3 shadow-[0_1px_2px_rgb(8_46_39/0.04),0_8px_24px_-12px_rgb(8_46_39/0.15)] backdrop-blur-xl sm:px-4">
        <Link to="/" className="flex items-center gap-2.5" aria-label="Rezify home">
          <img src="/favicon.svg" alt="" className="h-7 w-7" />
          <span className="text-lg font-semibold tracking-tight">Rezify</span>
        </Link>
        <nav className="ml-6 hidden items-center gap-1 lg:flex">
          {links.map((l) => (
            <Link key={l.to} to={l.to} className="rounded-lg px-3 py-1.5 text-sm font-semibold text-ink/70 transition hover:bg-pine/[0.06] hover:text-ink">
              {l.label}
            </Link>
          ))}
          <NavLink
            to="/docs"
            className={({ isActive }) =>
              `rounded-lg px-3 py-1.5 text-sm font-semibold transition hover:bg-pine/[0.06] hover:text-ink ${isActive ? "bg-pine/[0.06] text-ink" : "text-ink/70"}`
            }
          >
            Docs
          </NavLink>
        </nav>
        <div className="ml-auto flex items-center gap-2">
          <span className="hidden sm:block">
            <a href={DASHBOARD_URL} className={`${btn.primary} h-9`}>
              Open dashboard <ArrowUpRight className="h-4 w-4" />
            </a>
          </span>
          <button
            type="button"
            onClick={() => setOpen((o) => !o)}
            className="grid h-9 w-9 place-items-center rounded-lg border border-ink/10 bg-white text-ink lg:hidden"
            aria-label={open ? "Close menu" : "Open menu"}
            aria-expanded={open}
          >
            {open ? <X className="h-4 w-4" /> : <Menu className="h-4 w-4" />}
          </button>
        </div>
      </div>
      {open && (
        <div className="mx-auto mt-2 max-w-6xl rounded-xl border border-pine/[0.12] bg-white/95 p-2 shadow-[0_16px_40px_-16px_rgb(8_46_39/0.3)] backdrop-blur-xl lg:hidden">
          {[...links, { to: "/docs", label: "Docs" }].map((l) => (
            <Link key={l.to} to={l.to} className="block rounded-lg px-3 py-2.5 text-sm font-semibold text-ink/80 hover:bg-pine/[0.06]">
              {l.label}
            </Link>
          ))}
          <a href={DASHBOARD_URL} className={`${btn.primary} mt-1 w-full`}>
            Open dashboard <ArrowUpRight className="h-4 w-4" />
          </a>
        </div>
      )}
    </header>
  );
}
