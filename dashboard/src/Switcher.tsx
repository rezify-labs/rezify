import { useState, type FormEvent } from "react";
import * as Dialog from "@radix-ui/react-dialog";
import { useQueryClient } from "@tanstack/react-query";
import { createApp, type Me } from "./api";
import { t } from "./i18n";
import { useWorkspace } from "./workspace";

export default function Switcher({ me }: { me: Me }) {
  const ws = useWorkspace();
  const prod = ws.env?.kind === "production";
  return (
    <div className="flex items-center gap-3">
      {prod && <span className="hidden text-xs font-medium text-ember md:inline">{t("workspace.productionWarning")}</span>}
      {ws.apps.length > 0 && (
        <select
          aria-label={t("workspace.app")}
          value={ws.app?.id}
          onChange={(e) => ws.setApp(e.target.value)}
          className="rounded-xl border border-white/80 bg-white/80 px-3 py-2 text-sm font-bold shadow-sm"
        >
          {ws.apps.map((a) => (
            <option key={a.id} value={a.id}>
              {a.name}
            </option>
          ))}
        </select>
      )}
      <div className="flex gap-1 rounded-full bg-white/70 p-1 text-sm font-bold shadow-sm">
        {(["development", "production"] as const).map((k) => (
          <button
            key={k}
            onClick={() => ws.setKind(k)}
            className={`flex items-center gap-1.5 rounded-full px-4 py-1.5 ${
              ws.env?.kind === k ? (k === "production" ? "bg-ember text-white shadow" : "bg-ink text-white shadow") : "text-ink/90 hover:bg-white"
            }`}
          >
            {ws.env?.kind === k && <span className={`h-2 w-2 rounded-full ${k === "production" ? "bg-white" : "bg-emerald-400"}`} />}
            {t(k === "production" ? "env.production" : "env.development")}
          </button>
        ))}
      </div>
      {me.owner && <NewApp />}
    </div>
  );
}

function NewApp() {
  const ws = useWorkspace();
  const queries = useQueryClient();
  const [open, setOpen] = useState(false);
  const [name, setName] = useState("");
  const [error, setError] = useState("");
  async function submit(e: FormEvent) {
    e.preventDefault();
    setError("");
    try {
      const app = await createApp(name);
      await queries.invalidateQueries({ queryKey: ["apps"] });
      ws.setApp(app.id);
      setOpen(false);
      setName("");
    } catch (err) {
      setError(err instanceof Error ? err.message : String(err));
    }
  }
  return (
    <Dialog.Root open={open} onOpenChange={setOpen}>
      <Dialog.Trigger className="rounded-full bg-ink px-4 py-2 text-sm font-bold text-white shadow-lg hover:bg-pine">
        + {t("workspace.newApp")}
      </Dialog.Trigger>
      <Dialog.Portal>
        <Dialog.Overlay className="fixed inset-0 z-40 bg-ink/30 backdrop-blur-sm" />
        <Dialog.Content className="fixed left-1/2 top-1/2 z-50 w-full max-w-sm -translate-x-1/2 -translate-y-1/2 glass !bg-white/80 p-6 shadow-xl">
          <Dialog.Title className="text-lg font-semibold">{t("workspace.newAppTitle")}</Dialog.Title>
          <Dialog.Description className="mb-4 text-sm text-ink/90">{t("workspace.newAppHint")}</Dialog.Description>
          <form onSubmit={submit}>
            <label className="mb-4 block text-sm font-medium">
              {t("workspace.name")}
              <input
                autoFocus
                required
                maxLength={100}
                value={name}
                onChange={(e) => setName(e.target.value)}
                className="mt-1 w-full rounded-lg border border-pine/20 px-3 py-2 outline-none focus:border-pine focus:ring-2 focus:ring-pine/20"
              />
            </label>
            {error && <p className="mb-3 text-sm text-ember">{error}</p>}
            <div className="flex justify-end gap-2">
              <Dialog.Close className="rounded-lg px-3 py-2 text-sm text-ink/90 hover:bg-mist">{t("common.cancel")}</Dialog.Close>
              <button className="rounded-lg bg-pine px-4 py-2 text-sm font-medium text-white hover:bg-ink">{t("common.create")}</button>
            </div>
          </form>
        </Dialog.Content>
      </Dialog.Portal>
    </Dialog.Root>
  );
}
