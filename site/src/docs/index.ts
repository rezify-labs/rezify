import aiAgents from "./ai-agents.md?raw";
import introduction from "./introduction.md?raw";
import quickStart from "./quick-start.md?raw";
import concepts from "./concepts.md?raw";
import sending from "./sending.md?raw";
import templates from "./templates.md?raw";
import preferences from "./preferences.md?raw";
import providers from "./providers.md?raw";
import clientAccess from "./client-access.md?raw";
import android from "./android-sdk.md?raw";
import web from "./web-sdk.md?raw";
import ios from "./ios-sdk.md?raw";
import crossPlatform from "./cross-platform.md?raw";
import vendorPush from "./android-vendor-push.md?raw";
import inbox from "./inbox.md?raw";
import webhooks from "./webhooks.md?raw";
import dashboard from "./dashboard.md?raw";
import security from "./security.md?raw";
import operations from "./operations.md?raw";
import apiReference from "./api-reference.md?raw";
import scaling from "./scaling.md?raw";

// unpublished: described ahead of release; the sidebar marks it and the page says so.
export type Doc = { slug: string; title: string; group: string; body: string; unpublished: boolean };

// The sidebar's order. Each page's title is its first "# " heading.
const pages: [string, string, string, boolean?][] = [
  ["AI agents", "ai-agents", aiAgents],
  ["Get started", "introduction", introduction],
  ["Get started", "quick-start", quickStart],
  ["Get started", "concepts", concepts],
  ["Send", "sending", sending],
  ["Send", "templates", templates],
  ["Send", "preferences", preferences],
  ["Send", "webhooks", webhooks],
  ["Connect", "providers", providers],
  ["Connect", "client-access", clientAccess],
  ["Connect", "android-sdk", android],
  ["Connect", "web-sdk", web],
  ["Connect", "ios-sdk", ios, true],
  ["Connect", "cross-platform", crossPlatform, true],
  ["Connect", "android-vendor-push", vendorPush, true],
  ["Connect", "inbox", inbox, true],
  ["Run", "dashboard", dashboard],
  ["Run", "security", security],
  ["Run", "operations", operations],
  ["Run", "scaling", scaling],
  ["Run", "api-reference", apiReference],
];

export const docs: Doc[] = pages.map(([group, slug, body, unpublished = false]) => ({
  group,
  slug,
  body,
  unpublished,
  title: body.match(/^# (.+)$/m)?.[1] ?? slug,
}));

// /docs opens the introduction; the AI agents page sits above it in the sidebar.
export const firstDoc = "introduction";
export const groups = [...new Set(docs.map((d) => d.group))];
