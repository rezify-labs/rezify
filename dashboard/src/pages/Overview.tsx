import type { Me } from "../api";
import { t } from "../i18n";
import { Home } from "lucide-react";
import { PageHeader } from "../ui/PageHeader";

export default function Overview({ me }: { me: Me }) {
  return (
    <div>
      <PageHeader icon={Home} title={t("overview.welcome")} subtitle={t("overview.next")} />
      <section className="glass max-w-3xl p-6">
        <h2 className="mb-3 font-medium">{t("overview.roles")}</h2>
        {me.owner ? (
          <p className="text-sm">{t("shell.owner")}</p>
        ) : me.roles?.length ? (
          <ul className="text-sm">
            {me.roles.map((r) => (
              <li key={r.appId}>
                {r.appId}: {r.role}
              </li>
            ))}
          </ul>
        ) : (
          <p className="text-sm text-ink/90">{t("overview.noRoles")}</p>
        )}
      </section>
    </div>
  );
}
