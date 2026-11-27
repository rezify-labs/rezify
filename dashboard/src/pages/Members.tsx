import { useState, type FormEvent } from "react";
import { useInfiniteQuery, useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { Plus, UserCog } from "lucide-react";
import {
  allPages, ApiError, createMember, disableMember, getMe, listAppMembers, listMembers, removeRole, setRequireTotp, setRole, type AppMember, type Member, type Role,
} from "../api";
import { t, type Key } from "../i18n";
import { useCan, useWorkspace } from "../workspace";
import { PageHeader } from "../ui/PageHeader";
import { btn, GlassCard, input, Pill } from "../ui/Card";
import { Modal } from "../ui/Modal";
import { RowSkeleton } from "../ui/Skeleton";
import { toast } from "../ui/toast";

const roles: Role[] = ["ROLE_ADMIN", "ROLE_EDITOR", "ROLE_VIEWER"];
const roleLabel = (r: Role) => t(`members.role.${r}` as Key);

export default function Members() {
  const { app } = useWorkspace();
  const me = useQuery({ queryKey: ["me"], queryFn: getMe });
  const admin = useCan("admin");
  const owner = !!me.data?.owner;
  const [tab, setTab] = useState<"app" | "all">("app");
  if (!app || !me.data) return null;
  if (!admin) {
    return <p className="glass max-w-xl p-4 text-sm text-ink/90">{t("members.adminOnly")}</p>;
  }
  return (
    <div>
      <PageHeader icon={UserCog} title={t("members.title")} subtitle={`${app.name} · ${t("members.intro")}`}>
        {owner && (
          <div className="inline-flex h-9 items-center gap-0.5 rounded-lg border border-ink/10 bg-mist/70 p-0.5 text-[13px] font-semibold">
            {(["app", "all"] as const).map((x) => (
              <button key={x} onClick={() => setTab(x)} className={`flex h-full items-center rounded-md px-3 ${tab === x ? "bg-white text-ink shadow-[0_1px_2px_rgb(8_46_39/0.12)]" : "text-ink/60 hover:text-ink"}`}>
                {x === "app" ? t("members.tabApp") : t("members.tabAll")}
              </button>
            ))}
          </div>
        )}
      </PageHeader>
      {tab === "app" || !owner ? <AppMembers app={app.id} owner={owner} myId={me.data.memberId} /> : <Everyone myId={me.data.memberId} requireTotp={!!me.data.requireTotp} />}
    </div>
  );
}

function AppMembers({ app, owner, myId }: { app: string; owner: boolean; myId: string }) {
  const [adding, setAdding] = useState(false);
  const list = useInfiniteQuery({
    queryKey: ["appMembers", app],
    queryFn: ({ pageParam }) => listAppMembers(app, pageParam),
    initialPageParam: undefined as string | undefined,
    getNextPageParam: (p) => p.next || undefined,
  });
  const items = list.data?.pages.flatMap((p) => p.items) ?? [];
  return (
    <>
      <div className="mb-4 flex flex-wrap items-center gap-3">
        <p className="flex-1 text-sm text-ink/75">{t("members.roleHelp")}</p>
        {owner && (
          <button onClick={() => setAdding(true)} className={btn.primary}>
            <Plus className="h-4 w-4" /> {t("members.add")}
          </button>
        )}
      </div>
      <GlassCard className="!p-0">
        {list.isPending ? (
          [0, 1, 2].map((i) => <RowSkeleton key={i} />)
        ) : list.error instanceof ApiError && list.error.status === 403 ? (
          <p className="p-5 text-sm text-ink/80">{t("members.adminOnly")}</p>
        ) : items.length ? (
          items.map((m) => <AppMemberRow key={m.memberId} app={app} m={m} self={m.memberId === myId} />)
        ) : (
          <p className="p-5 text-sm text-ink/80">{t("members.none")}</p>
        )}
      </GlassCard>
      {list.hasNextPage && (
        <div className="mt-4 flex justify-center">
          <button onClick={() => list.fetchNextPage()} disabled={list.isFetchingNextPage} className={btn.secondary}>
            {t("hooks.more")}
          </button>
        </div>
      )}
      <Modal open={adding} onClose={() => setAdding(false)} title={t("members.addTitle")}>
        {adding && <AddToApp app={app} have={new Set(items.map((m) => m.memberId))} close={() => setAdding(false)} />}
      </Modal>
    </>
  );
}

function Who({ email, owner, disabled, totp, lastLoginAt }: { email: string; owner?: boolean; disabled?: boolean; totp?: boolean; lastLoginAt?: string }) {
  return (
    <div className="min-w-0 flex-1">
      <p className="flex items-center gap-2 truncate text-sm font-semibold text-ink">
        {email}
        {owner && <span className="rounded-full bg-pine/10 px-2 text-[11px] font-semibold text-pine">{t("members.owner")}</span>}
        {disabled && <span className="rounded-full bg-ink/10 px-2 text-[11px] font-semibold text-ink/70">{t("members.disabled")}</span>}
      </p>
      <p className="truncate text-xs text-ink/60">
        <Pill on={!!totp}>{t("members.totp")}</Pill> · {t("members.lastLogin")}: {lastLoginAt ? new Date(lastLoginAt).toLocaleString() : t("members.never")}
      </p>
    </div>
  );
}

function AppMemberRow({ app, m, self }: { app: string; m: AppMember; self: boolean }) {
  const queries = useQueryClient();
  const [sure, setSure] = useState(false);
  const refresh = () => Promise.all([queries.invalidateQueries({ queryKey: ["appMembers", app] }), queries.invalidateQueries({ queryKey: ["me"] })]);
  const change = useMutation({
    mutationFn: (r: Role) => setRole(app, m.memberId, r),
    onSuccess: () => {
      toast.success(t("members.roleToast"));
      return refresh();
    },
    onError: (err) => toast.error(err.message),
  });
  const remove = useMutation({
    mutationFn: () => removeRole(app, m.memberId),
    onSuccess: () => {
      toast.success(t("members.removedToast"));
      return refresh();
    },
    onError: (err) => toast.error(err.message),
  });
  return (
    <div data-testid="app-member" className="flex flex-wrap items-center gap-4 border-b border-pine/10 px-5 py-3 last:border-0">
      <Who email={m.email} owner={m.owner} disabled={m.disabled} totp={m.totpEnabled} lastLoginAt={m.lastLoginAt} />
      <select
        aria-label={`${t("members.role")}: ${m.email}`}
        className="rounded-lg border border-ink/10 bg-white px-2 py-1.5 text-sm font-semibold"
        value={m.role}
        disabled={change.isPending || self}
        onChange={(e) => change.mutate(e.target.value as Role)}
      >
        {roles.map((r) => (
          <option key={r} value={r}>
            {roleLabel(r)}
          </option>
        ))}
      </select>
      {!self && (
        <button
          onClick={() => (sure ? remove.mutate() : setSure(true))}
          onBlur={() => setSure(false)}
          disabled={remove.isPending}
          className={sure ? "rounded-lg bg-ember px-3 py-2 text-sm font-semibold text-white" : btn.danger}
        >
          {sure ? t("members.removeConfirm") : t("members.remove")}
        </button>
      )}
    </div>
  );
}

function AddToApp({ app, have, close }: { app: string; have: Set<string>; close: () => void }) {
  const queries = useQueryClient();
  const all = useQuery({ queryKey: ["members"], queryFn: () => allPages((next) => listMembers(next), 10) });
  const choices = (all.data?.items ?? []).filter((m) => !m.owner && !m.disabled && !have.has(m.id));
  const [member, setMember] = useState("");
  const [role, setR] = useState<Role>("ROLE_VIEWER");
  const add = useMutation({
    mutationFn: () => setRole(app, member, role),
    onSuccess: async () => {
      toast.success(t("members.roleToast"));
      await queries.invalidateQueries({ queryKey: ["appMembers", app] });
      close();
    },
  });
  function submit(e: FormEvent) {
    e.preventDefault();
    add.mutate();
  }
  return (
    <form onSubmit={submit} className="mt-4">
      <label className="mb-4 block text-sm font-medium">
        {t("members.pick")}
        <select className={input} required value={member} onChange={(e) => setMember(e.target.value)}>
          <option value="" disabled>
            {all.isPending ? "…" : "—"}
          </option>
          {choices.map((m) => (
            <option key={m.id} value={m.id}>
              {m.email}
            </option>
          ))}
        </select>
      </label>
      <label className="mb-4 block text-sm font-medium">
        {t("members.role")}
        <select className={input} value={role} onChange={(e) => setR(e.target.value as Role)}>
          {roles.map((r) => (
            <option key={r} value={r}>
              {roleLabel(r)}
            </option>
          ))}
        </select>
      </label>
      {add.error && <p className="mb-3 text-sm text-ember">{add.error.message}</p>}
      <button disabled={!member || add.isPending} className={btn.primary}>
        {t("members.add")}
      </button>
    </form>
  );
}

function Everyone({ myId, requireTotp }: { myId: string; requireTotp: boolean }) {
  const queries = useQueryClient();
  const [creating, setCreating] = useState(false);
  const list = useInfiniteQuery({
    queryKey: ["members"],
    queryFn: ({ pageParam }) => listMembers(pageParam),
    initialPageParam: undefined as string | undefined,
    getNextPageParam: (p) => p.next || undefined,
  });
  const totp = useMutation({
    mutationFn: (v: boolean) => setRequireTotp(v),
    onSuccess: () => {
      toast.success(t("members.settingToast"));
      return queries.invalidateQueries({ queryKey: ["me"] });
    },
    onError: (err) => toast.error(err.message),
  });
  const items = list.data?.pages.flatMap((p) => p.items) ?? [];
  return (
    <>
      <GlassCard className="mb-4">
        <label className="flex items-start gap-3 text-sm">
          <input type="checkbox" className="mt-1" checked={requireTotp} disabled={totp.isPending} onChange={(e) => totp.mutate(e.target.checked)} />
          <span>
            <span className="font-semibold">{t("members.requireTotp")}</span>
            <span className="block text-xs text-ink/75">{t("members.requireTotpHint")}</span>
          </span>
        </label>
      </GlassCard>
      <div className="mb-4 flex justify-end">
        <button onClick={() => setCreating(true)} className={btn.primary}>
          <Plus className="h-4 w-4" /> {t("members.new")}
        </button>
      </div>
      <GlassCard className="!p-0">
        {list.isPending ? [0, 1, 2].map((i) => <RowSkeleton key={i} />) : items.map((m) => <MemberRow key={m.id} m={m} self={m.id === myId} />)}
      </GlassCard>
      {list.hasNextPage && (
        <div className="mt-4 flex justify-center">
          <button onClick={() => list.fetchNextPage()} disabled={list.isFetchingNextPage} className={btn.secondary}>
            {t("hooks.more")}
          </button>
        </div>
      )}
      <Modal open={creating} onClose={() => setCreating(false)} title={t("members.newTitle")}>
        {creating && <NewMember close={() => setCreating(false)} />}
      </Modal>
    </>
  );
}

function MemberRow({ m, self }: { m: Member; self: boolean }) {
  const queries = useQueryClient();
  const [sure, setSure] = useState(false);
  const disable = useMutation({
    mutationFn: () => disableMember(m.id),
    onSuccess: () => {
      toast.success(t("members.disabledToast"));
      return queries.invalidateQueries({ queryKey: ["members"] });
    },
    onError: (err) => toast.error(err.message),
  });
  return (
    <div data-testid="member" className="flex items-center gap-4 border-b border-pine/10 px-5 py-3 last:border-0">
      <Who email={m.email} owner={m.owner} disabled={m.disabled} totp={m.totpEnabled} lastLoginAt={m.lastLoginAt} />
      {!m.disabled && !self && (
        <button
          onClick={() => (sure ? disable.mutate() : setSure(true))}
          onBlur={() => setSure(false)}
          disabled={disable.isPending}
          className={sure ? "rounded-lg bg-ember px-3 py-2 text-sm font-semibold text-white" : btn.danger}
        >
          {sure ? t("members.disableConfirm") : t("members.disable")}
        </button>
      )}
    </div>
  );
}

function NewMember({ close }: { close: () => void }) {
  const queries = useQueryClient();
  const [email, setEmail] = useState("");
  const [password, setPassword] = useState("");
  const [owner, setOwner] = useState(false);
  const create = useMutation({
    mutationFn: () => createMember(email, password, owner),
    onSuccess: async () => {
      toast.success(t("members.createdToast"));
      await queries.invalidateQueries({ queryKey: ["members"] });
      close();
    },
  });
  function submit(e: FormEvent) {
    e.preventDefault();
    create.mutate();
  }
  return (
    <form onSubmit={submit} className="mt-4">
      <label className="mb-4 block text-sm font-medium">
        {t("members.email")}
        <input className={input} type="email" required autoFocus value={email} onChange={(e) => setEmail(e.target.value)} />
      </label>
      <label className="mb-4 block text-sm font-medium">
        {t("members.password")}
        <input className={input} type="password" required minLength={12} autoComplete="new-password" value={password} onChange={(e) => setPassword(e.target.value)} />
        <span className="mt-1 block text-xs font-normal text-ink/80">{t("members.passwordHint")}</span>
      </label>
      <label className="mb-4 flex items-center gap-2 text-sm font-medium">
        <input type="checkbox" checked={owner} onChange={(e) => setOwner(e.target.checked)} /> {t("members.makeOwner")}
      </label>
      {create.error && <p className="mb-3 text-sm text-ember">{create.error.message}</p>}
      <button disabled={create.isPending} className={btn.primary}>
        {t("members.create")}
      </button>
    </form>
  );
}
