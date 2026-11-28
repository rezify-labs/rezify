import { useEffect, useMemo, useRef, useState } from "react";
import { Link, Navigate, NavLink, useParams } from "react-router";
import { ArrowLeft, ArrowRight, BookOpen, ChevronDown, Search } from "lucide-react";
import { Marked } from "marked";
import { docs, firstDoc, groups } from "../docs";
import { GlassCard } from "../components/Card";

const slugify = (s: string) =>
  s.toLowerCase().replace(/<[^>]+>/g, "").replace(/[`*_]/g, "").replace(/[^a-z0-9]+/g, "-").replace(/^-|-$/g, "");

type Heading = { id: string; text: string; depth: number };

// Renders a page's Markdown (our own files) with ids on h2/h3 for the "On this page" list.
function render(md: string): { html: string; headings: Heading[] } {
  const headings: Heading[] = [];
  const marked = new Marked({ gfm: true });
  marked.use({
    renderer: {
      heading({ tokens, depth, text }) {
        const inner = this.parser.parseInline(tokens);
        if (depth === 1) return `<h1>${inner}</h1>`;
        const id = slugify(text);
        if (depth <= 3) headings.push({ id, text: text.replace(/`/g, ""), depth });
        return `<h${depth} id="${id}">${inner}</h${depth}>`;
      },
      link({ href, tokens }) {
        const inner = this.parser.parseInline(tokens);
        const external = /^https?:/.test(href);
        return `<a href="${href}"${external ? ' target="_blank" rel="noreferrer"' : ""}>${inner}</a>`;
      },
    },
  });
  return { html: marked.parse(md, { async: false }) as string, headings };
}

const copyIcon = `<svg xmlns="http://www.w3.org/2000/svg" width="14" height="14" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true"><rect width="14" height="14" x="8" y="8" rx="2"/><path d="M4 16c-1.1 0-2-.9-2-2V4c0-1.1.9-2 2-2h10c1.1 0 2 .9 2 2"/></svg>`;
const checkIcon = `<svg xmlns="http://www.w3.org/2000/svg" width="14" height="14" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true"><path d="M20 6 9 17l-5-5"/></svg>`;

