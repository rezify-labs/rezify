import { useState } from "react";
import { t } from "../i18n";
import { btn } from "./Card";
import { toast } from "./toast";

// SecretBox shows a secret once, with a copy button. It is never stored in the browser.
export function SecretBox({ title, hint, secret, onDone }: { title: string; hint: string; secret: string; onDone: () => void }) {
  const [copied, setCopied] = useState(false);
  return (
    <section className="mt-4 rounded-xl border-2 border-ember/40 bg-white/60 p-4">
      <h2 className="font-semibold">{title}</h2>
      <p className="mb-3 text-sm text-ink/90">{hint}</p>
      <div className="flex gap-2">
        <code data-testid="secret" className="flex-1 break-all rounded-lg bg-mist px-3 py-2 text-sm font-semibold">
          {secret}
        </code>
        <button
          onClick={async () => {
            try {
              await navigator.clipboard.writeText(secret);
              setCopied(true);
              toast.success(t("keys.copiedToast"));
            } catch {
              // no clipboard access: the secret stays on screen to copy by hand
            }
          }}
          className={btn.secondary}
        >
          {copied ? t("keys.copied") : t("keys.copy")}
        </button>
      </div>
      <button onClick={onDone} className={`mt-4 ${btn.primary}`}>
        {t("keys.done")}
      </button>
    </section>
  );
}
