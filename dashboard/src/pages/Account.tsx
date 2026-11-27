import { useState, type FormEvent } from "react";
import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { ShieldCheck, UserRound } from "lucide-react";
import qrcode from "qrcode-generator";
import { confirmTotp, enrollTotp, listSessions, revokeSession, type Me, type Session } from "../api";
import { t } from "../i18n";
import { PageHeader } from "../ui/PageHeader";
import { btn, GlassCard, input, Pill } from "../ui/Card";
import { RowSkeleton } from "../ui/Skeleton";
import { toast } from "../ui/toast";

export default function Account({ me }: { me: Me }) {
  return (
    <div>
      <PageHeader icon={UserRound} title={t("account.title")} subtitle={`${me.email} · ${t("account.intro")}`} />
      {me.totpEnrollmentRequired && <p className="mb-4 max-w-2xl rounded-xl border border-amber-500/40 bg-amber-50 p-4 text-sm font-semibold text-amber-900">{t("account.mustEnroll")}</p>}
      <div className="grid grid-cols-1 gap-4 xl:grid-cols-2">
        <Totp me={me} />
        {/* Sessions are refused until a required enrolment is done. */}
        {!me.totpEnrollmentRequired && <Sessions />}
      </div>
    </div>
  );
}

function qrDataUrl(text: string): string {
  const q = qrcode(0, "M");
  q.addData(text);
  q.make();
  return q.createDataURL(5, 2);
}

function Totp({ me }: { me: Me }) {
  const queries = useQueryClient();
  const [uri, setUri] = useState("");
  const [code, setCode] = useState("");
  const enroll = useMutation({ mutationFn: enrollTotp, onSuccess: setUri, onError: (err) => toast.error(err.message) });
  const confirm = useMutation({
    mutationFn: () => confirmTotp(code),
    onSuccess: async () => {
      setUri("");
      toast.success(t("account.enrolledToast"));
      await queries.invalidateQueries();
    },
  });
  function submit(e: FormEvent) {
    e.preventDefault();
    confirm.mutate();
  }
  let secret = "";
  try {
    secret = uri ? (new URL(uri).searchParams.get("secret") ?? "") : "";
  } catch {
    // shown as the QR code only
  }
  return (
    <GlassCard>
      <div className="mb-3 flex items-center gap-2">
        <ShieldCheck className="h-5 w-5 text-pine" />
        <h2 className="flex-1 text-base font-semibold">{t("account.totp")}</h2>
        <Pill on={me.totpEnabled}>{me.totpEnabled ? t("hooks.enabled") : t("hooks.off")}</Pill>
      </div>
      {me.totpEnabled ? (
        <p className="text-sm text-ink/85">{t("account.totpOn")}</p>
      ) : uri ? (
        <form onSubmit={submit}>
          <p className="mb-3 text-sm text-ink/85">{t("account.scan")}</p>
          <img src={qrDataUrl(uri)} alt="" className="mb-3 rounded-lg border border-ink/10 bg-white p-1" />
          {secret && (
            <p className="mb-3 text-xs">
              {t("account.key")}: <code data-testid="totp-secret" className="break-all font-semibold">{secret}</code>
            </p>
          )}
          <label className="mb-3 block max-w-xs text-sm font-medium">
            {t("account.code")}
            <input className={input} inputMode="numeric" autoComplete="one-time-code" pattern="[0-9]{6}" maxLength={6} required value={code} onChange={(e) => setCode(e.target.value)} />
          </label>
          {confirm.error && <p className="mb-3 text-sm text-ember">{confirm.error.message}</p>}
          <button disabled={confirm.isPending} className={btn.primary}>
            {t("account.confirm")}
          </button>
        </form>
      ) : (
        <>
          <p className="mb-4 text-sm text-ink/85">{t("account.totpOff")}</p>
          <button onClick={() => enroll.mutate()} disabled={enroll.isPending} className={btn.primary}>
            {t("account.enroll")}
          </button>
        </>
      )}
    </GlassCard>
  );
}

function Sessions() {
  const list = useQuery({ queryKey: ["sessions"], queryFn: listSessions });
  return (
    <GlassCard className="!p-0">
      <h2 className="border-b border-pine/10 px-5 py-3.5 text-base font-semibold">{t("account.sessions")}</h2>
      {list.isPending ? [0, 1].map((i) => <RowSkeleton key={i} />) : (list.data ?? []).map((s) => <SessionRow key={s.id} s={s} />)}
    </GlassCard>
  );
}

function SessionRow({ s }: { s: Session }) {
  const queries = useQueryClient();
  const revoke = useMutation({
    mutationFn: () => revokeSession(s.id),
    onSuccess: () => {
      toast.success(t("account.revokedToast"));
      return queries.invalidateQueries({ queryKey: ["sessions"] });
    },
    onError: (err) => toast.error(err.message),
  });
  return (
    <div className="flex items-center gap-4 border-b border-pine/10 px-5 py-3 last:border-0">
      <div className="min-w-0 flex-1">
        <p className="truncate text-sm font-semibold text-ink">
          {s.userAgent || "—"} {s.current && <span className="ml-1 rounded-full bg-pine/10 px-2 text-[11px] font-semibold text-pine">{t("account.current")}</span>}
        </p>
        <p className="truncate text-xs text-ink/60">
          {s.ip} · {t("account.lastSeen")}: {s.lastSeenAt ? new Date(s.lastSeenAt).toLocaleString() : "—"}
        </p>
      </div>
      {!s.current && (
        <button onClick={() => revoke.mutate()} disabled={revoke.isPending} className={btn.danger}>
          {t("account.revoke")}
        </button>
      )}
    </div>
  );
}