export default function Docs() {
  const { slug } = useParams();
  const index = docs.findIndex((d) => d.slug === slug);
  const doc = docs[index];
  const { html, headings } = useMemo(() => (doc ? render(doc.body) : { html: "", headings: [] }), [doc]);
  const body = useRef<HTMLDivElement>(null);
  const [query, setQuery] = useState("");
  const [menu, setMenu] = useState(false);

  useEffect(() => {
    setMenu(false);
    if (doc) document.title = `${doc.title} · Rezify docs`;
  }, [doc]);

  // A copy button on every code block.
  useEffect(() => {
    body.current?.querySelectorAll("pre").forEach((pre) => {
      if (pre.querySelector(".copy")) return;
      const b = document.createElement("button");
      b.type = "button";
      b.className = "copy";
      b.setAttribute("aria-label", "Copy code");
      b.innerHTML = copyIcon;
      b.onclick = async () => {
        try {
          await navigator.clipboard.writeText(pre.querySelector("code")?.textContent ?? "");
          b.innerHTML = checkIcon;
          setTimeout(() => (b.innerHTML = copyIcon), 1500);
        } catch {
          /* the clipboard may be blocked; nothing else to do */
        }
      };
      pre.appendChild(b);
    });
  }, [html]);

  if (!doc) return <Navigate to={`/docs/${firstDoc}`} replace />;
  const q = query.trim().toLowerCase();
  const shown = docs.filter((d) => !q || d.title.toLowerCase().includes(q) || d.body.toLowerCase().includes(q));
  const prev = docs[index - 1];
  const next = docs[index + 1];

  const sidebar = (
    <nav aria-label="Documentation">
      <label className="relative block">
        <Search className="pointer-events-none absolute left-3 top-1/2 h-4 w-4 -translate-y-1/2 text-ink/40" aria-hidden="true" />
        <input
          value={query}
          onChange={(e) => setQuery(e.target.value)}
          placeholder="Search the docs"
          aria-label="Search the docs"
          className="h-9 w-full rounded-lg border border-ink/10 bg-white pl-9 pr-3 text-sm outline-none transition focus:border-pine/50 focus:ring-4 focus:ring-pine/10"
        />
      </label>
      {groups.map((g) => {
        const items = shown.filter((d) => d.group === g);
        if (!items.length) return null;
        return (
          <div key={g} className="mt-5">
            <h3 className="px-3 text-[11px] font-semibold uppercase tracking-wide text-ink/45">{g}</h3>
            <ul className="mt-1.5 space-y-0.5">
              {items.map((d) => (
                <li key={d.slug}>
                  <NavLink
                    to={`/docs/${d.slug}`}
                    className={({ isActive }) =>
                      `block rounded-lg px-3 py-1.5 text-sm font-semibold transition ${isActive ? "bg-ink text-white" : "text-ink/70 hover:bg-white/70 hover:text-ink"}`
                    }
                  >
                    <span className="flex items-center justify-between gap-2">
                      {d.title}
                      {d.unpublished && <span className="shrink-0 rounded-full border border-amber-500/30 bg-amber-500/10 px-1.5 text-[10px] font-semibold text-amber-700">Soon</span>}
                    </span>
                  </NavLink>
                </li>
              ))}
            </ul>
          </div>
        );
      })}
      {!shown.length && <p className="mt-5 px-3 text-sm text-ink/60">No page matches “{query}”.</p>}
    </nav>
  );

  return (
    <div className="mx-auto max-w-7xl px-3 pt-8 sm:px-5">
      <div className="grid gap-6 lg:grid-cols-[15rem_minmax(0,1fr)] xl:grid-cols-[15rem_minmax(0,1fr)_13rem]">
        <aside className="hidden lg:block">
          <div className="sticky top-24 max-h-[calc(100vh-7rem)] overflow-y-auto pb-6 pr-1">{sidebar}</div>
        </aside>

        <div className="min-w-0">
          <div className="mb-4 lg:hidden">
            <button
              type="button"
              onClick={() => setMenu((m) => !m)}
              aria-expanded={menu}
              className="flex h-10 w-full items-center gap-2 rounded-lg border border-pine/[0.12] bg-white/80 px-3 text-sm font-semibold backdrop-blur-xl"
            >
              <BookOpen className="h-4 w-4 text-pine" /> {doc.title}
              <ChevronDown className={`ml-auto h-4 w-4 transition ${menu ? "rotate-180" : ""}`} />
            </button>
            {menu && <div className="mt-2 rounded-xl border border-pine/[0.12] bg-white/90 p-3 backdrop-blur-xl">{sidebar}</div>}
          </div>

          <GlassCard className="!p-5 sm:!p-9">
            <p className="text-xs font-semibold uppercase tracking-wide text-pine/80">{doc.group}</p>
            {doc.unpublished && (
              <div role="note" className="mt-3 rounded-lg border border-amber-500/30 bg-amber-500/10 px-4 py-3 text-sm text-amber-800">
                <span className="font-semibold">Not yet published.</span> This page describes what is coming; names and details may change before release.
              </div>
            )}
            <article ref={body} className="doc mt-2" dangerouslySetInnerHTML={{ __html: html }} />
          </GlassCard>

          <div className="mt-5 grid gap-3 sm:grid-cols-2">
            {prev ? (
              <Link to={`/docs/${prev.slug}`} className="group rounded-xl border border-pine/[0.12] bg-white/70 p-4 backdrop-blur-xl transition hover:border-pine/30">
                <span className="flex items-center gap-1.5 text-xs font-semibold text-ink/50"><ArrowLeft className="h-3.5 w-3.5" /> Previous</span>
                <span className="mt-1 block text-sm font-semibold">{prev.title}</span>
              </Link>
            ) : <span />}
            {next && (
              <Link to={`/docs/${next.slug}`} className="group rounded-xl border border-pine/[0.12] bg-white/70 p-4 text-right backdrop-blur-xl transition hover:border-pine/30">
                <span className="flex items-center justify-end gap-1.5 text-xs font-semibold text-ink/50">Next <ArrowRight className="h-3.5 w-3.5" /></span>
                <span className="mt-1 block text-sm font-semibold">{next.title}</span>
              </Link>
            )}
          </div>
        </div>

        <aside className="hidden xl:block">
          {headings.length > 1 && (
            <div className="sticky top-24">
              <h3 className="text-[11px] font-semibold uppercase tracking-wide text-ink/45">On this page</h3>
              <ul className="mt-2 space-y-1.5 border-l border-pine/15 text-[13px]">
                {headings.map((h) => (
                  <li key={h.id}>
                    <a href={`#${h.id}`} className={`-ml-px block border-l border-transparent text-ink/60 hover:border-pine hover:text-ink ${h.depth === 3 ? "pl-6" : "pl-3"}`}>
                      {h.text}
                    </a>
                  </li>
                ))}
              </ul>
            </div>
          )}
        </aside>
      </div>
    </div>
  );
}
