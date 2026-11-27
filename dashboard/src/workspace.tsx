import { createContext, useContext, useEffect, useMemo, useState, type ReactNode } from "react";
import { useQuery } from "@tanstack/react-query";
import { getMe, listApps, type App, type Environment } from "./api";

// The app and environment every screen works in. The choice is remembered per browser
// (a convenience only: the server checks every call against the member's role).
type Workspace = {
  apps: App[];
  app?: App;
  env?: Environment;
  setApp: (id: string) => void;
  setKind: (kind: Environment["kind"]) => void;
  loading: boolean;
};

const Ctx = createContext<Workspace | null>(null);
const STORE = "rezify.workspace";

function remembered(): { app?: string; kind?: Environment["kind"] } {
  try {
    return JSON.parse(localStorage.getItem(STORE) ?? "{}");
  } catch {
    return {};
  }
}

export function WorkspaceProvider({ children }: { children: ReactNode }) {
  const apps = useQuery({ queryKey: ["apps"], queryFn: listApps });
  const [choice, setChoice] = useState(remembered);
  useEffect(() => {
    try {
      localStorage.setItem(STORE, JSON.stringify(choice));
    } catch {
      // not remembered
    }
  }, [choice]);
  const value = useMemo<Workspace>(() => {
    const list = apps.data ?? [];
    const app = list.find((a) => a.id === choice.app) ?? list[0];
    const kind = choice.kind ?? "development";
    const env = app?.environments?.find((e) => e.kind === kind) ?? app?.environments?.[0];
    return {
      apps: list,
      app,
      env,
      loading: apps.isPending,
      setApp: (id) => setChoice((c) => ({ ...c, app: id })),
      setKind: (k) => setChoice((c) => ({ ...c, kind: k })),
    };
  }, [apps.data, apps.isPending, choice]);
  return <Ctx.Provider value={value}>{children}</Ctx.Provider>;
}

export function useWorkspace(): Workspace {
  const w = useContext(Ctx);
  if (!w) throw new Error("useWorkspace outside WorkspaceProvider");
  return w;
}

const rank = { viewer: 1, editor: 2, admin: 3, owner: 4 } as const;
export type Level = keyof typeof rank;

// useCan reports whether the signed-in member holds at least a role on the current app.
// It only hides controls: the server checks every call.
export function useCan(level: Level): boolean {
  const { app } = useWorkspace();
  const me = useQuery({ queryKey: ["me"], queryFn: getMe });
  if (!me.data || !app) return false;
  if (me.data.owner) return true;
  const r = me.data.roles?.find((x) => x.appId === app.id)?.role.replace("ROLE_", "").toLowerCase() as Level | undefined;
  return !!r && rank[r] >= rank[level];
}
