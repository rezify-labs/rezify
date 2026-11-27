import * as Dialog from "@radix-ui/react-dialog";
import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { useId, useState, type FormEvent } from "react";
import { ApiError, deleteCredential, listCredentials, setCredential, testSend, type Credential, type TestResult } from "../api";
import { t, type Key } from "../i18n";
import { useWorkspace } from "../workspace";

// badge: the provider's initials on its own brand-ish color (no third-party logos).
const providers: { id: string; name: string; hint: Key; platform: string; badge: string; tint: string }[] = [
  { id: "fcm", name: "Firebase Cloud Messaging", hint: "setup.fcmHint", platform: "Android · iOS · Web", badge: "FCM", tint: "from-amber-400 to-orange-500" },
  { id: "apns", name: "Apple Push Notifications", hint: "setup.apnsHint", platform: "iOS · macOS", badge: "APNs", tint: "from-zinc-700 to-zinc-900" },
  { id: "webpush", name: "Web Push", hint: "setup.webpushHint", platform: "Browsers", badge: "WEB", tint: "from-sky-500 to-indigo-600" },
  { id: "hms", name: "Huawei Push Kit", hint: "setup.otherHint", platform: "Huawei devices", badge: "HMS", tint: "from-rose-500 to-red-600" },
  { id: "xiaomi", name: "Xiaomi Push", hint: "setup.otherHint", platform: "Xiaomi devices", badge: "MI", tint: "from-orange-500 to-orange-600" },
  { id: "oppo", name: "OPPO Push", hint: "setup.otherHint", platform: "OPPO · OnePlus · realme", badge: "OP", tint: "from-emerald-500 to-green-600" },
  { id: "vivo", name: "vivo Push", hint: "setup.otherHint", platform: "vivo devices", badge: "VV", tint: "from-blue-500 to-blue-700" },
  { id: "honor", name: "Honor Push", hint: "setup.otherHint", platform: "Honor devices", badge: "HN", tint: "from-cyan-500 to-teal-600" },
];

const input = "mt-1 w-full rounded-lg border border-pine/20 bg-white px-3 py-2 text-sm outline-none focus:border-pine focus:ring-2 focus:ring-pine/20";

