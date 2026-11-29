import { useEffect, useMemo, useState } from "react";
import { useNavigate, useParams, Link } from "react-router";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import { getTemplate, listTemplateVersions, renderPreview, saveTemplate, type Content, type Preview } from "../api";
import { t } from "../i18n";
import { useWorkspace } from "../workspace";
import { btn, GlassCard, input } from "../ui/Card";
import { Skeleton } from "../ui/Skeleton";
import { toast } from "../ui/toast";

const keyRE = /^[a-z0-9][a-z0-9_-]{0,63}$/;

function parseObject(s: string): Record<string, unknown> | null | undefined {
  if (!s.trim()) return undefined;
  try {
    const v = JSON.parse(s);
    return v && typeof v === "object" && !Array.isArray(v) ? v : null;
  } catch {
    return null;
  }
}

export default function TemplateEditor() {
  const { env } = useWorkspace();
  const { key: routeKey } = useParams();
  const isNew = routeKey === "new";
  const [version, setVersion] = useState(0);
  const tpl = useQuery({ queryKey: ["template", env?.id, routeKey, version], queryFn: () => getTemplate(env!.id, routeKey!, version), enabled: !!env && !isNew });
  if (!env) return null;
  if (!isNew && tpl.isPending) {
    return (
      <div className="grid gap-4 xl:grid-cols-[1fr_380px]">
        <GlassCard>
          <div className="space-y-4">
            <Skeleton className="h-6 w-48" />
            <Skeleton className="h-10 w-full" />
            <Skeleton className="h-24 w-full" />
          </div>
        </GlassCard>
        <GlassCard>
          <Skeleton className="h-40 w-full" />
        </GlassCard>
      </div>
    );
  }
  return <Editor key={`${routeKey}-${tpl.data?.version ?? 0}`} env={env.id} isNew={isNew} initialKey={isNew ? "" : routeKey!} initial={tpl.data?.content ?? {}} version={tpl.data?.version ?? 0} pick={setVersion} />;
}

