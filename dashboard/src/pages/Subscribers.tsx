import { useEffect, useState } from "react";
import { useInfiniteQuery, useQuery } from "@tanstack/react-query";
import { Search, Smartphone, Users } from "lucide-react";
import { getPreferences, listDevices, listSubscribers, type Subscriber } from "../api";
import { t } from "../i18n";
import { useWorkspace } from "../workspace";
import { btn, GlassCard } from "../ui/Card";
import { Modal } from "../ui/Modal";
import { PageHeader } from "../ui/PageHeader";
import { ProviderLogo } from "../ui/ProviderLogo";
import { CardSkeleton, RowSkeleton } from "../ui/Skeleton";

const providerId = (p: string) => p.replace("PROVIDER_", "").toLowerCase();

export default function Subscribers() {
  const { env } = useWorkspace();
  const [text, setText] = useState("");
  const [prefix, setPrefix] = useState("");
  const [open, setOpen] = useState<Subscriber | null>(null);
  useEffect(() => {
    const id = setTimeout(() => setPrefix(text.trim()), 300);
    return () => clearTimeout(id);
  }, [text]);
  const list = useInfiniteQuery({
    queryKey: ["subscribers", env?.id, prefix],
    queryFn: ({ pageParam }) => listSubscribers(env!.id, prefix, pageParam),
    initialPageParam: undefined as string | undefined,
    getNextPageParam: (p) => p.next || undefined,
    enabled: !!env,
  });
  if (!env) return null;
  const items = list.data?.pages.flatMap((p) => p.items) ?? [];
  return (
    <div>
      <PageHeader icon={Users} title={t("sub.title")} subtitle={t("sub.intro")}>
        <label className="flex h-9 w-72 items-center gap-2 rounded-lg border border-ink/10 bg-white px-3 text-sm shadow-[0_1px_2px_rgb(8_46_39/0.05)] focus-within:ring-4 focus-within:ring-pine/10">
          <Search className="h-4 w-4 text-ink/50" />
          <input className="w-full bg-transparent outline-none placeholder:text-ink/50" placeholder={t("sub.search")} value={text} onChange={(e) => setText(e.target.value)} aria-label={t("sub.search")} />
        </label>
      </PageHeader>
      <div className="grid grid-cols-1 gap-4 md:grid-cols-2 xl:grid-cols-3 2xl:grid-cols-4">
        {list.isPending ? (
          [0, 1, 2, 3].map((i) => <CardSkeleton key={i} />)
        ) : items.length ? (
          items.map((s) => (
            <button key={s.id} onClick={() => setOpen(s)} className="text-left">
              <GlassCard className="h-full">
                <div className="flex items-center gap-3">
                  <span className="grid h-10 w-10 shrink-0 place-items-center rounded-full border border-pine/20 bg-gradient-to-b from-white to-mist text-sm font-semibold text-pine">
                    {s.externalId.slice(0, 1).toUpperCase()}
                  </span>
                  <div className="min-w-0">
                    <p className="truncate font-mono text-sm font-semibold text-ink">{s.externalId}</p>
                    <p className="truncate text-xs text-ink/60">{[s.locale, s.timezone].filter(Boolean).join(" · ") || "—"}</p>
                  </div>
                </div>
                <div className="mt-3 flex flex-wrap gap-1">
                  {Object.entries(s.attributes ?? {})
                    .slice(0, 3)
                    .map(([k, v]) => (
                      <span key={k} className="max-w-full truncate rounded-full border border-pine/15 bg-white/70 px-2 py-0.5 text-[11px] font-semibold text-pine">
                        {k}: {typeof v === "object" ? "…" : String(v)}
                      </span>
                    ))}
                </div>
              </GlassCard>
            </button>
          ))
        ) : (
          <GlassCard className="md:col-span-2 xl:col-span-3 2xl:col-span-4">
            <p className="text-sm text-ink/80">{prefix ? t("sub.noMatch") : t("sub.none")}</p>
          </GlassCard>
        )}
      </div>
      {list.hasNextPage && (
        <div className="mt-6 flex justify-center">
          <button onClick={() => list.fetchNextPage()} disabled={list.isFetchingNextPage} className={btn.secondary}>
            {t("sub.more")}
          </button>
        </div>
      )}
      <Modal open={!!open} onClose={() => setOpen(null)} title={open?.externalId ?? ""} description={t("sub.title")}>
        {open && <Detail env={env.id} s={open} />}
      </Modal>
    </div>
  );
}

