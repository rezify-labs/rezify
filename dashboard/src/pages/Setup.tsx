import { useState, type FormEvent } from "react";
import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { ApiError, deleteCredential, listCredentials, setCredential, testSend, type Credential, type TestResult } from "../api";
import { t, type Key } from "../i18n";
import { useWorkspace } from "../workspace";

const providers: { id: string; name: string; hint: Key }[] = [
  { id: "fcm", name: "Firebase Cloud Messaging", hint: "setup.fcmHint" },
  { id: "apns", name: "Apple Push Notifications", hint: "setup.apnsHint" },
  { id: "webpush", name: "Web Push", hint: "setup.webpushHint" },
  { id: "hms", name: "Huawei Push Kit", hint: "setup.otherHint" },
  { id: "xiaomi", name: "Xiaomi Push", hint: "setup.otherHint" },
  { id: "oppo", name: "OPPO Push", hint: "setup.otherHint" },
  { id: "vivo", name: "vivo Push", hint: "setup.otherHint" },
  { id: "honor", name: "Honor Push", hint: "setup.otherHint" },
];

const input = "mt-1 w-full rounded-lg border border-pine/20 bg-white px-3 py-2 text-sm outline-none focus:border-pine focus:ring-2 focus:ring-pine/20";

export default function Setup() {
  const { env } = useWorkspace();
  const creds = useQuery({ queryKey: ["credentials", env?.id], queryFn: () => listCredentials(env!.id), enabled: !!env });
  if (!env) return null;
  const forbidden = creds.error instanceof ApiError && creds.error.status === 403;
  return (
    <div className="max-w-3xl">
      <h1 className="mb-1 text-2xl font-semibold">{t("setup.title")}</h1>
      <p className="mb-6 text-ink/70">{t("setup.intro")}</p>
      {forbidden ? (
        <p className="rounded-xl bg-white p-4 text-sm text-ink/70">{t("setup.adminOnly")}</p>
      ) : (
        <div className="space-y-3">
          {providers.map((p) => (
            <ProviderCard key={p.id} env={env.id} provider={p} credential={creds.data?.find((c) => c.provider === p.id)} />
          ))}
        </div>
      )}
    </div>
  );
}

function ProviderCard({ env, provider, credential }: { env: string; provider: (typeof providers)[number]; credential?: Credential }) {
  const [open, setOpen] = useState<"upload" | "test" | null>(null);
  const queries = useQueryClient();
  const remove = useMutation({
    mutationFn: () => deleteCredential(env, provider.id),
    onSuccess: () => queries.invalidateQueries({ queryKey: ["credentials", env] }),
  });
  return (
    <section className="rounded-2xl border border-pine/10 bg-white/90 p-5 backdrop-blur-sm">
      <div className="flex items-center justify-between gap-4">
        <div>
          <h2 className="font-medium">{provider.name}</h2>
          {credential ? (
            <p className="text-sm text-pine">
              ● {t("setup.connected")} · <span className="text-ink/60">{credential.fingerprint}</span>
            </p>
          ) : (
            <p className="text-sm text-ink/50">○ {t("setup.notConnected")}</p>
          )}
        </div>
        <div className="flex shrink-0 gap-2 text-sm">
          {credential && (
            <button onClick={() => setOpen(open === "test" ? null : "test")} className="rounded-lg bg-pine px-3 py-1.5 font-medium text-white hover:bg-ink">
              {t("setup.test")}
            </button>
          )}
          <button onClick={() => setOpen(open === "upload" ? null : "upload")} className="rounded-lg border border-pine/20 px-3 py-1.5 text-pine hover:bg-mist">
            {credential ? t("setup.replace") : t("setup.upload")}
          </button>
          {credential && (
            <button onClick={() => remove.mutate()} className="rounded-lg px-3 py-1.5 text-ember hover:bg-ember/10">
              {t("common.remove")}
            </button>
          )}
        </div>
      </div>
      {open === "upload" && <Upload env={env} provider={provider} done={() => setOpen(null)} />}
      {open === "test" && <TestForm env={env} provider={provider.id} />}
    </section>
  );
}

