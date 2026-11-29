import { useState, type FormEvent } from "react";
import { useQueryClient } from "@tanstack/react-query";
import { ApiError, login } from "../api";
import { t } from "../i18n";

// The server asks for a code only after the password is right, with this message; the
// first step never tells whether an account exists or has two-factor sign-in.
const CODE_REQUIRED = "a TOTP code is required";

export default function Login() {
  const queries = useQueryClient();
  const [step, setStep] = useState<"password" | "code">("password");
  const [email, setEmail] = useState("");
  const [password, setPassword] = useState("");
  const [code, setCode] = useState("");
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState("");

  async function submit(e: FormEvent) {
    e.preventDefault();
    setBusy(true);
    setError("");
    try {
      await login(email, password, step === "code" ? code : "");
      await queries.invalidateQueries({ queryKey: ["me"] });
    } catch (err) {
      if (step === "password" && err instanceof ApiError && err.status === 401 && err.message === CODE_REQUIRED) {
        setStep("code");
      } else {
        setError(step === "code" ? t("login.codeFailed") : t("login.failed"));
        if (step === "code") setCode("");
      }
    } finally {
      setBusy(false);
    }
  }

  function back() {
    setStep("password");
    setPassword("");
    setCode("");
    setError("");
  }

  const input = "mt-1 w-full rounded-lg border border-pine/20 bg-white px-3 py-2 outline-none focus:border-pine focus:ring-2 focus:ring-pine/20";
  return (
    <div className="grid min-h-screen place-items-center bg-ink px-4">
      <form onSubmit={submit} className="w-full max-w-sm glass p-8 !bg-white/70 shadow-xl">
        <img src={`${import.meta.env.BASE_URL}favicon.svg`} alt="" className="mb-4 h-10 w-10" />
        {step === "password" ? (
          <>
            <h1 className="mb-6 text-xl font-semibold">{t("login.title")}</h1>
            <label className="mb-4 block text-sm font-medium">
              {t("login.email")}
              <input className={input} type="email" autoComplete="username" required autoFocus value={email} onChange={(e) => setEmail(e.target.value)} />
            </label>
            <label className="mb-6 block text-sm font-medium">
              {t("login.password")}
              <input className={input} type="password" autoComplete="current-password" required value={password} onChange={(e) => setPassword(e.target.value)} />
            </label>
          </>
        ) : (
          <>
            <h1 className="mb-1 text-xl font-semibold">{t("login.totpTitle")}</h1>
            <p className="mb-6 text-sm text-ink/90">{t("login.totpHint")}</p>
            <p className="mb-4 truncate text-sm text-ink/90">{email}</p>
            <label className="mb-6 block text-sm font-medium">
              {t("login.totp")}
              <input
                className={`${input} text-center text-2xl tracking-[0.5em]`}
                inputMode="numeric"
                autoComplete="one-time-code"
                pattern="[0-9]{6}"
                maxLength={6}
                required
                autoFocus
                value={code}
                onChange={(e) => setCode(e.target.value.replace(/\D/g, ""))}
              />
            </label>
          </>
        )}
        {error && <p role="alert" className="mb-4 rounded-lg bg-ember/10 px-3 py-2 text-sm text-ember">{error}</p>}
        <button disabled={busy} className="w-full rounded-lg bg-pine py-2.5 font-medium text-white hover:bg-ink disabled:opacity-60">
          {busy ? t("login.busy") : step === "code" ? t("login.verify") : t("login.submit")}
        </button>
        {step === "code" && (
          <button type="button" onClick={back} className="mt-3 w-full text-sm text-pine hover:underline">
            {t("login.back")}
          </button>
        )}
      </form>
    </div>
  );
}
