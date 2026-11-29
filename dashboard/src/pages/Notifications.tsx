import { useState } from "react";
import { useInfiniteQuery, useQuery, useQueryClient } from "@tanstack/react-query";
import { Bell, Check, X } from "lucide-react";
import { decideApproval, getNotification, listApprovals, listNotifications, type NotificationSummary, type Pending } from "../api";
import { t } from "../i18n";
import { useWorkspace } from "../workspace";
import { btn, GlassCard } from "../ui/Card";
import { Modal } from "../ui/Modal";
import { PageHeader } from "../ui/PageHeader";
import { CardSkeleton, RowSkeleton, Skeleton } from "../ui/Skeleton";
import { toast } from "../ui/toast";

const statusStyle: Record<string, [string, string]> = {
  ACCEPTED: ["Accepted", "border-sky-500/20 bg-sky-500/5 text-sky-700"],
  PLANNING: ["Planning", "border-sky-500/20 bg-sky-500/5 text-sky-700"],
  PLANNED: ["Sending", "border-pine/20 bg-pine/5 text-pine"],
  FAILED: ["Failed", "border-ember/30 bg-ember/10 text-ember"],
  CANCELLED: ["Cancelled", "border-ink/10 bg-white text-ink/60"],
  PENDING_APPROVAL: ["Waiting approval", "border-amber-500/30 bg-amber-500/10 text-amber-700"],
  REJECTED: ["Rejected", "border-ember/30 bg-ember/10 text-ember"],
  EXPIRED: ["Expired", "border-ink/10 bg-white text-ink/60"],
};

function Status({ s }: { s: string }) {
  const [label, cls] = statusStyle[s.replace("NOTIFICATION_STATUS_", "")] ?? [s, "border-ink/10 bg-white text-ink/60"];
  return <span className={`inline-flex shrink-0 rounded-full border px-2 py-0.5 text-[11px] font-semibold ${cls}`}>{label}</span>;
}

export default function Notifications() {
  const { env } = useWorkspace();
  const [tab, setTab] = useState<"all" | "pending">("all");
  const pending = useQuery({ queryKey: ["approvals", env?.id], queryFn: () => listApprovals(env!.id), enabled: !!env });
  if (!env) return null;
  const n = pending.data?.length ?? 0;
  return (
    <div>
      <PageHeader icon={Bell} title={t("ntf.title")} subtitle={t("ntf.intro")}>
        <div className="inline-flex h-9 items-center gap-0.5 rounded-lg border border-ink/10 bg-mist/70 p-0.5 text-[13px] font-semibold">
          {(["all", "pending"] as const).map((x) => (
            <button key={x} onClick={() => setTab(x)} className={`flex h-full items-center gap-1.5 rounded-md px-3 ${tab === x ? "bg-white text-ink shadow-[0_1px_2px_rgb(8_46_39/0.12)]" : "text-ink/60 hover:text-ink"}`}>
              {x === "all" ? t("ntf.tabAll") : t("ntf.tabPending")}
              {x === "pending" && n > 0 && <span className="rounded-full bg-amber-500 px-1.5 text-[10px] font-semibold text-white">{n}</span>}
            </button>
          ))}
        </div>
      </PageHeader>
      {tab === "all" ? <All env={env.id} /> : <Approvals env={env.id} list={pending.data} loading={pending.isPending} />}
    </div>
  );
}

// The list columns: status, what was sent, outcome counts, time. One template for the
// header and every row, so the columns line up.
const cols = "grid grid-cols-[88px_minmax(0,1fr)_auto] items-center gap-4 md:grid-cols-[88px_minmax(0,1fr)_repeat(4,52px)_116px] md:gap-3";

function Count({ v, cls, label }: { v?: string; cls: string; label: string }) {
  const n = Number(v ?? 0);
  return (
    <span title={label} className={`text-right text-sm tabular-nums ${n ? `font-semibold ${cls}` : "text-ink/30"}`}>
      {n.toLocaleString()}
    </span>
  );
}

