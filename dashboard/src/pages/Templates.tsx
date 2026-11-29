import { useState, type FormEvent } from "react";
import { Link, useNavigate } from "react-router";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import { allPages, listTemplates, listWorkflows, saveWorkflow, type Workflow } from "../api";
import { t } from "../i18n";
import { useWorkspace } from "../workspace";
import { LayoutGrid } from "lucide-react";
import { PageHeader } from "../ui/PageHeader";
import { Badge, btn, GlassCard, input, Pill } from "../ui/Card";
import { Modal } from "../ui/Modal";
import { CardSkeleton } from "../ui/Skeleton";
import { toast } from "../ui/toast";

const keyRE = /^[a-z0-9][a-z0-9_-]{0,63}$/;
const grid = "grid grid-cols-1 gap-4 lg:grid-cols-2 2xl:grid-cols-3";

export default function Templates() {
  const { env } = useWorkspace();
  const [tab, setTab] = useState<"templates" | "workflows">("templates");
  if (!env) return null;
  return (
    <div>
      <PageHeader icon={LayoutGrid} title={t("tpl.title")} subtitle={t("tpl.intro")}>
          <div className="flex rounded-xl border border-white/60 bg-white/40 p-1 text-sm font-semibold backdrop-blur">
          {(["templates", "workflows"] as const).map((x) => (
            <button key={x} onClick={() => setTab(x)} className={`rounded-lg px-4 py-1.5 ${tab === x ? "bg-pine text-white shadow" : "text-pine hover:bg-white/60"}`}>
              {x === "templates" ? t("tpl.tabTemplates") : t("tpl.tabWorkflows")}
            </button>
          ))}
        </div>
      </PageHeader>
      {tab === "templates" ? <TemplateList env={env.id} /> : <WorkflowList env={env.id} />}
    </div>
  );
}

function TemplateList({ env }: { env: string }) {
  const navigate = useNavigate();
  const list = useQuery({ queryKey: ["templates", env], queryFn: () => allPages((tok) => listTemplates(env, tok)) });
  return (
    <>
      <div className="mb-4 flex justify-end">
        <button onClick={() => navigate("/templates/new")} className={btn.primary}>
          + {t("tpl.new")}
        </button>
      </div>
      <div className={grid}>
        {list.isPending ? (
          [0, 1, 2].map((i) => <CardSkeleton key={i} />)
        ) : list.data?.items.length ? (
          list.data.items.map((x) => (
            <GlassCard key={x.key} glow="from-pine to-teal-500" active>
              <div className="flex items-start gap-4">
                <Badge text={`v${x.version}`} tint="from-pine to-teal-500" />
                <div className="min-w-0 flex-1">
                  <div className="flex flex-wrap items-center justify-between gap-2">
                    <h2 className="truncate font-mono text-base font-semibold">{x.key}</h2>
                    <Pill on={!!x.usesSubscriber}>{x.usesSubscriber ? t("tpl.personal") : t("tpl.shared")}</Pill>
                  </div>
                  <p className="mt-0.5 text-xs font-semibold uppercase tracking-wider text-pine">
                    {t("tpl.updated")} {x.updatedAt ? new Date(x.updatedAt).toLocaleDateString() : ""}
                  </p>
                </div>
              </div>
              <p className="mb-4 mt-4 line-clamp-2 rounded-lg border border-white/40 bg-white/50 px-3 py-2 text-sm font-semibold text-ink">{x.title || "—"}</p>
              <div className="mt-auto flex border-t border-pine/10 pt-4">
                <Link to={`/templates/${x.key}`} className={btn.primary}>
                  {t("tpl.open")}
                </Link>
              </div>
            </GlassCard>
          ))
        ) : (
          <GlassCard className="lg:col-span-2 2xl:col-span-3">
            <p className="text-sm font-medium text-ink/90">{t("tpl.none")}</p>
          </GlassCard>
        )}
      </div>
    </>
  );
}

function WorkflowList({ env }: { env: string }) {
  const list = useQuery({ queryKey: ["workflows", env], queryFn: () => allPages((tok) => listWorkflows(env, tok)) });
  const [editing, setEditing] = useState<Workflow | "new" | null>(null);
  return (
    <>
      <div className="mb-4 flex justify-end">
        <button onClick={() => setEditing("new")} className={btn.primary}>
          + {t("wf.new")}
        </button>
      </div>
      <div className={grid}>
        {list.isPending ? (
          [0, 1, 2].map((i) => <CardSkeleton key={i} />)
        ) : list.data?.items.length ? (
          list.data.items.map((w) => {
            const tx = w.lane === "LANE_TRANSACTIONAL";
            return (
              <GlassCard key={w.key} glow={w.critical ? "from-ember to-orange-500" : "from-pine to-teal-500"} active>
                <div className="flex items-start gap-4">
                  <Badge text={w.critical ? "OTP" : tx ? "TX" : "BULK"} tint={w.critical ? "from-ember to-orange-600" : tx ? "from-sky-500 to-indigo-600" : "from-pine to-teal-500"} />
                  <div className="min-w-0 flex-1">
                    <div className="flex flex-wrap items-center justify-between gap-2">
                      <h2 className="truncate font-mono text-base font-semibold">{w.key}</h2>
                      {w.critical && <span className="rounded-full bg-ember/15 px-2.5 py-0.5 text-xs font-semibold text-ember">Critical</span>}
                    </div>
                    <p className="mt-0.5 text-xs font-semibold uppercase tracking-wider text-pine">
                      {w.category} · {tx ? "Transactional" : "Bulk"}
                    </p>
                  </div>
                </div>
                <p className="mb-4 mt-4 text-sm font-medium text-ink">
                  {t("wf.sends")} <code className="rounded bg-white/60 px-1.5 py-0.5 font-semibold">{w.templateKey}</code>
                  {w.frequencyCap && (
                    <span className="block text-xs text-ink/80">
                      {t("wf.cap")}: {w.frequencyCap.count} / {Math.round(w.frequencyCap.windowSeconds / 3600)}h
                    </span>
                  )}
                </p>
                <div className="mt-auto flex border-t border-pine/10 pt-4">
                  <button onClick={() => setEditing(w)} className={btn.secondary}>
                    {t("wf.edit")}
                  </button>
                </div>
              </GlassCard>
            );
          })
        ) : (
          <GlassCard className="lg:col-span-2 2xl:col-span-3">
            <p className="text-sm font-medium text-ink/90">{t("wf.none")}</p>
          </GlassCard>
        )}
      </div>
      <Modal open={editing !== null} onClose={() => setEditing(null)} title={editing === "new" ? t("wf.new") : t("wf.edit")} icon={<Badge text="WF" tint="from-pine to-teal-500" small />}>
        {editing !== null && <WorkflowForm env={env} initial={editing === "new" ? undefined : editing} done={() => setEditing(null)} />}
      </Modal>
    </>
  );
}

