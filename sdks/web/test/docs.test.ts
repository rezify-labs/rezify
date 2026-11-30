import { readFileSync } from "node:fs";
import { fileURLToPath } from "node:url";
import ts from "typescript";
import { expect, it } from "vitest";

const at = (p: string) => fileURLToPath(new URL(p, import.meta.url));

// What an example takes from the reader's app.
const APP = {
  rezify: 'import("@rezify-labs/web").Rezify',
  inbox: 'import("@rezify-labs/web/inbox-element").RezifyInboxElement',
  InboxItem: "",
  user: "{ id: string }",
  hashFromYourBackend: "string",
  hashFromBackend: "string",
  router: "{ push(u: string): void }",
  button: "HTMLButtonElement",
  id1: "string",
  id2: "string",
  showBadge: "(n: number) => void",
  reloadFirstPage: "() => void",
};

it("the inbox examples in the documentation compile", () => {
  const md = readFileSync(at("../../../site/src/docs/inbox.md"), "utf8");
  const examples = [...md.matchAll(/```ts\n([\s\S]*?)```/g)].map((m) => m[1]!);
  expect(examples.length).toBeGreaterThanOrEqual(3);
  const files = new Map<string, string>();
  examples.forEach((code, i) => {
    const need = Object.entries(APP).filter(([n]) => new RegExp(`\\b${n}\\b`).test(code) && !new RegExp(`(const|import \\{[^}]*)\\s*\\b${n}\\b`).test(code));
    const head = need.map(([n, t]) => (t ? `declare const ${n}: ${t};` : `import type { ${n} } from "@rezify-labs/web";`));
    files.set(at(`./doc-example-${i}.ts`), `${head.join("\n")}\n${code}\nexport {};`);
  });
  const options: ts.CompilerOptions = {
    target: ts.ScriptTarget.ES2022,
    module: ts.ModuleKind.ES2022,
    moduleResolution: ts.ModuleResolutionKind.Bundler,
    lib: ["lib.es2022.d.ts", "lib.dom.d.ts", "lib.dom.iterable.d.ts"],
    types: [],
    strict: true,
    noEmit: true,
    skipLibCheck: true,
    baseUrl: at("../"),
    paths: { "@rezify-labs/web": ["src/index.ts"], "@rezify-labs/web/inbox-element": ["src/inbox-element.ts"] },
  };
  const host = ts.createCompilerHost(options);
  const { readFile, fileExists, getSourceFile } = host;
  host.readFile = (f) => files.get(f) ?? readFile(f);
  host.fileExists = (f) => files.has(f) || fileExists(f);
  host.getSourceFile = (f, v, ...rest) => (files.has(f) ? ts.createSourceFile(f, files.get(f)!, v) : getSourceFile(f, v, ...rest));
  const problems = ts.getPreEmitDiagnostics(ts.createProgram([...files.keys()], options, host));
  expect(problems.map((d) => `${d.file?.fileName.split("/").pop()}: ${ts.flattenDiagnosticMessageText(d.messageText, "\n")}`)).toEqual([]);
}, 60_000);