function All({ env }: { env: string }) {
  const [open, setOpen] = useState<NotificationSummary | null>(null);
  const list = useInfiniteQuery({
    queryKey: ["notifications", env],
    queryFn: ({ pageParam }) => listNotifications(env, pageParam),
    initialPageParam: undefined as string | undefined,
    getNextPageParam: (p) => p.next || undefined,
    // Counts move while recent sends deliver; refresh only then, and only the first page
    // (a refetch reloads every loaded page).
    refetchInterval: (q) => {
      const pages = q.state.data?.pages;
      const first = pages?.[0]?.items[0];
      return pages?.length === 1 && first && Date.now() - new Date(first.createdAt).getTime() < 15 * 60_000 ? 5000 : false;
    },
  });
  const items = list.data?.pages.flatMap((p) => p.items) ?? [];
  return (
    <>
      <GlassCard className="!p-0">
        {items.length > 0 && (
          <div className={`${cols} border-b border-pine/10 px-5 py-2.5 text-[11px] font-semibold uppercase tracking-wide text-ink/50`}>
            <span>{t("ntf.colStatus")}</span>
            <span>{t("ntf.colNotification")}</span>
            <span className="hidden text-right md:block">{t("ntf.colSent")}</span>
            <span className="hidden text-right md:block" title={t("ntf.failedHint")}>{t("ntf.colFailed")}</span>
            <span className="hidden text-right md:block">{t("ntf.colSkipped")}</span>
            <span className="hidden text-right md:block">{t("ntf.colOpened")}</span>
            <span className="text-right">{t("ntf.colTime")}</span>
          </div>
        )}
        {list.isPending ? (
          [0, 1, 2, 3].map((i) => <RowSkeleton key={i} />)
        ) : items.length ? (
          items.map((x) => {
            const d = x.deliveries;
            const failed = String(Number(d?.failed ?? 0) + Number(d?.invalid ?? 0));
            return (
              <button key={x.id} onClick={() => setOpen(x)} className={`${cols} w-full border-b border-pine/10 px-5 py-3.5 text-left transition last:border-0 hover:bg-white/60`}>
                <Status s={x.status} />
                <div className="min-w-0">
                  <p className="truncate text-sm font-semibold text-ink">{x.title || "—"}</p>
                  <p className="truncate text-xs text-ink/60">
                    {x.audienceAll ? t("ntf.everyone") : `${x.audienceCount ?? 0} ${t("ntf.recipients")}`} · {x.lane === "LANE_TRANSACTIONAL" ? "Transactional" : "Bulk"}
                    <span className="md:hidden">
                      {" "}· {t("ntf.colSent")} {Number(d?.sent ?? 0)} · {t("ntf.colFailed")} {failed} · {t("ntf.colSkipped")} {Number(d?.skipped ?? 0)} · {t("ntf.colOpened")} {Number(d?.opened ?? 0)}
                    </span>
                  </p>
                </div>
                <span className="hidden md:contents">
                  <Count v={d?.sent} cls="text-pine" label={t("ntf.colSent")} />
                  <Count v={failed} cls="text-ember" label={t("ntf.failedHint")} />
                  <Count v={d?.skipped} cls="text-ink/70" label={t("ntf.colSkipped")} />
                  <Count v={d?.opened} cls="text-teal-700" label={t("ntf.colOpened")} />
                </span>
                <span title={new Date(x.createdAt).toLocaleString()} className="text-right text-xs tabular-nums text-ink/60">
                  {new Date(x.createdAt).toLocaleString(undefined, { dateStyle: "short", timeStyle: "short" })}
                </span>
              </button>
            );
          })
        ) : (
          <p className="p-5 text-sm text-ink/80">{t("ntf.none")}</p>
        )}
      </GlassCard>
      {list.hasNextPage && (
        <div className="mt-6 flex justify-center">
          <button onClick={() => list.fetchNextPage()} disabled={list.isFetchingNextPage} className={btn.secondary}>
            {t("sub.more")}
          </button>
        </div>
      )}
      <Modal open={!!open} onClose={() => setOpen(null)} title={open?.title || t("ntf.details")} description={open ? new Date(open.createdAt).toLocaleString() : ""}>
        {open && <Detail env={env} n={open} />}
      </Modal>
    </>
  );
}