function WorkflowForm({ env, initial, done }: { env: string; initial?: Workflow; done: () => void }) {
  const queries = useQueryClient();
  const templates = useQuery({ queryKey: ["templates", env], queryFn: () => allPages((tok) => listTemplates(env, tok)) });
  const [w, setW] = useState<Workflow>(initial ?? { key: "", category: "", lane: "LANE_BULK", critical: false, templateKey: "" });
  const [capped, setCapped] = useState(!!initial?.frequencyCap);
  const [cap, setCap] = useState({ count: initial?.frequencyCap?.count ?? 3, hours: Math.round((initial?.frequencyCap?.windowSeconds ?? 86400) / 3600) });
  const [busy, setBusy] = useState(false);
  async function submit(e: FormEvent) {
    e.preventDefault();
    setBusy(true);
    try {
      await saveWorkflow(env, { ...w, frequencyCap: capped && !w.critical ? { count: cap.count, windowSeconds: cap.hours * 3600 } : undefined });
      await queries.invalidateQueries({ queryKey: ["workflows", env] });
      toast.success(t("wf.saved"));
      done();
    } catch (err) {
      toast.error(err instanceof Error ? err.message : String(err));
    } finally {
      setBusy(false);
    }
  }
  return (
    <form onSubmit={submit} className="mt-4 space-y-4">
      <label className="block text-sm font-semibold">
        {t("tpl.key")}
        <input className={`${input} font-mono`} required pattern={keyRE.source} disabled={!!initial} value={w.key} onChange={(e) => setW({ ...w, key: e.target.value })} />
      </label>
      <label className="block text-sm font-semibold">
        {t("wf.category")}
        <input className={`${input} font-mono`} required pattern={keyRE.source} value={w.category} onChange={(e) => setW({ ...w, category: e.target.value })} />
        <span className="mt-1 block text-xs font-medium text-ink/80">{t("wf.categoryHint")}</span>
      </label>
      <div className="grid grid-cols-2 gap-4">
        <label className="text-sm font-semibold">
          {t("wf.lane")}
          <select className={input} value={w.lane} disabled={w.critical} onChange={(e) => setW({ ...w, lane: e.target.value })}>
            <option value="LANE_BULK">Bulk</option>
            <option value="LANE_TRANSACTIONAL">Transactional</option>
          </select>
        </label>
        <label className="text-sm font-semibold">
          {t("wf.template")}
          <select className={input} required value={w.templateKey} onChange={(e) => setW({ ...w, templateKey: e.target.value })}>
            <option value="">—</option>
            {templates.data?.items.map((x) => (
              <option key={x.key} value={x.key}>
                {x.key}
              </option>
            ))}
          </select>
        </label>
      </div>
      <label className="flex items-start gap-2 text-sm font-medium">
        <input type="checkbox" className="mt-1" checked={!!w.critical} onChange={(e) => setW({ ...w, critical: e.target.checked, lane: e.target.checked ? "LANE_TRANSACTIONAL" : (initial?.lane ?? "LANE_BULK") })} />
        {t("wf.critical")}
      </label>
      <label className="flex items-start gap-2 text-sm font-medium">
        <input type="checkbox" className="mt-1" checked={!!w.inbox} onChange={(e) => setW({ ...w, inbox: e.target.checked })} />
        {t("wf.inbox")}
      </label>
      {!w.critical && (
        <div className="rounded-xl border border-white/60 bg-white/40 p-3">
          <label className="flex items-center gap-2 text-sm font-semibold">
            <input type="checkbox" checked={capped} onChange={(e) => setCapped(e.target.checked)} /> {t("wf.cap")}
          </label>
          {capped && (
            <div className="mt-2 flex items-center gap-2 text-sm font-medium">
              {t("wf.capCount")}
              <input type="number" min={1} max={100} className={`${input} !mt-0 w-20`} value={cap.count} onChange={(e) => setCap({ ...cap, count: Number(e.target.value) })} />
              {t("wf.capWindow")}
              <input type="number" min={1} max={168} className={`${input} !mt-0 w-20`} value={cap.hours} onChange={(e) => setCap({ ...cap, hours: Number(e.target.value) })} />
            </div>
          )}
        </div>
      )}
      <button disabled={busy} className={btn.primary}>
        {busy ? t("common.saving") : t("common.save")}
      </button>
    </form>
  );
}
