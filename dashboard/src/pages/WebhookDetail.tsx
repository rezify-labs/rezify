import { useState, type FormEvent } from "react";
import { Link, useNavigate, useParams } from "react-router";
import { useInfiniteQuery, useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { ArrowLeft, RotateCcw, Webhook } from "lucide-react";
import {
  ApiError, deleteWebhook, getWebhook, listWebhookDeliveries, replayWebhookEvent, rotateWebhookSecret, updateWebhook, type WebhookDelivery, type WebhookEndpoint,
} from "../api";
import { t } from "../i18n";
import { useCan, useWorkspace } from "../workspace";
import { PageHeader } from "../ui/PageHeader";
import { btn, GlassCard, input, Pill } from "../ui/Card";
import { Modal } from "../ui/Modal";
import { CardSkeleton, RowSkeleton } from "../ui/Skeleton";
import { SecretBox } from "../ui/SecretBox";
import { toast } from "../ui/toast";
import { EndpointFields, endpointState } from "./Webhooks";

export default function WebhookDetail() {
  const { id = "" } = useParams();
  const { env } = useWorkspace();
  const admin = useCan("admin");
  const hook = useQuery({ queryKey: ["webhook", env?.id, id], queryFn: () => getWebhook(env!.id, id), enabled: !!env, retry: false });
  if (!env) return null;
  if (hook.error instanceof ApiError && hook.error.status === 404) {
    return (
      <div>
        <Back />
        <p className="glass max-w-xl p-4 text-sm text-ink/90">{t("hooks.notFound")}</p>
      </div>
    );
  }
  const e = hook.data;
  return (
    <div>
      <Back />
      <PageHeader icon={Webhook} title={e?.url ?? t("hooks.title")} subtitle={e?.description || t("hooks.intro")}>
        {e && <Pill on={endpointState(e).on}>{endpointState(e).label}</Pill>}
      </PageHeader>
      <div className="grid grid-cols-1 gap-4 xl:grid-cols-[minmax(0,1fr)_minmax(0,2fr)]">
        {e ? <Settings env={env.id} e={e} admin={admin} /> : <CardSkeleton />}
        <Log env={env.id} id={id} admin={admin} />
      </div>
    </div>
  );
}

function Back() {
  return (
    <Link to="/webhooks" className="mb-3 inline-flex items-center gap-1.5 text-sm font-semibold text-pine hover:underline">
      <ArrowLeft className="h-4 w-4" /> {t("hooks.back")}
    </Link>
  );
}

function Settings({ env, e, admin }: { env: string; e: WebhookEndpoint; admin: boolean }) {
  const queries = useQueryClient();
  const navigate = useNavigate();
  const [url, setUrl] = useState(e.url);
  const [events, setEvents] = useState<string[]>(e.events ?? []);
  const [description, setDescription] = useState(e.description ?? "");
  const [sure, setSure] = useState(false);
  const [rotating, setRotating] = useState(false);
  const refresh = () => Promise.all([queries.invalidateQueries({ queryKey: ["webhook", env, e.id] }), queries.invalidateQueries({ queryKey: ["webhooks", env] })]);
  const save = useMutation({
    // Turning it on or off sends the saved fields, so unsaved edits are not saved with it.
    mutationFn: (enabled?: boolean) =>
      updateWebhook(env, e.id, enabled === undefined ? { url, events, description } : { url: e.url, events: e.events ?? [], description: e.description ?? "", enabled }),
    onSuccess: () => {
      toast.success(t("hooks.savedToast"));
      return refresh();
    },
    onError: (err) => toast.error(err.message),
  });
  const remove = useMutation({
    mutationFn: () => deleteWebhook(env, e.id),
    onSuccess: async () => {
      toast.success(t("hooks.deletedToast"));
      await queries.invalidateQueries({ queryKey: ["webhooks", env] });
      navigate("/webhooks");
    },
    onError: (err) => toast.error(err.message),
  });
  function submit(ev: FormEvent) {
    ev.preventDefault();
    save.mutate(undefined);
  }
  return (
    <GlassCard>
      <h2 className="mb-4 text-base font-semibold">{t("hooks.settings")}</h2>
      <form onSubmit={submit}>
        <fieldset disabled={!admin}>
          <EndpointFields url={url} setUrl={setUrl} events={events} setEvents={setEvents} description={description} setDescription={setDescription} />
        </fieldset>
        {e.previousSecretExpiresAt && new Date(e.previousSecretExpiresAt) > new Date() && (
          <p className="mb-4 text-xs text-ink/80">
            {t("hooks.oldSecretUntil")} {new Date(e.previousSecretExpiresAt).toLocaleString()}
          </p>
        )}
        {admin && (
          <div className="flex flex-wrap gap-2">
            <button disabled={!events.length || save.isPending} className={btn.primary}>
              {t("common.save")}
            </button>
            <button type="button" onClick={() => save.mutate(!e.enabled)} disabled={save.isPending} className={btn.secondary}>
              {e.enabled ? t("hooks.turnOff") : t("hooks.turnOn")}
            </button>
            <button type="button" onClick={() => setRotating(true)} className={btn.secondary}>
              {t("hooks.rotate")}
            </button>
          </div>
        )}
      </form>
      {admin && (
        <div className="mt-6 flex border-t border-pine/10 pt-4">
          <button
            onClick={() => (sure ? remove.mutate() : setSure(true))}
            onBlur={() => setSure(false)}
            disabled={remove.isPending}
            className={`ml-auto ${sure ? "rounded-lg bg-ember px-3 py-2 text-sm font-semibold text-white" : btn.danger}`}
          >
            {sure ? t("hooks.deleteConfirm") : t("hooks.delete")}
          </button>
        </div>
      )}
      <Modal open={rotating} onClose={() => setRotating(false)} title={t("hooks.rotateTitle")}>
        {rotating && <Rotate env={env} id={e.id} close={() => setRotating(false)} done={refresh} />}
      </Modal>
    </GlassCard>
  );
}

function Rotate({ env, id, close, done }: { env: string; id: string; close: () => void; done: () => Promise<unknown> }) {
  const [overlap, setOverlap] = useState(3600);
  const [secret, setSecret] = useState("");
  const rotate = useMutation({
    mutationFn: () => rotateWebhookSecret(env, id, overlap),
    onSuccess: async (s) => {
      setSecret(s);
      toast.success(t("hooks.rotatedToast"));
      await done();
    },
  });
  if (secret) return <SecretBox title={t("hooks.secretTitle")} hint={t("hooks.secretHint")} secret={secret} onDone={close} />;
  return (
    <div className="mt-4">
      <label className="mb-4 block text-sm font-medium">
        {t("hooks.overlap")}
        <select className={input} value={overlap} onChange={(e) => setOverlap(Number(e.target.value))}>
          <option value={0}>{t("hooks.overlapNone")}</option>
          <option value={3600}>{t("hooks.overlapHour")}</option>
          <option value={86400}>{t("hooks.overlapDay")}</option>
        </select>
      </label>
      {rotate.error && <p className="mb-3 text-sm text-ember">{rotate.error.message}</p>}
      <button onClick={() => rotate.mutate()} disabled={rotate.isPending} className={btn.primary}>
        {t("hooks.rotate")}
      </button>
    </div>
  );
}

function Log({ env, id, admin }: { env: string; id: string; admin: boolean }) {
  const [failedOnly, setFailedOnly] = useState(false);
  const log = useInfiniteQuery({
    queryKey: ["webhookLog", env, id, failedOnly],
    queryFn: ({ pageParam }) => listWebhookDeliveries(env, id, failedOnly, pageParam),
    initialPageParam: undefined as string | undefined,
    getNextPageParam: (p) => p.next || undefined,
    refetchInterval: 10_000,
  });
  const items = log.data?.pages.flatMap((p) => p.items) ?? [];
  return (
    <div>
      <GlassCard className="!p-0">
        <div className="flex items-center gap-3 border-b border-pine/10 px-5 py-3.5">
          <h2 className="text-base font-semibold">{t("hooks.log")}</h2>
          <label className="ml-auto flex items-center gap-2 text-sm font-medium">
            <input type="checkbox" checked={failedOnly} onChange={(e) => setFailedOnly(e.target.checked)} /> {t("hooks.failedOnly")}
          </label>
        </div>
        {log.isPending ? (
          [0, 1, 2].map((i) => <RowSkeleton key={i} />)
        ) : items.length ? (
          items.map((d) => <Row key={d.id} env={env} hook={id} d={d} admin={admin} />)
        ) : (
          <p className="p-5 text-sm text-ink/80">{t("hooks.noDeliveries")}</p>
        )}
      </GlassCard>
      {log.hasNextPage && (
        <div className="mt-4 flex justify-center">
          <button onClick={() => log.fetchNextPage()} disabled={log.isFetchingNextPage} className={btn.secondary}>
            {t("hooks.more")}
          </button>
        </div>
      )}
    </div>
  );
}

function Row({ env, hook, d, admin }: { env: string; hook: string; d: WebhookDelivery; admin: boolean }) {
  const queries = useQueryClient();
  const replay = useMutation({
    mutationFn: () => replayWebhookEvent(env, hook, d.eventId),
    onSuccess: () => {
      toast.success(t("hooks.replayedToast"));
      return queries.invalidateQueries({ queryKey: ["webhookLog", env, hook] });
    },
    onError: (err) => toast.error(err.message),
  });
  const ok = d.outcome === "delivered";
  return (
    <div data-testid="delivery" className="flex items-center gap-4 border-b border-pine/10 px-5 py-3 last:border-0">
      <span className={`inline-flex w-12 shrink-0 justify-center rounded-full border px-2 py-0.5 text-[11px] font-semibold tabular-nums ${ok ? "border-pine/20 bg-pine/5 text-pine" : "border-ember/30 bg-ember/5 text-ember"}`}>
        {d.statusCode || "—"}
      </span>
      <div className="min-w-0 flex-1">
        <p className="truncate text-sm font-semibold text-ink">
          {d.eventType} {d.replay && <span data-testid="replayed" className="ml-1 rounded bg-mist px-1.5 text-[10px] font-semibold text-ink/70">{t("hooks.replayed")}</span>}
        </p>
        <p className="truncate text-xs text-ink/60">
          <code>{d.eventId}</code> · {t("hooks.attempt")} {d.attempt}
          {d.reason && <> · {d.reason}</>}
          {d.durationMs !== undefined && <> · {d.durationMs} ms</>}
        </p>
      </div>
      <span className="shrink-0 text-xs tabular-nums text-ink/60">{new Date(d.at).toLocaleString()}</span>
      {admin && (
        <button onClick={() => replay.mutate()} disabled={replay.isPending} className={btn.secondary} title={t("hooks.replay")}>
          <RotateCcw className="h-4 w-4" /> {t("hooks.replay")}
        </button>
      )}
    </div>
  );
}
