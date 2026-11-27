import { useState } from "react";
import { Link } from "react-router";
import { useQuery } from "@tanstack/react-query";
import { Activity, AlertTriangle, Bell, CheckCircle2, Circle, Code2, Home, LayoutGrid, Settings, ShieldCheck, Smartphone, Users, Webhook, type LucideIcon } from "lucide-react";
import { getOverview, type Me, type Overview as Data } from "../api";
import { t } from "../i18n";
import { useWorkspace } from "../workspace";
import { GlassCard } from "../ui/Card";
import { PageHeader } from "../ui/PageHeader";
import { Skeleton } from "../ui/Skeleton";

// Delivery outcome colors: validated (dataviz) as a set on white; amber is below 3:1, so
// the chart always carries a legend, a tooltip and the numbers beside it.
const C = { sent: "#14a37f", invalid: "#e8a317", failed: "#d6336c" };
const num = (v?: string) => Number(v ?? 0);
const fmt = (n: number) => n.toLocaleString();

export default function Overview(_: { me: Me }) {
  const { env } = useWorkspace();
  const [range, setRange] = useState<"24h" | "7d">("24h");
  const o = useQuery({ queryKey: ["overview", env?.id, range], queryFn: () => getOverview(env!.id, range), enabled: !!env, refetchInterval: 30_000 });
  if (!env) return null;
  return (
    <div>
      <PageHeader icon={Home} title={t("ov.title")} subtitle={t("ov.intro")}>
        <span className="flex items-center gap-1.5 text-xs font-medium text-ink/60">
          <span className="relative flex h-2 w-2">
            <span className="absolute inline-flex h-full w-full animate-ping rounded-full bg-emerald-400 opacity-60" />
            <span className="relative inline-flex h-2 w-2 rounded-full bg-emerald-500" />
          </span>
          {t("ov.live")}
        </span>
        <div className="inline-flex h-9 items-center gap-0.5 rounded-lg border border-ink/10 bg-mist/70 p-0.5 text-[13px] font-semibold">
          {(["24h", "7d"] as const).map((r) => (
            <button key={r} onClick={() => setRange(r)} className={`h-full rounded-md px-3 ${range === r ? "bg-white text-ink shadow-[0_1px_2px_rgb(8_46_39/0.12)]" : "text-ink/60 hover:text-ink"}`}>
              {r === "24h" ? t("ov.24h") : t("ov.7d")}
            </button>
          ))}
        </div>
      </PageHeader>
      {o.isPending || !o.data ? <Loading /> : <Body d={o.data} range={range} />}
    </div>
  );
}

function Loading() {
  return (
    <div className="space-y-4">
      <div className="grid grid-cols-2 gap-4 xl:grid-cols-4">
        {[0, 1, 2, 3].map((i) => (
          <GlassCard key={i}>
            <Skeleton className="h-3 w-20" />
            <Skeleton className="mt-3 h-8 w-28" />
          </GlassCard>
        ))}
      </div>
      <div className="grid gap-4 xl:grid-cols-[1fr_360px]">
        <GlassCard>
          <Skeleton className="h-64 w-full" />
        </GlassCard>
        <GlassCard>
          <Skeleton className="h-64 w-full" />
        </GlassCard>
      </div>
    </div>
  );
}

