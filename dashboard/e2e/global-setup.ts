import { readFileSync, writeFileSync } from "node:fs";
import { execFileSync } from "node:child_process";
import { createServer } from "node:http";
import { join } from "node:path";
import { ApiSession, PASSWORD, STATE, type Users } from "./helpers";

// Seeds one member per role on the app stack.sh created, and starts the webhook
// receiver the webhook tests point endpoints at (200 on /ok, 500 on anything else).
export default async function globalSetup() {
  const ownerPassword = readFileSync(join(STATE, "owner_password"), "utf8").trim();
  const owner = await ApiSession.login("owner@e2e.test", ownerPassword);
  const { apps } = await owner.call<{ apps: { id: string; environments: { id: string; kind: string }[] }[] }>("GET", "/v1/dashboard/apps");
  const app = apps[0];
  const dev = app.environments.find((e) => e.kind === "development")!;
  const u: Partial<Users> = { owner: "owner@e2e.test", ownerPassword, appId: app.id, devEnv: dev.id };
  for (const role of ["admin", "editor", "viewer"] as const) {
    const email = `${role}@e2e.test`;
    const { memberId } = await owner.call<{ memberId: string }>("POST", "/v1/dashboard/members", { email, password: PASSWORD });
    await owner.call("PUT", `/v1/dashboard/apps/${app.id}/members/${memberId}`, { role: `ROLE_${role.toUpperCase()}` });
    u[role] = email;
  }
  writeFileSync(join(STATE, "users.json"), JSON.stringify(u));

  const receiver = createServer((req, res) => {
    req.resume();
    res.statusCode = req.url === "/ok" ? 200 : 500;
    res.end();
  });
  await new Promise<void>((done) => receiver.listen(8091, "127.0.0.1", done));
  return async () => {
    await new Promise<void>((done) => receiver.close(() => done()));
    // stack.sh removes it too; this covers a server that was killed outright.
    try {
      execFileSync("docker", ["rm", "-f", "rezify-e2e-pg"], { stdio: "ignore" });
    } catch {
      // already gone
    }
  };
}