function Detail({ env, n }: { env: string; n: NotificationSummary }) {
  // Counts are polled every 2 s while a send may still be delivering (spec section 5).
  const d = useQuery({
    queryKey: ["notification", env, n.id],
    queryFn: () => getNotification(env, n.id),
    refetchInterval: (q) => {
      const s = (q.state.data?.status ?? n.status).replace("NOTIFICATION_STATUS_", "");
      const recent = Date.now() - new Date(n.createdAt).getTime() < 15 * 60_000;
      return recent && !["FAILED", "CANCELLED", "REJECTED", "EXPIRED", "PENDING_APPROVAL"].includes(s) ? 2000 : false;
    },
  });
  const counts: [string, string | undefined, string][] = [
    ["Sent", d.data?.deliveries?.sent, "text-pine"],
    ["Invalid", d.data?.deliveries?.invalid, "text-amber-700"],
    ["Failed", d.data?.deliveries?.failed, "text-ember"],
    ["Skipped", d.data?.deliveries?.skipped, "text-ink/70"],
    ["Held", d.data?.deliveries?.held, "text-sky-700"],
    ["Opened", d.data?.deliveries?.opened, "text-teal-700"],
  ];
  return (
    <div className="mt-4 space-y-4">
      <div className="flex items-center gap-2">
        <Status s={d.data?.status ?? n.status} />
        <code className="truncate text-xs text-ink/60">{n.id}</code>
      </div>
      <div className="grid grid-cols-3 gap-2 sm:grid-cols-6">
        {counts.map(([label, v, cls]) => (
          <div key={label} className="rounded-lg border border-pine/10 bg-white/70 p-2.5 text-center">
            {d.isPending ? <Skeleton className="mx-auto h-6 w-8" /> : <p className={`text-xl font-semibold tabular-nums ${cls}`}>{Number(v ?? 0).toLocaleString()}</p>}
            <p className="text-[11px] text-ink/60">{label}</p>
          </div>
        ))}
      </div>
    </div>
  );
}

function Approvals({ env, list, loading }: { env: string; list?: Pending[]; loading: boolean }) {
  const queries = useQueryClient();
  const [busy, setBusy] = useState("");
  async function decide(id: string, approve: boolean) {
    setBusy(id);
    try {
      await decideApproval(env, id, approve);
      toast.success(approve ? t("ntf.approved") : t("ntf.rejected"));
      await queries.invalidateQueries({ queryKey: ["approvals", env] });
      await queries.invalidateQueries({ queryKey: ["notifications", env] });
    } catch (err) {
      toast.error(err instanceof Error ? err.message : String(err));
    } finally {
      setBusy("");
    }
  }
  if (loading) return <div className="grid gap-4 lg:grid-cols-2">{[0, 1].map((i) => <CardSkeleton key={i} />)}</div>;
  if (!list?.length) return <GlassCard><p className="text-sm text-ink/80">{t("ntf.noPending")}</p></GlassCard>;
  return (
    <div className="grid grid-cols-1 gap-4 lg:grid-cols-2 2xl:grid-cols-3">
      {list.map((p) => {
        const id = p.notification.id;
        const ids = p.audience?.subscribers ?? [];
        return (
          <GlassCard key={id} active>
            <div className="flex items-start justify-between gap-2">
              <Status s={p.notification.status} />
              <span className="text-xs text-ink/60">{new Date(p.notification.createdAt).toLocaleString()}</span>
            </div>
            <div className="mb-4 mt-3 rounded-lg border border-pine/10 bg-white/70 p-3">
              <p className="text-sm font-semibold text-ink">{p.content?.title || "—"}</p>
              <p className="whitespace-pre-line text-sm text-ink/80">{p.content?.body}</p>
            </div>
            <p className="mb-4 text-xs text-ink/70">
              {p.audience?.all ? t("ntf.everyone") : `${ids.length} ${t("ntf.recipients")}: ${ids.slice(0, 5).join(", ")}${ids.length > 5 ? "…" : ""}`}
              <span className="block">
                {t("ntf.requestedBy")} {p.requestedBy}
              </span>
              {p.content?.inbox && <span className="block font-semibold">{t("ntf.inbox")}</span>}
            </p>
            <div className="mt-auto flex gap-2 border-t border-pine/10 pt-4">
              <button onClick={() => decide(id, true)} disabled={busy === id} className={btn.primary}>
                <Check className="h-4 w-4" /> {t("ntf.approve")}
              </button>
              <button onClick={() => decide(id, false)} disabled={busy === id} className={`ml-auto ${btn.danger}`}>
                <X className="h-4 w-4" /> {t("ntf.reject")}
              </button>
            </div>
          </GlassCard>
        );
      })}
    </div>
  );
}