function Editor({ env, isNew, initialKey, initial, version, pick }: { env: string; isNew: boolean; initialKey: string; initial: Content; version: number; pick: (v: number) => void }) {
  const navigate = useNavigate();
  const queries = useQueryClient();
  const [key, setKey] = useState(initialKey);
  const [c, setC] = useState<Content>(initial);
  const [data, setData] = useState<[string, string][]>(Object.entries(initial.data ?? {}));
  const [locale, setLocale] = useState("");
  const [newLocale, setNewLocale] = useState("");
  const [payload, setPayload] = useState('{\n  "order": { "id": 42 }\n}');
  const [subscriber, setSubscriber] = useState('{\n  "first_name": "Rina"\n}');
  const [busy, setBusy] = useState(false);
  const [dirty, setDirty] = useState(false);
  const versions = useQuery({ queryKey: ["templateVersions", env, initialKey], queryFn: () => listTemplateVersions(env, initialKey), enabled: !isNew });

  useEffect(() => setDirty(true), [c, data, key]);
  useEffect(() => setDirty(false), []);
  const choose = (v: number) => {
    if (!dirty || window.confirm(t("tpl.discard"))) pick(v);
  };
  const content: Content = useMemo(() => ({ ...c, data: data.length ? Object.fromEntries(data.filter(([k]) => k)) : undefined }), [c, data]);
  const p = parseObject(payload);
  const s = parseObject(subscriber);
  const preview = usePreview(env, content, p, s, locale);

  const field = (name: "title" | "body" | "imageUrl") => ({
    value: (locale ? c.localized?.[locale]?.[name] : c[name]) ?? "",
    onChange: (e: { target: { value: string } }) =>
      setC(locale ? { ...c, localized: { ...c.localized, [locale]: { ...c.localized?.[locale], [name]: e.target.value } } } : { ...c, [name]: e.target.value }),
  });

  async function save() {
    if (!keyRE.test(key)) return toast.error(t("tpl.keyHint"));
    setBusy(true);
    try {
      const v = await saveTemplate(env, key, content);
      toast.success(`${t("tpl.saved")} ${v}`);
      await queries.invalidateQueries({ queryKey: ["templates", env] });
      await queries.invalidateQueries({ queryKey: ["templateVersions", env, key] });
      await queries.invalidateQueries({ queryKey: ["template", env, key] });
      setDirty(false);
      if (isNew) navigate(`/templates/${key}`, { replace: true });
      else pick(0);
    } catch (err) {
      toast.error(err instanceof Error ? err.message : String(err));
    } finally {
      setBusy(false);
    }
  }

  return (
    <div>
      <Link to="/templates" className="text-sm font-semibold text-pine hover:underline">
        {t("tpl.back")}
      </Link>
      <div className="mb-6 mt-2 flex flex-wrap items-center justify-between gap-4">
        <h1 className="font-mono text-2xl font-semibold">{isNew ? t("tpl.new") : key}</h1>
        <button onClick={save} disabled={busy} className={btn.primary}>
          {busy ? t("common.saving") : t("common.save")}
        </button>
      </div>
      <div className="grid items-start gap-4 xl:grid-cols-[1fr_380px]">
        <div className="space-y-4">
          <GlassCard>
            {isNew && (
              <label className="mb-4 block text-sm font-semibold">
                {t("tpl.key")}
                <input className={`${input} font-mono`} autoFocus value={key} onChange={(e) => setKey(e.target.value)} />
                <span className="mt-1 block text-xs font-medium text-ink/80">{t("tpl.keyHint")}</span>
              </label>
            )}
            <div className="mb-4 flex flex-wrap items-center gap-2">
              <span className="text-sm font-semibold">{t("tpl.locales")}:</span>
              {["", ...Object.keys(c.localized ?? {})].map((l) => (
                <button key={l || "default"} onClick={() => setLocale(l)} className={`rounded-full px-3 py-1 text-xs font-semibold ${locale === l ? "bg-pine text-white" : "bg-white/60 text-pine hover:bg-white"}`}>
                  {l || t("tpl.default")}
                </button>
              ))}
              <input className="w-24 rounded-full border border-pine/20 bg-white/70 px-3 py-1 text-xs" placeholder="bn" value={newLocale} onChange={(e) => setNewLocale(e.target.value)} aria-label={t("tpl.localeCode")} />
              <button
                onClick={() => {
                  const l = newLocale.trim();
                  if (!l) return;
                  setC({ ...c, localized: { ...c.localized, [l]: c.localized?.[l] ?? {} } });
                  setLocale(l);
                  setNewLocale("");
                }}
                className="text-xs font-semibold text-pine hover:underline"
              >
                {t("tpl.addLocale")}
              </button>
            </div>
            <label className="mb-3 block text-sm font-semibold">
              {t("tpl.fieldTitle")}
              <input className={input} {...field("title")} />
            </label>
            <label className="mb-3 block text-sm font-semibold">
              {t("tpl.fieldBody")}
              <textarea className={input} rows={3} {...field("body")} />
            </label>
            <label className="block text-sm font-semibold">
              {t("tpl.fieldImage")}
              <input className={input} {...field("imageUrl")} />
            </label>
          </GlassCard>
          {!locale && (
            <GlassCard>
              <h2 className="mb-2 text-sm font-semibold">{t("tpl.data")}</h2>
              {data.map(([k, v], i) => (
                <div key={i} className="mb-2 flex gap-2">
                  <input className={`${input} !mt-0 font-mono`} placeholder="key" value={k} onChange={(e) => setData(data.map((d, j) => (j === i ? [e.target.value, d[1]] : d)))} />
                  <input className={`${input} !mt-0`} placeholder="value" value={v} onChange={(e) => setData(data.map((d, j) => (j === i ? [d[0], e.target.value] : d)))} />
                  <button onClick={() => setData(data.filter((_, j) => j !== i))} className={btn.danger} aria-label={t("common.remove")}>
                    ✕
                  </button>
                </div>
              ))}
              <button onClick={() => setData([...data, ["", ""]])} className="text-sm font-semibold text-pine hover:underline">
                {t("tpl.addData")}
              </button>
            </GlassCard>
          )}
        </div>
        <div className="space-y-4 xl:sticky xl:top-0">
          <GlassCard glow="from-ember to-orange-500">
            <h2 className="mb-3 text-sm font-semibold uppercase tracking-wider text-pine">{t("tpl.preview")}</h2>
            <div className="rounded-2xl bg-ink/90 p-3 shadow-inner">
              <div className="rounded-xl bg-white/95 p-3 shadow-lg">
                <div className="mb-1 flex items-center gap-2 text-[11px] font-semibold text-ink/70">
                  <img src={`${import.meta.env.BASE_URL}favicon.svg`} alt="" className="h-4 w-4" /> Rezify · now
                </div>
                {preview.error ? (
                  <p className="text-sm font-semibold text-ember">{preview.error}</p>
                ) : preview.data?.title || preview.data?.body ? (
                  <>
                    <p className="text-sm font-semibold text-ink">{preview.data.title}</p>
                    <p className="whitespace-pre-line text-sm text-ink/90">{preview.data.body}</p>
                    {preview.data.imageUrl && <p className="mt-1 truncate text-xs text-ink/70">🖼 {preview.data.imageUrl}</p>}
                  </>
                ) : (
                  <p className="text-sm text-ink/70">{t("tpl.previewEmpty")}</p>
                )}
              </div>
            </div>
          </GlassCard>
          <GlassCard>
            <h2 className="mb-2 text-sm font-semibold">{t("tpl.sample")}</h2>
            <label className="mb-3 block text-xs font-semibold">
              {t("tpl.samplePayload")}
              <textarea className={`${input} font-mono text-xs`} rows={4} value={payload} onChange={(e) => setPayload(e.target.value)} />
              {p === null && <span className="text-ember">{t("tpl.badJson")}</span>}
            </label>
            <label className="block text-xs font-semibold">
              {t("tpl.sampleSubscriber")}
              <textarea className={`${input} font-mono text-xs`} rows={3} value={subscriber} onChange={(e) => setSubscriber(e.target.value)} />
              {s === null && <span className="text-ember">{t("tpl.badJson")}</span>}
            </label>
          </GlassCard>
          {!isNew && (
            <GlassCard>
              <h2 className="mb-2 text-sm font-semibold">{t("tpl.versions")}</h2>
              <ul className="max-h-64 space-y-1 overflow-y-auto text-sm">
                {versions.data?.map((v) => (
                  <li key={v.version}>
                    <button onClick={() => choose(v.version)} className={`flex w-full justify-between rounded-lg px-2 py-1.5 font-semibold hover:bg-white/60 ${v.version === version ? "bg-white/70 text-pine" : ""}`}>
                      <span>v{v.version}</span>
                      <span className="text-xs text-ink/80">{new Date(v.createdAt).toLocaleString()}</span>
                    </button>
                  </li>
                ))}
              </ul>
            </GlassCard>
          )}
        </div>
      </div>
    </div>
  );
}

// usePreview renders on the server after typing pauses, so the preview matches a real send.
function usePreview(env: string, content: Content, payload: unknown, subscriber: unknown, locale: string) {
  const [state, setState] = useState<{ data?: Preview; error?: string }>({});
  const body = JSON.stringify({ content, payload: payload ?? undefined, subscriber: subscriber ?? undefined, locale: locale || undefined });
  useEffect(() => {
    const v = locale ? content.localized?.[locale] : content;
    if (!v?.title && !v?.body && !v?.imageUrl) return setState({});
    if (payload === null || subscriber === null) return setState({});
    let live = true;
    const id = setTimeout(() => {
      renderPreview(env, JSON.parse(body))
        .then((data) => live && setState({ data }))
        .catch((err: Error) => live && setState({ error: err.message }));
    }, 350);
    return () => {
      live = false;
      clearTimeout(id);
    };
    // body captures every input
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [body, env]);
  return state;
}