export default function Setup() {
  const { env } = useWorkspace();
  const creds = useQuery({ queryKey: ["credentials", env?.id], queryFn: () => listCredentials(env!.id), enabled: !!env });
  if (!env) return null;
  const forbidden = creds.error instanceof ApiError && creds.error.status === 403;
  return (
    <div>
      <h1 className="mb-1 text-2xl font-bold">{t("setup.title")}</h1>
      <p className="mb-6 text-ink/90">{t("setup.intro")}</p>
      {forbidden ? (
        <p className="glass max-w-xl p-4 text-sm text-ink/90">{t("setup.adminOnly")}</p>
      ) : (
        <div className="grid grid-cols-1 gap-4 lg:grid-cols-2 2xl:grid-cols-3">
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
  const stroke = `edge-${useId().replace(/:/g, "")}`;
  const queries = useQueryClient();
  const remove = useMutation({
    mutationFn: () => deleteCredential(env, provider.id),
    onSuccess: () => queries.invalidateQueries({ queryKey: ["credentials", env] }),
  });
  return (
    <section
      className={`group relative isolate flex flex-col overflow-hidden rounded-2xl border border-white/50 bg-gradient-to-br from-white/65 via-white/45 to-white/30 p-5 shadow-[0_8px_32px_-8px_rgb(8_46_39/0.25),inset_0_1px_0_rgb(255_255_255/0.7),inset_0_0_0_1px_rgb(255_255_255/0.15)] backdrop-blur-xl backdrop-saturate-150 transition duration-300 hover:-translate-y-1 hover:bg-white/60 hover:shadow-[0_20px_50px_-12px_rgb(8_46_39/0.35),inset_0_1px_0_rgb(255_255_255/0.8)] ${
        credential ? "ring-1 ring-pine/30" : ""
      }`}
    >
      {/* on hover a border draws itself clockwise from the top-left corner */}
      <svg aria-hidden="true" className="pointer-events-none absolute inset-0 h-full w-full">
        <defs>
          <linearGradient id={stroke} x1="0" y1="0" x2="1" y2="1">
            <stop offset="0%" stopColor="#0f5a4b" />
            <stop offset="60%" stopColor="#2db496" />
            <stop offset="100%" stopColor="#ff6a3d" />
          </linearGradient>
        </defs>
        <rect
          width="100%" height="100%" rx="16" fill="none" stroke={`url(#${stroke})`} strokeWidth="4" pathLength={100}
          className="[stroke-dasharray:100] [stroke-dashoffset:100] transition-[stroke-dashoffset] duration-700 ease-out group-hover:[stroke-dashoffset:0] motion-reduce:transition-none"
        />
      </svg>
      {/* soft glow of the provider's color behind the glass */}
      <div aria-hidden="true" className={`pointer-events-none absolute -right-10 -top-12 -z-10 h-36 w-36 rounded-full bg-gradient-to-br opacity-20 blur-3xl transition-opacity duration-300 group-hover:opacity-35 ${provider.tint}`} />
      <div aria-hidden="true" className="pointer-events-none absolute -bottom-16 -left-10 -z-10 h-32 w-32 rounded-full bg-pine/15 blur-3xl" />
      <div className="flex items-start gap-4">
        <div className={`grid h-12 w-12 shrink-0 place-items-center rounded-xl bg-gradient-to-br text-xs font-extrabold tracking-wide text-white shadow-lg ring-2 ring-white/70 ${provider.tint}`}>
          {provider.badge}
        </div>
        <div className="min-w-0 flex-1">
          <div className="flex flex-wrap items-center justify-between gap-2">
            <h2 className="text-base font-bold tracking-tight">{provider.name}</h2>
            {credential ? (
              <span className="inline-flex items-center gap-1.5 rounded-full bg-pine/10 px-2.5 py-0.5 text-xs font-bold text-pine">
                <span className="h-1.5 w-1.5 rounded-full bg-pine" /> {t("setup.connected")}
              </span>
            ) : (
              <span className="inline-flex items-center gap-1.5 rounded-full bg-ink/10 px-2.5 py-0.5 text-xs font-bold text-ink/85">
                <span className="h-1.5 w-1.5 rounded-full bg-ink/30" /> {t("setup.notConnected")}
              </span>
            )}
          </div>
          <p className="mt-0.5 text-xs font-bold uppercase tracking-wider text-pine">{provider.platform}</p>
        </div>
      </div>
      {credential ? (
        <p className="mb-4 mt-4 truncate rounded-lg border border-white/40 bg-white/50 px-3 py-2 font-mono text-xs font-semibold text-ink" title={credential.fingerprint}>
          {credential.fingerprint}
          {credential.updatedAt && <span className="ml-2 font-sans text-ink/80">· {new Date(credential.updatedAt).toLocaleDateString()}</span>}
        </p>
      ) : (
        <p className="mb-4 mt-4 text-sm font-medium leading-relaxed text-ink">{t(provider.hint)}</p>
      )}
      <div className="mt-auto flex flex-wrap gap-2 border-t border-white/40 pt-4 text-sm font-semibold">
        {credential && (
          <button onClick={() => setOpen(open === "test" ? null : "test")} className="rounded-lg bg-pine px-3.5 py-2 text-white shadow-sm hover:bg-ink">
            {t("setup.test")}
          </button>
        )}
        <button
          onClick={() => setOpen(open === "upload" ? null : "upload")}
          className={credential ? "rounded-lg border border-white/60 bg-white/30 px-3.5 py-2 text-pine backdrop-blur hover:bg-white/60" : "rounded-lg bg-pine px-3.5 py-2 text-white shadow-sm hover:bg-ink"}
        >
          {credential ? t("setup.replace") : t("setup.upload")}
        </button>
        {credential && (
          <button onClick={() => remove.mutate()} className="ml-auto rounded-lg px-3 py-2 text-ember hover:bg-ember/10">
            {t("common.remove")}
          </button>
        )}
      </div>
      <Dialog.Root open={open !== null} onOpenChange={(o) => !o && setOpen(null)}>
        <Dialog.Portal>
          <Dialog.Overlay className="fixed inset-0 z-40 bg-ink/30 backdrop-blur-sm" />
          <Dialog.Content className="glass fixed left-1/2 top-1/2 z-50 max-h-[90vh] w-[calc(100%-2rem)] max-w-md -translate-x-1/2 -translate-y-1/2 overflow-y-auto !bg-white/85 p-6 shadow-2xl">
            <div className="flex items-center gap-3">
              <div className={`grid h-10 w-10 shrink-0 place-items-center rounded-xl bg-gradient-to-br text-[10px] font-extrabold text-white ${provider.tint}`}>{provider.badge}</div>
              <div>
                <Dialog.Title className="text-lg font-bold tracking-tight">{provider.name}</Dialog.Title>
                <Dialog.Description className="text-sm text-ink/80">{open === "test" ? t("setup.test") : credential ? t("setup.replace") : t("setup.upload")}</Dialog.Description>
              </div>
            </div>
            {open === "upload" && <p className="mt-4 text-sm text-ink/90">{t(provider.hint)}</p>}
            {open === "upload" && <Upload env={env} provider={provider} done={() => setOpen(null)} />}
            {open === "test" && <TestForm env={env} provider={provider.id} />}
            <Dialog.Close className="absolute right-4 top-4 rounded-lg px-2 py-1 text-ink/70 hover:bg-ink/5" aria-label={t("common.cancel")}>✕</Dialog.Close>
          </Dialog.Content>
        </Dialog.Portal>
      </Dialog.Root>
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
    <form onSubmit={submit} className="mt-4">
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
    <form onSubmit={submit} className="mt-4">
      <label className="mb-1 block text-sm font-medium">
        {t("setup.token")}
        <textarea className={`${input} font-mono`} rows={2} required value={token} onChange={(e) => setToken(e.target.value)} />
      </label>
      <p className="mb-3 text-xs text-ink/90">{t("setup.tokenHint")}</p>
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
