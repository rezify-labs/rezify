import { useState, type FormEvent } from "react";
import { Link } from "react-router";
import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { Plus, Webhook } from "lucide-react";
import { createWebhook, listWebhooks, webhookEvents, type WebhookEndpoint } from "../api";
import { t } from "../i18n";
import { useCan, useWorkspace } from "../workspace";
import { PageHeader } from "../ui/PageHeader";
import { Badge, btn, GlassCard, input, Pill } from "../ui/Card";
import { Modal } from "../ui/Modal";
import { CardSkeleton } from "../ui/Skeleton";
import { SecretBox } from "../ui/SecretBox";
import { toast } from "../ui/toast";

export function endpointState(e: WebhookEndpoint): { on: boolean; label: string } {
  if (e.enabled) return { on: true, label: t("hooks.enabled") };
  if (e.disabledReason === "failing") return { on: false, label: t("hooks.offFailing") };
  return { on: false, label: t("hooks.offOwner") };
}

export default function Webhooks() {
  const { env } = useWorkspace();
  const admin = useCan("admin");
  const list = useQuery({ queryKey: ["webhooks", env?.id], queryFn: () => listWebhooks(env!.id), enabled: !!env });
  const [creating, setCreating] = useState(false);
  if (!env) return null;
  const full = (list.data?.length ?? 0) >= 20;
  return (
    <div>
      <PageHeader icon={Webhook} title={t("hooks.title")} subtitle={t("hooks.intro")}>
        {admin && (
          <button onClick={() => setCreating(true)} disabled={full} className={btn.primary}>
            <Plus className="h-4 w-4" /> {t("hooks.new")}
          </button>
        )}
      </PageHeader>
      <div className="grid grid-cols-1 gap-4 lg:grid-cols-2 2xl:grid-cols-3">
        {list.isPending ? (
          [0, 1].map((i) => <CardSkeleton key={i} />)
        ) : list.data?.length ? (
          list.data.map((e) => {
            const s = endpointState(e);
            return (
              <Link key={e.id} to={`/webhooks/${e.id}`} className="block">
                <GlassCard active={s.on} className={`h-full ${s.on ? "" : "opacity-75"}`}>
                  <div className="flex items-start gap-4">
                    <Badge text="HOOK" tint={s.on ? "from-pine to-teal-500" : "from-ember to-orange-500"} />
                    <div className="min-w-0 flex-1">
                      <h2 className="truncate text-sm font-semibold text-ink">{e.url}</h2>
                      <p className="mt-0.5 truncate text-xs text-ink/70">{e.description || "—"}</p>
                    </div>
                    <Pill on={s.on}>{s.label}</Pill>
                  </div>
                  <div className="mt-4 flex flex-wrap gap-1">
                    {(e.events ?? []).map((ev) => (
                      <span key={ev} className="rounded-full border border-pine/15 bg-white/50 px-2 py-0.5 text-xs font-semibold text-pine">
                        {ev}
                      </span>
                    ))}
                  </div>
                </GlassCard>
              </Link>
            );
          })
        ) : (
          <GlassCard className="lg:col-span-2 2xl:col-span-3">
            <p className="text-sm font-medium text-ink/90">{t("hooks.none")}</p>
          </GlassCard>
        )}
      </div>
      <Modal open={creating} onClose={() => setCreating(false)} title={t("hooks.new")} icon={<Badge text="HOOK" tint="from-pine to-teal-500" small />}>
        {creating && <NewEndpoint env={env.id} close={() => setCreating(false)} />}
      </Modal>
    </div>
  );
}

export function EndpointFields({ url, setUrl, events, setEvents, description, setDescription }: {
  url: string; setUrl: (v: string) => void; events: string[]; setEvents: (v: string[]) => void; description: string; setDescription: (v: string) => void;
}) {
  return (
    <>
      <label className="mb-4 block text-sm font-medium">
        {t("hooks.url")}
        <input className={input} type="url" required maxLength={2048} placeholder="https://example.com/rezify" value={url} onChange={(e) => setUrl(e.target.value)} />
        <span className="mt-1 block text-xs font-normal text-ink/80">{t("hooks.urlHint")}</span>
      </label>
      <fieldset className="mb-4">
        <legend className="mb-1 text-sm font-medium">{t("hooks.events")}</legend>
        <div className="grid grid-cols-2 gap-1">
          {webhookEvents.map((ev) => (
            <label key={ev} className="flex items-center gap-2 text-sm">
              <input type="checkbox" checked={events.includes(ev)} onChange={(e) => setEvents(e.target.checked ? [...events, ev] : events.filter((x) => x !== ev))} />
              <code>{ev}</code>
            </label>
          ))}
        </div>
      </fieldset>
      <label className="mb-4 block text-sm font-medium">
        {t("hooks.description")}
        <input className={input} maxLength={200} value={description} onChange={(e) => setDescription(e.target.value)} />
      </label>
    </>
  );
}

function NewEndpoint({ env, close }: { env: string; close: () => void }) {
  const queries = useQueryClient();
  const [url, setUrl] = useState("");
  const [events, setEvents] = useState<string[]>([...webhookEvents]);
  const [description, setDescription] = useState("");
  const [secret, setSecret] = useState("");
  const create = useMutation({
    mutationFn: () => createWebhook(env, { url, events, description }),
    onSuccess: async (r) => {
      setSecret(r.secret);
      toast.success(t("hooks.createdToast"));
      await queries.invalidateQueries({ queryKey: ["webhooks", env] });
    },
  });
  if (secret) {
    return <SecretBox title={t("hooks.secretTitle")} hint={t("hooks.secretHint")} secret={secret} onDone={close} />;
  }
  function submit(e: FormEvent) {
    e.preventDefault();
    create.mutate();
  }
  return (
    <form onSubmit={submit} className="mt-4">
      <EndpointFields url={url} setUrl={setUrl} events={events} setEvents={setEvents} description={description} setDescription={setDescription} />
      {create.error && <p className="mb-3 text-sm text-ember">{create.error.message}</p>}
      <div className="flex gap-2">
        <button disabled={!events.length || create.isPending} className={btn.primary}>
          {t("hooks.create")}
        </button>
        <button type="button" onClick={close} className="rounded-lg px-3 py-2 text-sm text-ink/90 hover:bg-mist">
          {t("common.cancel")}
        </button>
      </div>
    </form>
  );
}
