import type { Me } from "../api";
import { t } from "../i18n";

export default function Overview({ me }: { me: Me }) {
  return (
    <div className="max-w-3xl">
      <h1 className="mb-1 text-2xl font-semibold">{t("overview.welcome")}</h1>
      <p className="mb-8 text-ink/70">{t("overview.next")}</p>
      <section className="rounded-2xl border border-pine/10 bg-white p-6">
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
          <p className="text-sm text-ink/70">{t("overview.noRoles")}</p>
        )}
      </section>
    </div>
  );
}