function Body({ d, range }: { d: Data; range: "24h" | "7d" }) {
  const series = d.series ?? [];
  const tot = series.reduce((a, p) => ({ sent: a.sent + num(p.sent), invalid: a.invalid + num(p.invalid), failed: a.failed + num(p.failed) }), { sent: 0, invalid: 0, failed: 0 });
  const all = tot.sent + tot.invalid + tot.failed;
  const rate = all ? (tot.sent / all) * 100 : 0;
  return (
    <div className="space-y-4">
      <div className="grid grid-cols-2 gap-4 xl:grid-cols-4">
        <Kpi label={t("ov.delivered")} value={fmt(tot.sent)} dot={C.sent} />
        <Kpi label={t("ov.rate")} value={all ? `${rate.toFixed(1)}%` : "—"} hint={all ? `${fmt(all)} ${t("ov.attempts")}` : t("ov.noData")} />
        <Kpi label={t("ov.invalid")} value={fmt(tot.invalid)} dot={C.invalid} />
        <Kpi label={t("ov.failed")} value={fmt(tot.failed)} dot={C.failed} />
      </div>
      <div className="grid items-start gap-4 xl:grid-cols-[1fr_360px]">
        <GlassCard>
          <div className="mb-4 flex flex-wrap items-center justify-between gap-2">
            <h2 className="text-sm font-semibold text-ink">{t("ov.deliveries")}</h2>
            <div className="flex gap-3 text-xs font-medium text-ink/70">
              {(["sent", "invalid", "failed"] as const).map((k) => (
                <span key={k} className="flex items-center gap-1.5">
                  <span className="h-2.5 w-2.5 rounded-sm" style={{ background: C[k] }} />
                  {t(`ov.${k === "sent" ? "delivered" : k}`)}
                </span>
              ))}
            </div>
          </div>
          <Chart series={series} range={range} />
        </GlassCard>
        <Readiness r={d.readiness ?? {}} />
      </div>
      <div className="grid items-start gap-4 xl:grid-cols-[1fr_360px]">
        <Problems list={d.problems ?? []} />
        <Health h={d.health ?? {}} />
      </div>
    </div>
  );
}

function Kpi({ label, value, hint, dot }: { label: string; value: string; hint?: string; dot?: string }) {
  return (
    <GlassCard>
      <p className="flex items-center gap-1.5 text-xs font-semibold uppercase tracking-wider text-ink/60">
        {dot && <span className="h-2 w-2 rounded-full" style={{ background: dot }} />}
        {label}
      </p>
      <p className="mt-2 text-3xl font-semibold tabular-nums tracking-tight text-ink">{value}</p>
      {hint && <p className="mt-0.5 text-xs text-ink/60">{hint}</p>}
    </GlassCard>
  );
}

// Stacked bars, one per hour (24h) or day (7d), with a hover tooltip.
function Chart({ series, range }: { series: NonNullable<Data["series"]>; range: "24h" | "7d" }) {
  const [hover, setHover] = useState<number | null>(null);
  const W = 720, H = 220, pad = { l: 40, b: 24, t: 8 };
  const max = Math.max(1, ...series.map((p) => num(p.sent) + num(p.invalid) + num(p.failed)));
  const nice = (() => {
    const m = Math.pow(10, Math.floor(Math.log10(max)));
    return Math.ceil(max / m) * m;
  })();
  const bw = (W - pad.l) / Math.max(1, series.length);
  const y = (v: number) => ((H - pad.b - pad.t) * v) / nice;
  const label = (iso: string) => {
    const dt = new Date(iso);
    return range === "24h" ? dt.toLocaleTimeString([], { hour: "2-digit" }) : dt.toLocaleDateString([], { weekday: "short" });
  };
  const p = hover !== null ? series[hover] : null;
  return (
    <div className="relative">
      <svg viewBox={`0 0 ${W} ${H}`} className="h-56 w-full" role="img" aria-label={t("ov.deliveries")} onMouseLeave={() => setHover(null)}>
        {[0, 0.5, 1].map((f) => (
          <g key={f}>
            <line x1={pad.l} x2={W} y1={H - pad.b - y(nice * f)} y2={H - pad.b - y(nice * f)} stroke="#082e27" strokeOpacity={f === 0 ? 0.15 : 0.06} />
            <text x={pad.l - 6} y={H - pad.b - y(nice * f) + 3} textAnchor="end" fontSize="10" fill="#082e27" fillOpacity="0.55">
              {fmt(nice * f)}
            </text>
          </g>
        ))}
        {series.map((s, i) => {
          const x = pad.l + i * bw + bw * 0.18;
          const w = bw * 0.64;
          let base = H - pad.b;
          const seg = (["sent", "invalid", "failed"] as const).map((k) => {
            const h = y(num(s[k]));
            const r = { k, y: base - h, h };
            base -= h + (h > 0 ? 1 : 0);
            return r;
          });
          return (
            <g key={s.at} onMouseEnter={() => setHover(i)}>
              <rect x={pad.l + i * bw} y={pad.t} width={bw} height={H - pad.b - pad.t} fill={hover === i ? "#0f5a4b" : "transparent"} fillOpacity="0.05" />
              {seg.map((g) => g.h > 0 && <rect key={g.k} x={x} y={g.y} width={w} height={g.h} rx={Math.min(3, w / 2)} fill={C[g.k]} />)}
              {(series.length <= 8 || i % 4 === 0) && (
                <text x={x + w / 2} y={H - 8} textAnchor="middle" fontSize="10" fill="#082e27" fillOpacity="0.55">
                  {label(s.at)}
                </text>
              )}
            </g>
          );
        })}
      </svg>
      {p && hover !== null && (
        <div className="pointer-events-none absolute top-2 z-10 min-w-36 rounded-lg border border-ink/10 bg-white/95 p-2.5 text-xs shadow-lg" style={{ left: `${Math.min(80, ((hover + 0.5) / series.length) * 100)}%` }}>
          <p className="mb-1 font-semibold text-ink">{new Date(p.at).toLocaleString([], range === "24h" ? { hour: "2-digit", minute: "2-digit", day: "numeric", month: "short" } : { weekday: "short", day: "numeric", month: "short" })}</p>
          {(["sent", "invalid", "failed"] as const).map((k) => (
            <p key={k} className="flex items-center justify-between gap-4 text-ink/80">
              <span className="flex items-center gap-1.5">
                <span className="h-2 w-2 rounded-sm" style={{ background: C[k] }} /> {t(`ov.${k === "sent" ? "delivered" : k}`)}
              </span>
              <span className="font-semibold tabular-nums text-ink">{fmt(num(p[k]))}</span>
            </p>
          ))}
        </div>
      )}
    </div>
  );
}

