import { useState } from "react";
import { useNavigate } from "react-router";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import { Send as SendIcon, ShieldCheck, Users } from "lucide-react";
import { allPages, estimateAudience, listWorkflows, sendNotification, type Audience } from "../api";
import { t } from "../i18n";
import { useWorkspace } from "../workspace";
import { btn, GlassCard, input } from "../ui/Card";
import { PageHeader } from "../ui/PageHeader";
import { toast } from "../ui/toast";

function parseIds(s: string) {
  return [...new Set(s.split(/[\s,]+/).map((x) => x.trim()).filter(Boolean))];
}

function Segment<T extends string>({ value, options, onChange }: { value: T; options: [T, string][]; onChange: (v: T) => void }) {
  return (
    <div className="mb-4 inline-flex h-9 items-center gap-0.5 rounded-lg border border-ink/10 bg-mist/70 p-0.5 text-[13px] font-semibold">
      {options.map(([v, label]) => (
        <button key={v} type="button" onClick={() => onChange(v)} className={`h-full rounded-md px-3 ${value === v ? "bg-white text-ink shadow-[0_1px_2px_rgb(8_46_39/0.12)]" : "text-ink/60 hover:text-ink"}`}>
          {label}
        </button>
      ))}
    </div>
  );
}

export default function Send() {
  const { env } = useWorkspace();
  const navigate = useNavigate();
  const queries = useQueryClient();
  const [who, setWho] = useState<"list" | "all">("list");
  const [ids, setIds] = useState("");
  const [mode, setMode] = useState<"write" | "workflow">("write");
  const [content, setContent] = useState({ title: "", body: "", imageUrl: "" });
  const [workflow, setWorkflow] = useState("");
  const [payload, setPayload] = useState("{}");
  const [inbox, setInbox] = useState(false);
  const [lane, setLane] = useState("LANE_BULK");
  const [reach, setReach] = useState<{ subscribers?: string; devices?: string; more?: boolean } | null>(null);
  const [busy, setBusy] = useState(false);
  const workflows = useQuery({ queryKey: ["workflows", env?.id], queryFn: () => allPages((tok) => listWorkflows(env!.id, tok)), enabled: !!env && mode === "workflow" });
  if (!env) return null;
  const prod = env.kind === "production";
  const audience = (): Audience | null => {
    if (who === "all") return { all: true };
    const list = parseIds(ids);
    return list.length ? { subscribers: { externalIds: list } } : null;
  };
  const fail = (err: unknown) => toast.error(err instanceof Error ? err.message : String(err));

  async function check() {
    const a = audience();
    if (!a) return;
    try {
      setReach(await estimateAudience(env!.id, a));
    } catch (err) {
      fail(err);
    }
  }
  async function send() {
    const a = audience();
    if (!a) return;
    let body: Parameters<typeof sendNotification>[1];
    if (mode === "workflow") {
      let p: unknown;
      try {
        p = JSON.parse(payload || "{}");
      } catch {
        return toast.error(t("tpl.badJson"));
      }
      body = { audience: a, workflow, payload: p };
    } else {
      const c = Object.fromEntries(Object.entries(content).filter(([, v]) => v));
      body = { audience: a, content: c, lane: who === "all" ? "LANE_BULK" : lane, inbox };
    }
    setBusy(true);
    try {
      const n = await sendNotification(env!.id, body);
      await queries.invalidateQueries({ queryKey: ["notifications", env!.id] });
      toast.success(n.status === "NOTIFICATION_STATUS_PENDING_APPROVAL" ? t("send.pending") : t("send.sent"));
      navigate("/notifications");
    } catch (err) {
      fail(err);
    } finally {
      setBusy(false);
    }
  }

  const ready = !!audience() && (mode === "workflow" ? !!workflow : !!(content.title || content.body));
  return (
    <div>
      <PageHeader icon={SendIcon} title={t("send.title")} subtitle={t("send.intro")} />
      <div className="grid items-start gap-4 xl:grid-cols-[1fr_360px]">
        <div className="space-y-4">
          <GlassCard>
            <h2 className="mb-3 text-sm font-semibold uppercase tracking-wider text-pine">{t("send.who")}</h2>
            <Segment value={who} onChange={(v) => { setWho(v); setReach(null); }} options={[["list", t("send.list")], ["all", t("send.everyone")]]} />
            {who === "list" && (
              <label className="block text-sm font-semibold">
                {t("send.ids")}
                <textarea className={`${input} font-mono`} rows={4} value={ids} onChange={(e) => { setIds(e.target.value); setReach(null); }} />
              </label>
            )}
          </GlassCard>
          <GlassCard>
            <h2 className="mb-3 text-sm font-semibold uppercase tracking-wider text-pine">{t("send.what")}</h2>
            <Segment value={mode} onChange={setMode} options={[["write", t("send.write")], ["workflow", t("send.workflow")]]} />
            {mode === "write" ? (
              <div className="space-y-3">
                <label className="block text-sm font-semibold">
                  {t("tpl.fieldTitle")}
                  <input className={input} value={content.title} onChange={(e) => setContent({ ...content, title: e.target.value })} />
                </label>
                <label className="block text-sm font-semibold">
                  {t("tpl.fieldBody")}
                  <textarea className={input} rows={3} value={content.body} onChange={(e) => setContent({ ...content, body: e.target.value })} />
                </label>
                <div className="grid gap-3 sm:grid-cols-[1fr_180px]">
                  <label className="block text-sm font-semibold">
                    {t("tpl.fieldImage")}
                    <input className={input} value={content.imageUrl} onChange={(e) => setContent({ ...content, imageUrl: e.target.value })} />
                  </label>
                  <label className="block text-sm font-semibold">
                    {t("send.lane")}
                    <select className={input} value={who === "all" ? "LANE_BULK" : lane} disabled={who === "all"} onChange={(e) => setLane(e.target.value)}>
                      <option value="LANE_BULK">Bulk</option>
                      <option value="LANE_TRANSACTIONAL">Transactional</option>
                    </select>
                  </label>
                </div>
                <label className="flex items-center gap-2 text-sm font-medium">
                  <input type="checkbox" checked={inbox} onChange={(e) => setInbox(e.target.checked)} /> {t("send.inbox")}
                </label>
              </div>
            ) : (
              <div className="space-y-3">
                <label className="block text-sm font-semibold">
                  {t("wf.template")}
                  <select className={input} value={workflow} onChange={(e) => setWorkflow(e.target.value)}>
                    <option value="">—</option>
                    {workflows.data?.items.map((w) => (
                      <option key={w.key} value={w.key}>
                        {w.key} ({w.category})
                      </option>
                    ))}
                  </select>
                </label>
                <label className="block text-sm font-semibold">
                  {t("send.payload")}
                  <textarea className={`${input} font-mono text-xs`} rows={4} value={payload} onChange={(e) => setPayload(e.target.value)} />
                </label>
              </div>
            )}
          </GlassCard>
        </div>
        <div className="space-y-4 xl:sticky xl:top-24">
          <GlassCard active>
            <h2 className="mb-3 flex items-center gap-2 text-sm font-semibold uppercase tracking-wider text-pine">
              <Users className="h-4 w-4" /> {t("send.reach")}
            </h2>
            {reach ? (
              <div className="grid grid-cols-2 gap-3">
                <div className="rounded-lg border border-pine/10 bg-white/70 p-3">
                  <p className="text-2xl font-semibold tabular-nums text-ink">
                    {Number(reach.subscribers ?? 0).toLocaleString()}
                    {reach.more && "+"}
                  </p>
                  <p className="text-xs text-ink/60">{t("send.subscribers")}</p>
                </div>
                {who === "list" && (
                  <div className="rounded-lg border border-pine/10 bg-white/70 p-3">
                    <p className="text-2xl font-semibold tabular-nums text-ink">{Number(reach.devices ?? 0).toLocaleString()}</p>
                    <p className="text-xs text-ink/60">{t("send.devicesN")}</p>
                  </div>
                )}
              </div>
            ) : (
              <button onClick={check} disabled={!audience()} className={btn.secondary}>
                {t("send.check")}
              </button>
            )}
            {prod && (
              <p className="mt-4 flex items-start gap-2 rounded-lg border border-ember/25 bg-ember/[0.06] p-3 text-xs font-medium text-ink">
                <ShieldCheck className="h-4 w-4 shrink-0 text-ember" /> {t("send.prodNote")}
              </p>
            )}
            <div className="mt-4 border-t border-pine/10 pt-4">
              <button onClick={send} disabled={!ready || busy} className={`${btn.primary} w-full justify-center`}>
                <SendIcon className="h-4 w-4" /> {busy ? t("setup.sending") : prod ? t("send.goProd") : t("send.go")}
              </button>
            </div>
          </GlassCard>
        </div>
      </div>
    </div>
  );
}