function Detail({ env, s }: { env: string; s: Subscriber }) {
  const devices = useQuery({ queryKey: ["devices", env, s.externalId], queryFn: () => listDevices(env, s.externalId) });
  const prefs = useQuery({ queryKey: ["preferences", env, s.externalId], queryFn: () => getPreferences(env, s.externalId) });
  const hhmm = (m: number) => `${String(Math.floor(m / 60)).padStart(2, "0")}:${String(m % 60).padStart(2, "0")}`;
  const row = (k: string, v?: string) => (
    <div className="flex justify-between gap-4 py-1.5 text-sm">
      <span className="text-ink/60">{k}</span>
      <span className="truncate font-medium text-ink">{v || "—"}</span>
    </div>
  );
  return (
    <div className="mt-4 space-y-4">
      <div className="divide-y divide-pine/10 rounded-lg border border-pine/10 bg-white/70 px-3">
        {row(t("sub.locale"), s.locale)}
        {row(t("sub.timezone"), s.timezone)}
        {row(t("sub.since"), s.createdAt && new Date(s.createdAt).toLocaleDateString())}
      </div>
      <div>
        <h3 className="mb-1.5 text-xs font-semibold uppercase tracking-wider text-pine">{t("sub.attributes")}</h3>
        <pre className="max-h-40 overflow-auto rounded-lg border border-pine/10 bg-white/70 p-3 font-mono text-xs text-ink">{JSON.stringify(s.attributes ?? {}, null, 2)}</pre>
      </div>
      <div>
        <h3 className="mb-1.5 text-xs font-semibold uppercase tracking-wider text-pine">{t("sub.preferences")}</h3>
        <div data-testid="preferences" className="rounded-lg border border-pine/10 bg-white/70 px-3 py-2 text-sm">
          {prefs.isPending ? (
            <RowSkeleton />
          ) : (
            <>
              <p className="py-1">
                <span className="text-ink/60">{t("sub.quietHours")}: </span>
                <span className="font-medium">
                  {prefs.data?.quietHours
                    ? `${hhmm(prefs.data.quietHours.startMinute ?? 0)}–${hhmm(prefs.data.quietHours.endMinute ?? 0)} ${prefs.data.quietHours.timezone ?? s.timezone ?? ""}`
                    : t("sub.none_")}
                </span>
              </p>
              {prefs.data?.preferences?.length ? (
                <div className="flex flex-wrap gap-1 py-1">
                  {prefs.data.preferences.map((p) => (
                    <span key={`${p.category}/${p.channel}`} className={`rounded-full border px-2 py-0.5 text-[11px] font-semibold ${p.enabled ? "border-pine/20 text-pine" : "border-ember/30 text-ember line-through"}`}>
                      {p.category} · {(p.channel ?? "").replace("CHANNEL_", "").toLowerCase()}
                    </span>
                  ))}
                </div>
              ) : (
                <p className="py-1 text-ink/70">{t("sub.allEnabled")}</p>
              )}
            </>
          )}
        </div>
      </div>
      <div>
        <h3 className="mb-1.5 text-xs font-semibold uppercase tracking-wider text-pine">{t("sub.devices")}</h3>
        <div className="overflow-hidden rounded-lg border border-pine/10 bg-white/70">
          {devices.isPending ? (
            <RowSkeleton />
          ) : devices.data?.length ? (
            devices.data.map((d) => (
              <div key={d.id} className="flex items-center gap-3 border-b border-pine/10 px-3 py-2.5 last:border-0">
                <ProviderLogo id={providerId(d.provider)} className="h-5 w-5" />
                <div className="min-w-0 flex-1">
                  <p className="text-sm font-semibold capitalize text-ink">
                    {providerId(d.provider)} · {d.platform.replace("PLATFORM_", "").toLowerCase()}
                  </p>
                  <p className="truncate text-xs text-ink/60">{[d.manufacturer, d.appVersion && `v${d.appVersion}`].filter(Boolean).join(" · ") || "—"}</p>
                </div>
                <span className="text-xs text-ink/60">
                  {t("sub.lastSeen")} {d.lastSeenAt ? new Date(d.lastSeenAt).toLocaleDateString() : "—"}
                </span>
              </div>
            ))
          ) : (
            <p className="flex items-center gap-2 px-3 py-3 text-sm text-ink/70">
              <Smartphone className="h-4 w-4" /> {t("sub.noDevices")}
            </p>
          )}
        </div>
      </div>
    </div>
  );
}
