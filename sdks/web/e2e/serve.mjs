// Static server for the Playwright page: serves sdks/web (dist/ and e2e/site/) on localhost,
// a secure context, so service workers and push work.
import { createReadStream, existsSync, statSync } from "node:fs";
import { createServer } from "node:http";
import { extname, join, normalize, resolve } from "node:path";

const root = resolve(new URL("..", import.meta.url).pathname);
const port = Number(process.env.PORT ?? 4321);
const types = { ".html": "text/html", ".js": "text/javascript", ".mjs": "text/javascript", ".map": "application/json" };

createServer((req, res) => {
  const path = new URL(req.url ?? "/", "http://x").pathname;
  const rel = path === "/" ? "e2e/site/index.html" : path === "/rezify-sw.js" ? "e2e/site/rezify-sw.js" : path.slice(1);
  const file = normalize(join(root, rel));
  if (!file.startsWith(root) || !existsSync(file) || !statSync(file).isFile()) {
    res.writeHead(404).end();
    return;
  }
  // The inbox page has a strict policy: the element must need no 'unsafe-inline'.
  const api = process.env.REZIFY_IT_URL ?? "";
  if (rel.endsWith("inbox.html")) res.setHeader("Content-Security-Policy", `default-src 'none'; script-src 'self'; connect-src ${api}`);
  res.writeHead(200, { "Content-Type": types[extname(file)] ?? "application/octet-stream", "Service-Worker-Allowed": "/" });
  createReadStream(file).pipe(res);
}).listen(port, "127.0.0.1");
