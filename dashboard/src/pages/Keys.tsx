import { useState, type FormEvent } from "react";
import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { ApiError, createKey, listKeys, revokeKey, type ApiKey } from "../api";
import { t, type Key } from "../i18n";
import { useWorkspace } from "../workspace";

const scopes = ["notifications:send", "subscribers:write", "subscribers:read", "templates:write", "analytics:read", "workflows:critical", "webhooks:write"];
const input = "mt-1 w-full rounded-lg border border-pine/20 bg-white px-3 py-2 text-sm outline-none focus:border-pine focus:ring-2 focus:ring-pine/20";

export default function Keys() {
  const { env } = useWorkspace();
  const keys = useQuery({ queryKey: ["keys", env?.id], queryFn: () => listKeys(env!.id), enabled: !!env });
  const [creating, setCreating] = useState(false);
  if (!env) return null;
  if (keys.error instanceof ApiError && keys.error.status === 403) {
    return <p className="glass max-w-3xl p-4 text-sm text-ink/90">{t("keys.adminOnly")}</p>;
  }
  return (
    <div className="max-w-4xl">
      <div className="mb-6 flex items-start justify-between gap-4">
        <div>
          <h1 className="mb-1 text-2xl font-bold">{t("keys.title")}</h1>
          <p className="text-ink/90">{t("keys.intro")}</p>
        </div>
        {!creating && (
          <button onClick={() => setCreating(true)} className="shrink-0 rounded-lg bg-pine px-4 py-2 text-sm font-medium text-white hover:bg-ink">
            + {t("keys.new")}
          </button>
        )}
      </div>
      {creating && <NewKey env={env.id} close={() => setCreating(false)} />}
      <div className="glass overflow-hidden">
        {keys.data?.length ? keys.data.map((k) => <Row key={k.id} env={env.id} k={k} />) : <p className="p-5 text-sm text-ink/90">{t("keys.none")}</p>}
      </div>
    </div>
  );
}

function Row({ env, k }: { env: string; k: ApiKey }) {
  const queries = useQueryClient();
  const [sure, setSure] = useState(false);
  const revoke = useMutation({ mutationFn: () => revokeKey(env, k.id), onSuccess: () => queries.invalidateQueries({ queryKey: ["keys", env] }) });
  const expired = !!k.expiresAt && new Date(k.expiresAt) < new Date();
  const dead = !!k.revokedAt || expired;
  return (
    <div className={`flex items-center gap-4 border-b border-pine/10 px-5 py-4 last:border-0 ${dead ? "opacity-50" : ""}`}>
      <div className="min-w-0 flex-1">
        <div className="flex items-center gap-2">
          <span className="font-medium">{k.service}</span>
          <code className="rounded bg-mist px-1.5 py-0.5 text-xs">{k.prefix}…</code>
          {k.lane !== "any" && <span className="text-xs text-ink/90">{t(`keys.lane.${k.lane}` as Key)}</span>}
        </div>
        <div className="mt-1 flex flex-wrap gap-1">
          {k.scopes.map((s) => (
            <span key={s} className="rounded-full bg-pine/10 px-2 py-0.5 text-xs text-pine">
              {s}
            </span>
          ))}
        </div>
        <div className="mt-1 text-xs text-ink/90">
          {t("keys.lastUsed")}: {k.lastUsedAt ? new Date(k.lastUsedAt).toLocaleString() : t("keys.never")}
        </div>
      </div>
      {k.revokedAt ? (
        <span className="text-sm text-ink/90">{t("keys.revoked")}</span>
      ) : expired ? (
        <span className="text-sm text-ink/90">{t("keys.expired")}</span>
      ) : (
        <div className="text-right">
          <button
            onClick={() => (sure ? revoke.mutate() : setSure(true))}
            onBlur={() => setSure(false)}
            disabled={revoke.isPending}
            className={`rounded-lg px-3 py-1.5 text-sm ${sure ? "bg-ember text-white" : "text-ember hover:bg-ember/10"}`}
          >
            {sure ? t("keys.revokeConfirm") : t("keys.revoke")}
          </button>
          {revoke.error && <p className="mt-1 max-w-56 text-xs text-ember">{revoke.error.message}</p>}
        </div>
      )}
    </div>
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
      await queries.invalidateQueries({ queryKey: ["keys", env] });
    } catch (err) {
      setError(err instanceof Error ? err.message : String(err));
    }
  }
  if (secret) {
    return (
      <section className="glass mb-6 border-2 !border-ember/40 p-5">
        <h2 className="font-semibold">{t("keys.secretTitle")}</h2>
        <p className="mb-3 text-sm text-ink/90">{t("keys.secretHint")}</p>
        <div className="flex gap-2">
          <code className="flex-1 break-all rounded-lg bg-mist px-3 py-2 text-sm">{secret}</code>
          <button
            onClick={async () => {
              await navigator.clipboard.writeText(secret);
              setCopied(true);
            }}
            className="rounded-lg border border-pine/20 px-3 text-sm text-pine hover:bg-mist"
          >
            {copied ? t("keys.copied") : t("keys.copy")}
          </button>
        </div>
        <button onClick={close} className="mt-4 rounded-lg bg-pine px-4 py-2 text-sm font-medium text-white hover:bg-ink">
          {t("keys.done")}
        </button>
      </section>
    );
  }
  return (
    <form onSubmit={submit} className="glass mb-6 p-5">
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
        <button disabled={!picked.length} className="rounded-lg bg-pine px-4 py-2 text-sm font-medium text-white hover:bg-ink disabled:opacity-50">
          {t("keys.create")}
        </button>
        <button type="button" onClick={close} className="rounded-lg px-3 py-2 text-sm text-ink/90 hover:bg-mist">
          {t("common.cancel")}
        </button>
      </div>
    </form>
  );
}