function Readiness({ r }: { r: NonNullable<Data["readiness"]> }) {
  const steps: { done: boolean; label: string; hint: string; to?: string; icon: LucideIcon }[] = [
    { done: num(r.credentials) > 0, label: t("ov.rCred"), hint: `${num(r.credentials)} ${t("ov.connected")}`, to: "/setup", icon: Settings },
    { done: num(r.keys) > 0, label: t("ov.rKey"), hint: `${num(r.keys)} ${t("ov.active")}`, to: "/keys", icon: Code2 },
    { done: num(r.subscribers) > 0, label: t("ov.rSub"), hint: fmt(num(r.subscribers)), to: "/subscribers", icon: Users },
    { done: num(r.devices) > 0, label: t("ov.rDev"), hint: fmt(num(r.devices)), icon: Smartphone },
    { done: num(r.templateVersions) > 0, label: t("ov.rTpl"), hint: `${num(r.workflows)} ${t("ov.workflows")}`, to: "/templates", icon: LayoutGrid },
    { done: num(r.webhooks) > 0, label: t("ov.rHook"), hint: t("ov.optional"), to: "/webhooks", icon: Webhook },
  ];
  const done = steps.filter((s) => s.done).length;
  const pct = done / steps.length;
  return (
    <GlassCard active={done === steps.length}>
      <div className="mb-4 flex items-center gap-4">
        <svg viewBox="0 0 36 36" className="h-14 w-14 -rotate-90" aria-hidden="true">
          <circle cx="18" cy="18" r="15.5" fill="none" stroke="#0f5a4b" strokeOpacity="0.1" strokeWidth="3" />
          <circle cx="18" cy="18" r="15.5" fill="none" stroke="#14a37f" strokeWidth="3" strokeLinecap="round" strokeDasharray={`${pct * 97.4} 97.4`} className="transition-[stroke-dasharray] duration-700" />
        </svg>
        <div>
          <h2 className="text-sm font-semibold text-ink">{t("ov.readiness")}</h2>
          <p className="text-xs text-ink/60">
            {done}/{steps.length} {t("ov.steps")}
          </p>
        </div>
      </div>
      <ul className="space-y-1">
        {steps.map((s) => {
          const row = (
            <span className="flex items-center gap-3 rounded-lg px-2 py-2 transition hover:bg-white/70">
              {s.done ? <CheckCircle2 className="h-4 w-4 shrink-0 text-emerald-600" /> : <Circle className="h-4 w-4 shrink-0 text-ink/30" />}
              <span className={`flex-1 text-sm ${s.done ? "text-ink/70" : "font-semibold text-ink"}`}>{s.label}</span>
              <span className="text-xs tabular-nums text-ink/60">{s.hint}</span>
            </span>
          );
          return <li key={s.label}>{s.to ? <Link to={s.to}>{row}</Link> : row}</li>;
        })}
      </ul>
    </GlassCard>
  );
}

