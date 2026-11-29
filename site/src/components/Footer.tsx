import { Link } from "react-router";
import { CONTACT_EMAIL, DASHBOARD_URL } from "../config";

export function Footer() {
  return (
    <footer className="relative z-10 mt-20 bg-ink text-mist">
      <div aria-hidden="true" className="pointer-events-none absolute inset-0 bg-[url(/shards.svg)] bg-cover bg-center opacity-70" />
      <div className="relative mx-auto grid max-w-6xl gap-10 px-5 py-12 sm:grid-cols-2 lg:grid-cols-4">
        <div className="sm:col-span-2 lg:col-span-1">
          <div className="flex items-center gap-2.5">
            <img src="/favicon.svg" alt="" className="h-7 w-7" />
            <span className="text-lg font-semibold text-white">Rezify</span>
          </div>
          <p className="mt-3 max-w-xs text-sm text-mist/65">Push and in-app notifications for every app and service you run, from your own servers.</p>
        </div>
        <FooterCol title="Product" links={[["/#features", "Features"], ["/#how", "How it works"], ["/#security", "Security"], [DASHBOARD_URL, "Dashboard"]]} />
        <FooterCol title="Docs" links={[["/docs/introduction", "Introduction"], ["/docs/quick-start", "Quick start"], ["/docs/sending", "Sending"], ["/docs/providers", "Providers"]]} />
        <div>
          <h3 className="text-xs font-semibold uppercase tracking-wide text-mist/50">Company</h3>
          <ul className="mt-3 space-y-2 text-sm">
            <li><Link to="/#business" className="text-mist/75 hover:text-white">For business</Link></li>
            <li><a href={`mailto:${CONTACT_EMAIL}`} className="text-mist/75 hover:text-white">{CONTACT_EMAIL}</a></li>
          </ul>
        </div>
      </div>
      <div className="relative border-t border-white/[0.08]">
        <p className="mx-auto max-w-6xl px-5 py-5 text-xs text-mist/50">© {new Date().getFullYear()} Rezify. All rights reserved.</p>
      </div>
    </footer>
  );
}

function FooterCol({ title, links }: { title: string; links: [string, string][] }) {
  return (
    <div>
      <h3 className="text-xs font-semibold uppercase tracking-wide text-mist/50">{title}</h3>
      <ul className="mt-3 space-y-2 text-sm">
        {links.map(([to, label]) => (
          <li key={label}>
            {to.startsWith("/app") ? (
              <a href={to} className="text-mist/75 hover:text-white">{label}</a>
            ) : (
              <Link to={to} className="text-mist/75 hover:text-white">{label}</Link>
            )}
          </li>
        ))}
      </ul>
    </div>
  );
}
