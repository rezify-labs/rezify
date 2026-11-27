import { useState, type FormEvent } from "react";
import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { ApiError, createKey, listKeys, revokeKey, type ApiKey } from "../api";
import { t, type Key } from "../i18n";
import { useWorkspace } from "../workspace";
import { Badge, btn, GlassCard, input } from "../ui/Card";
import { Modal } from "../ui/Modal";
import { CardSkeleton } from "../ui/Skeleton";
import { toast } from "../ui/toast";

const scopes = ["notifications:send", "subscribers:write", "subscribers:read", "templates:write", "analytics:read", "workflows:critical", "webhooks:write"];

export default function Keys() {
  const { env } = useWorkspace();
  const keys = useQuery({ queryKey: ["keys", env?.id], queryFn: () => listKeys(env!.id), enabled: !!env });
  const [creating, setCreating] = useState(false);
  if (!env) return null;
  if (keys.error instanceof ApiError && keys.error.status === 403) {
    return <p className="glass max-w-xl p-4 text-sm text-ink/90">{t("keys.adminOnly")}</p>;
  }
  return (
    <div>
      <div className="mb-6 flex flex-wrap items-start justify-between gap-4">
        <div>
          <h1 className="mb-1 text-2xl font-bold">{t("keys.title")}</h1>
          <p className="text-ink/90">{t("keys.intro")}</p>
        </div>
        <button onClick={() => setCreating(true)} className={btn.primary}>
          + {t("keys.new")}
        </button>
      </div>
      <div className="grid grid-cols-1 gap-4 lg:grid-cols-2 2xl:grid-cols-3">
        {keys.isPending ? (
          [0, 1, 2].map((i) => <CardSkeleton key={i} />)
        ) : keys.data?.length ? (
          keys.data.map((k) => <KeyCard key={k.id} env={env.id} k={k} />)
        ) : (
          <GlassCard className="lg:col-span-2 2xl:col-span-3">
            <p className="text-sm font-medium text-ink/90">{t("keys.none")}</p>
          </GlassCard>
        )}
      </div>
      <Modal open={creating} onClose={() => setCreating(false)} title={t("keys.new")} icon={<Badge text="KEY" tint="from-pine to-teal-500" small />}>
        {creating && <NewKey env={env.id} close={() => setCreating(false)} />}
      </Modal>
    </div>
  );
}

function KeyCard({ env, k }: { env: string; k: ApiKey }) {
  const queries = useQueryClient();
  const [sure, setSure] = useState(false);
  const revoke = useMutation({
    mutationFn: () => revokeKey(env, k.id),
    onSuccess: () => {
      toast.success(t("keys.revokedToast"));
      return queries.invalidateQueries({ queryKey: ["keys", env] });
    },
    onError: (err) => toast.error(err.message),
  });
  const expired = !!k.expiresAt && new Date(k.expiresAt) < new Date();
  const dead = !!k.revokedAt || expired;
  return (
    <GlassCard glow={k.live ? "from-ember to-orange-500" : "from-pine to-teal-500"} active={!dead} className={dead ? "opacity-60" : ""}>
      <div className="flex items-start gap-4">
        <Badge text={k.live ? "LIVE" : "TEST"} tint={k.live ? "from-ember to-orange-600" : "from-pine to-teal-500"} />
        <div className="min-w-0 flex-1">
          <div className="flex flex-wrap items-center justify-between gap-2">
            <h2 className="truncate text-base font-bold tracking-tight">{k.service}</h2>
            {k.revokedAt ? (
              <span className="rounded-full bg-ink/10 px-2.5 py-0.5 text-xs font-bold text-ink/85">{t("keys.revoked")}</span>
            ) : expired ? (
              <span className="rounded-full bg-ink/10 px-2.5 py-0.5 text-xs font-bold text-ink/85">{t("keys.expired")}</span>
            ) : (
              <span className="inline-flex items-center gap-1.5 rounded-full bg-pine/10 px-2.5 py-0.5 text-xs font-bold text-pine">
                <span className="h-1.5 w-1.5 rounded-full bg-pine" /> {t("keys.active")}
              </span>
            )}
          </div>
          <p className="mt-0.5 text-xs font-bold uppercase tracking-wider text-pine">
            {k.lane === "any" ? t("keys.allLanes") : t(`keys.lane.${k.lane}` as Key)}
          </p>
        </div>
      </div>
      <code className="mt-4 block truncate rounded-lg border border-white/40 bg-white/50 px-3 py-2 text-xs font-semibold text-ink">{k.prefix}…</code>
      <div className="mt-3 flex flex-wrap gap-1">
        {k.scopes.map((s) => (
          <span key={s} className="rounded-full border border-pine/15 bg-white/50 px-2 py-0.5 text-xs font-semibold text-pine">
            {s}
          </span>
        ))}
      </div>
      <p className="mb-4 mt-3 text-xs font-medium text-ink/80">
        {t("keys.lastUsed")}: {k.lastUsedAt ? new Date(k.lastUsedAt).toLocaleString() : t("keys.never")}
        {k.expiresAt && <> · {t("keys.expiresOn")}: {new Date(k.expiresAt).toLocaleDateString()}</>}
      </p>
      {!dead && (
        <div className="mt-auto flex border-t border-white/40 pt-4">
          <button
            onClick={() => (sure ? revoke.mutate() : setSure(true))}
            onBlur={() => setSure(false)}
            disabled={revoke.isPending}
            className={`ml-auto ${sure ? "rounded-lg bg-ember px-3 py-2 text-sm font-semibold text-white" : btn.danger}`}
          >
            {sure ? t("keys.revokeConfirm") : t("keys.revoke")}
          </button>
        </div>
      )}
    </GlassCard>
  );
}