function Problems({ list }: { list: NonNullable<Data["problems"]> }) {
  return (
    <GlassCard className="!p-0">
      <h2 className="flex items-center gap-2 px-5 pb-2 pt-5 text-sm font-semibold text-ink">
        <AlertTriangle className="h-4 w-4 text-ember" /> {t("ov.problems")}
      </h2>
      {list.length ? (
        <table className="w-full text-sm">
          <thead>
            <tr className="text-left text-xs uppercase tracking-wider text-ink/50">
              <th className="px-5 py-2 font-semibold">{t("ov.provider")}</th>
              <th className="px-5 py-2 font-semibold">{t("ov.reason")}</th>
              <th className="px-5 py-2 text-right font-semibold">{t("ov.count")}</th>
            </tr>
          </thead>
          <tbody>
            {list.map((p, i) => (
              <tr key={i} className="border-t border-pine/10">
                <td className="px-5 py-2.5 font-semibold capitalize text-ink">{p.provider}</td>
                <td className="px-5 py-2.5 text-ink/80">{p.status === "invalid" ? t("ov.reasonInvalid") : (p.errorClass || "failed").replace(/_/g, " ")}</td>
                <td className="px-5 py-2.5 text-right font-semibold tabular-nums text-ink">{fmt(num(p.count))}</td>
              </tr>
            ))}
          </tbody>
        </table>
      ) : (
        <p className="flex items-center gap-2 px-5 pb-5 text-sm text-ink/70">
          <ShieldCheck className="h-4 w-4 text-emerald-600" /> {t("ov.noProblems")}
        </p>
      )}
    </GlassCard>
  );
}

function Health({ h }: { h: NonNullable<Data["health"]> }) {
  const rows: { icon: LucideIcon; label: string; value: number; bad: boolean; to: string }[] = [
    { icon: Bell, label: t("ov.hPending"), value: num(h.pendingApprovals), bad: num(h.pendingApprovals) > 0, to: "/notifications" },
    { icon: Activity, label: t("ov.hSends"), value: num(h.notifications24h), bad: false, to: "/notifications" },
    { icon: AlertTriangle, label: t("ov.hFailed"), value: num(h.failedNotifications24h), bad: num(h.failedNotifications24h) > 0, to: "/notifications" },
    { icon: Webhook, label: t("ov.hHooks"), value: num(h.failingWebhooks), bad: num(h.failingWebhooks) > 0, to: "/webhooks" },
  ];
  const ok = rows.every((r) => !r.bad);
  return (
    <GlassCard>
      <div className="mb-3 flex items-center justify-between">
        <h2 className="text-sm font-semibold text-ink">{t("ov.monitor")}</h2>
        <span className={`inline-flex items-center gap-1.5 rounded-full border px-2 py-0.5 text-[11px] font-semibold ${ok ? "border-emerald-500/25 bg-emerald-500/10 text-emerald-700" : "border-amber-500/30 bg-amber-500/10 text-amber-700"}`}>
          {ok ? <CheckCircle2 className="h-3 w-3" /> : <AlertTriangle className="h-3 w-3" />} {ok ? t("ov.allGood") : t("ov.attention")}
        </span>
      </div>
      <ul className="space-y-1">
        {rows.map((r) => (
          <li key={r.label}>
            <Link to={r.to} className="flex items-center gap-3 rounded-lg px-2 py-2 transition hover:bg-white/70">
              <r.icon className={`h-4 w-4 ${r.bad ? "text-amber-600" : "text-ink/50"}`} />
              <span className="flex-1 text-sm text-ink/80">{r.label}</span>
              <span className={`text-sm font-semibold tabular-nums ${r.bad ? "text-amber-700" : "text-ink"}`}>{fmt(r.value)}</span>
            </Link>
          </li>
        ))}
      </ul>
    </GlassCard>
  );
}