function Upload({ env, provider, done }: { env: string; provider: (typeof providers)[number]; done: () => void }) {
  const queries = useQueryClient();
  const [file, setFile] = useState("");
  const [apns, setApns] = useState({ key_id: "", team_id: "", bundle_id: "", sandbox: false });
  const [error, setError] = useState("");
  const [busy, setBusy] = useState(false);

  async function submit(e: FormEvent) {
    e.preventDefault();
    setError("");
    setBusy(true);
    try {
      const secret = provider.id === "apns" ? JSON.stringify({ ...apns, private_key: file }) : file;
      await setCredential(env, provider.id, secret);
      await queries.invalidateQueries({ queryKey: ["credentials", env] });
      done();
    } catch (err) {
      setError(err instanceof Error ? err.message : String(err));
    } finally {
      setBusy(false);
    }
  }
  async function read(f?: File) {
    setFile(f ? await f.text() : "");
  }
  return (
    <form onSubmit={submit} className="mt-4 border-t border-pine/10 pt-4">
      <p className="mb-3 text-sm text-ink/70">{t(provider.hint)}</p>
      {provider.id === "apns" && (
        <div className="mb-3 grid grid-cols-3 gap-3">
          {(["key_id", "team_id", "bundle_id"] as const).map((k) => (
            <label key={k} className="text-sm font-medium">
              {t(k === "key_id" ? "setup.keyId" : k === "team_id" ? "setup.teamId" : "setup.bundleId")}
              <input className={input} required value={apns[k]} onChange={(e) => setApns({ ...apns, [k]: e.target.value.trim() })} />
            </label>
          ))}
          <label className="col-span-3 flex items-center gap-2 text-sm">
            <input type="checkbox" checked={apns.sandbox} onChange={(e) => setApns({ ...apns, sandbox: e.target.checked })} />
            {t("setup.sandbox")}
          </label>
        </div>
      )}
      <label className="mb-3 block text-sm font-medium">
        {provider.id === "apns" ? t("setup.p8") : t("setup.file")}
        <input className={input} type="file" required accept={provider.id === "apns" ? ".p8" : ".json,application/json"} onChange={(e) => read(e.target.files?.[0])} />
      </label>
      {error && <p className="mb-3 text-sm text-ember">{error}</p>}
      <button disabled={busy || !file} className="rounded-lg bg-pine px-4 py-2 text-sm font-medium text-white hover:bg-ink disabled:opacity-50">
        {busy ? t("common.saving") : t("common.save")}
      </button>
    </form>
  );
}

function TestForm({ env, provider }: { env: string; provider: string }) {
  const [token, setToken] = useState("");
  const [result, setResult] = useState<TestResult | null>(null);
  const [error, setError] = useState("");
  const [busy, setBusy] = useState(false);
  async function submit(e: FormEvent) {
    e.preventDefault();
    setBusy(true);
    setError("");
    setResult(null);
    try {
      setResult(await testSend(env, provider, token.trim()));
    } catch (err) {
      setError(err instanceof Error ? err.message : String(err));
    } finally {
      setBusy(false);
    }
  }
  const ok = result?.outcome === "sent";
  const known = ["sent", "invalid", "credential", "bad_request", "retryable"];
  return (
    <form onSubmit={submit} className="mt-4 border-t border-pine/10 pt-4">
      <label className="mb-1 block text-sm font-medium">
        {t("setup.token")}
        <textarea className={`${input} font-mono`} rows={2} required value={token} onChange={(e) => setToken(e.target.value)} />
      </label>
      <p className="mb-3 text-xs text-ink/60">{t("setup.tokenHint")}</p>
      <button disabled={busy} className="rounded-lg bg-pine px-4 py-2 text-sm font-medium text-white hover:bg-ink disabled:opacity-50">
        {busy ? t("setup.sending") : t("setup.send")}
      </button>
      {result && (
        <p className={`mt-3 rounded-lg px-3 py-2 text-sm ${ok ? "bg-pine/10 text-pine" : "bg-ember/10 text-ember"}`}>
          {known.includes(result.outcome) ? t(`setup.result.${result.outcome}` as Key) : result.outcome}
          {result.detail && !ok && <span className="block text-xs opacity-80">{result.detail}</span>}
        </p>
      )}
      {error && <p className="mt-3 text-sm text-ember">{error}</p>}
    </form>
  );
}