function NewKey({ env, close }: { env: string; close: () => void }) {
  const queries = useQueryClient();
  const [service, setService] = useState("");
  const [picked, setPicked] = useState<string[]>(["notifications:send"]);
  const [lane, setLane] = useState("any");
  const [days, setDays] = useState(0);
  const [secret, setSecret] = useState("");
  const [copied, setCopied] = useState(false);
  const [error, setError] = useState("");
  async function submit(e: FormEvent) {
    e.preventDefault();
    setError("");
    try {
      const r = await createKey(env, { service, scopes: picked, lane, expiresInDays: days });
      setSecret(r.secret);
      toast.success(t("keys.createdToast"));
      await queries.invalidateQueries({ queryKey: ["keys", env] });
    } catch (err) {
      setError(err instanceof Error ? err.message : String(err));
    }
  }
  if (secret) {
    return (
      <section className="mt-4 rounded-xl border-2 border-ember/40 bg-white/60 p-4">
        <h2 className="font-bold">{t("keys.secretTitle")}</h2>
        <p className="mb-3 text-sm text-ink/90">{t("keys.secretHint")}</p>
        <div className="flex gap-2">
          <code className="flex-1 break-all rounded-lg bg-mist px-3 py-2 text-sm font-semibold">{secret}</code>
          <button
            onClick={async () => {
              await navigator.clipboard.writeText(secret);
              setCopied(true);
              toast.success(t("keys.copiedToast"));
            }}
            className={btn.secondary}
          >
            {copied ? t("keys.copied") : t("keys.copy")}
          </button>
        </div>
        <button onClick={close} className={`mt-4 ${btn.primary}`}>
          {t("keys.done")}
        </button>
      </section>
    );
  }
  return (
    <form onSubmit={submit} className="mt-4">
      <label className="mb-4 block text-sm font-medium">
        {t("keys.service")}
        <input className={input} required maxLength={100} autoFocus value={service} onChange={(e) => setService(e.target.value)} />
        <span className="mt-1 block text-xs font-normal text-ink/90">{t("keys.serviceHint")}</span>
      </label>
      <fieldset className="mb-4">
        <legend className="mb-1 text-sm font-medium">{t("keys.scopes")}</legend>
        <div className="grid grid-cols-2 gap-1">
          {scopes.map((s) => (
            <label key={s} className="flex items-center gap-2 text-sm">
              <input type="checkbox" checked={picked.includes(s)} onChange={(e) => setPicked(e.target.checked ? [...picked, s] : picked.filter((x) => x !== s))} />
              <code>{s}</code>
            </label>
          ))}
        </div>
      </fieldset>
      <div className="mb-4 grid grid-cols-2 gap-4">
        <label className="text-sm font-medium">
          {t("keys.lane")}
          <select className={input} value={lane} onChange={(e) => setLane(e.target.value)}>
            {["any", "transactional", "bulk"].map((l) => (
              <option key={l} value={l}>
                {t(`keys.lane.${l}` as Key)}
              </option>
            ))}
          </select>
        </label>
        <label className="text-sm font-medium">
          {t("keys.expires")}
          <input className={input} type="number" min={0} max={3650} value={days} onChange={(e) => setDays(Number(e.target.value))} />
        </label>
      </div>
      {error && <p className="mb-3 text-sm text-ember">{error}</p>}
      <div className="flex gap-2">
        <button disabled={!picked.length} className={btn.primary}>
          {t("keys.create")}
        </button>
        <button type="button" onClick={close} className="rounded-lg px-3 py-2 text-sm text-ink/90 hover:bg-mist">
          {t("common.cancel")}
        </button>
      </div>
    </form>
  );
}
