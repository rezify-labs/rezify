import { useEffect } from "react";
import { Link } from "react-router";
import {
  Activity, ArrowRight, BadgeCheck, Bell, Building2, CheckCircle2, Code2, Database, FileText, Fingerprint, Gauge, Globe2, Handshake, KeyRound, Layers,
  LifeBuoy, LockKeyhole, Rocket, Server, ShieldCheck, SlidersHorizontal, Smartphone, Store, UserCheck, Users, Webhook, type LucideIcon,
} from "lucide-react";
import { GlassCard, IconBox, InkPanel, Eyebrow, btn } from "../components/Card";
import { ProviderLogo, providers } from "../components/Logos";
import { contactHref, DASHBOARD_URL } from "../config";

export default function Home() {
  useEffect(() => {
    document.title = "Rezify · Self-hosted notification platform";
  }, []);
  return (
    <>
      <Hero />
      <ProviderStrip />
      <Numbers />
      <Features />
      <How />
      <Security />
      <Business />
      <Contact />
    </>
  );
}

function Section({ id, eyebrow, title, intro, children }: { id?: string; eyebrow: string; title: string; intro?: string; children: React.ReactNode }) {
  return (
    <section id={id} className="mx-auto max-w-6xl px-5 pt-24">
      <div className="max-w-2xl">
        <Eyebrow>{eyebrow}</Eyebrow>
        <h2 className="mt-4 text-3xl font-semibold tracking-tight sm:text-[2.1rem] sm:leading-tight">{title}</h2>
        {intro && <p className="mt-3 text-base leading-7 text-ink/70">{intro}</p>}
      </div>
      <div className="mt-10">{children}</div>
    </section>
  );
}

function Hero() {
  return (
    <section className="mx-auto grid max-w-6xl items-center gap-12 px-5 pt-14 sm:pt-20 lg:grid-cols-[minmax(0,1.05fr)_minmax(0,1fr)]">
      <div className="animate-rise">
        <Eyebrow>Self-hosted notification platform</Eyebrow>
        <h1 className="mt-5 text-4xl font-semibold leading-[1.1] tracking-tight sm:text-5xl">
          Every push, from every app, <span className="text-pine">on your own servers.</span>
        </h1>
        <p className="mt-5 max-w-xl text-lg leading-8 text-ink/70">
          Rezify sends push notifications to Android, iPhone and the web for all your apps and backend services, through one API and one dashboard. Your data and your users stay in your infrastructure.
        </p>
        <div className="mt-8 flex flex-wrap gap-3">
          <a href={contactHref("Rezify demo")} className={btn.primary}>
            Book a demo <ArrowRight className="h-4 w-4" />
          </a>
          <Link to="/docs" className={btn.secondary}>Read the docs</Link>
        </div>
        <ul className="mt-8 grid max-w-lg gap-2 text-sm text-ink/70 sm:grid-cols-2">
          {["No per-message fees", "9 push providers built in", "Multi-app, dev and production", "Approvals for production sends"].map((t) => (
            <li key={t} className="flex items-center gap-2">
              <CheckCircle2 className="h-4 w-4 shrink-0 text-pine" /> {t}
            </li>
          ))}
        </ul>
      </div>
      <div className="animate-rise [animation-delay:120ms]">
        <ProductPreview />
      </div>
    </section>
  );
}

// A still of the dashboard's notification list, drawn with the same components.
function ProductPreview() {
  const rows: [string, string, string, number, number, number, number][] = [
    ["Order #4821 shipped", "Transactional · orders", "Delivered", 1, 0, 0, 1],
    ["Weekend sale: 20% off", "Everyone · marketing", "Delivered", 48210, 37, 1204, 9310],
    ["New sign-in to your account", "Transactional · critical", "Delivered", 2, 0, 0, 1],
    ["Your OTP is ready", "Transactional · auth", "Delivered", 1, 0, 0, 0],
  ];
  return (
    <div className="relative">
      <div aria-hidden="true" className="absolute -inset-6 -z-10 rounded-[2rem] bg-gradient-to-br from-teal-300/25 via-transparent to-pine/15 blur-2xl" />
      <GlassCard className="!p-0">
        <div className="flex items-center gap-2 border-b border-pine/10 px-4 py-3">
          <span className="h-2.5 w-2.5 rounded-full bg-ink/15" />
          <span className="h-2.5 w-2.5 rounded-full bg-ink/15" />
          <span className="h-2.5 w-2.5 rounded-full bg-ink/15" />
          <span className="ml-3 flex items-center gap-1.5 text-xs font-semibold text-ink/60">
            <Bell className="h-3.5 w-3.5 text-pine" /> Notifications
          </span>
          <span className="ml-auto inline-flex items-center gap-1.5 rounded-md border border-pine/15 bg-white px-2 py-0.5 text-[11px] font-semibold text-pine">
            <span className="h-1.5 w-1.5 rounded-full bg-emerald-500" /> Production
          </span>
        </div>
        <div className="grid grid-cols-[minmax(0,1fr)_repeat(3,3.4rem)] gap-2 border-b border-pine/10 px-4 py-2 text-[10px] font-semibold uppercase tracking-wide text-ink/45 sm:grid-cols-[minmax(0,1fr)_repeat(4,3.6rem)]">
          <span>Notification</span>
          <span className="text-right">Sent</span>
          <span className="text-right">Failed</span>
          <span className="hidden text-right sm:block">Skipped</span>
          <span className="text-right">Opened</span>
        </div>
        {rows.map(([title, sub, , sent, failed, skipped, opened]) => (
          <div key={title} className="grid grid-cols-[minmax(0,1fr)_repeat(3,3.4rem)] items-center gap-2 border-b border-pine/10 px-4 py-3 last:border-0 sm:grid-cols-[minmax(0,1fr)_repeat(4,3.6rem)]">
            <div className="min-w-0">
              <p className="truncate text-[13px] font-semibold">{title}</p>
              <p className="truncate text-[11px] text-ink/55">{sub}</p>
            </div>
            <Num v={sent} cls="text-pine" />
            <Num v={failed} cls="text-ember" />
            <span className="hidden sm:block"><Num v={skipped} cls="text-ink/70" /></span>
            <Num v={opened} cls="text-teal-700" />
          </div>
        ))}
      </GlassCard>
      <GlassCard className="absolute -bottom-8 -left-3 hidden w-60 !p-3.5 sm:flex">
        <div className="flex items-start gap-3">
          <img src="/favicon.svg" alt="" className="h-8 w-8 rounded-lg" />
          <div className="min-w-0">
            <p className="text-[11px] font-semibold text-ink/50">Rezify · now</p>
            <p className="truncate text-[13px] font-semibold">Order #4821 shipped</p>
            <p className="truncate text-xs text-ink/65">Hi Reza, 3 items on the way</p>
          </div>
        </div>
      </GlassCard>
    </div>
  );
}

function Num({ v, cls }: { v: number; cls: string }) {
  return <span className={`block text-right text-[13px] tabular-nums ${v ? `font-semibold ${cls}` : "text-ink/30"}`}>{v.toLocaleString("en-US")}</span>;
}

function ProviderStrip() {
  return (
    <section className="mx-auto max-w-6xl px-5 pt-24">
      <p className="text-center text-xs font-semibold uppercase tracking-wide text-ink/50">Delivers through every major push service</p>
      <div className="mt-5 flex flex-wrap items-center justify-center gap-2.5">
        {providers.map((p) => (
          <span key={p.id} title={p.note} className="inline-flex items-center gap-2 rounded-lg border border-pine/[0.12] bg-white/75 px-3 py-2 text-[13px] font-semibold text-ink/80 backdrop-blur-xl">
            <ProviderLogo id={p.id} className="h-4 w-4" /> {p.name.replace(" Cloud Messaging", "").replace(" Push Notification service", " Push")}
          </span>
        ))}
      </div>
    </section>
  );
}

function Numbers() {
  const stats: [string, string][] = [
    ["16,000+", "phones a second in a 50,000-phone broadcast, on one machine"],
    ["9", "push services: Google, Apple, browsers and the Android vendors"],
    ["4", "protocols on one port: REST, gRPC, gRPC-Web and Connect"],
    ["0", "per-message fees: you run it, you own the costs"],
  ];
  return (
    <section className="mx-auto max-w-6xl px-5 pt-16">
      <InkPanel className="grid gap-px p-0 sm:grid-cols-2 lg:grid-cols-4">
        {stats.map(([n, label]) => (
          <div key={n} className="p-6 sm:p-7">
            <p className="text-3xl font-semibold tracking-tight text-white">{n}</p>
            <p className="mt-2 text-sm leading-6 text-mist/65">{label}</p>
          </div>
        ))}
      </InkPanel>
    </section>
  );
}

const features: { icon: LucideIcon; title: string; text: string }[] = [
  { icon: Smartphone, title: "Every push service", text: "FCM, APNs, Web Push, Huawei, Xiaomi, OPPO, vivo, Honor and UnifiedPush. A phone with several identities gets each notification once, through the best one, with fallback." },
  { icon: FileText, title: "Templates and workflows", text: "Versioned templates with tags, sections and filters, in many languages (Bangla included). Workflows set the category, the lane and whether a message is critical." },
  { icon: SlidersHorizontal, title: "Preferences and caps", text: "Users turn categories off. Frequency caps keep marketing in check. Quiet hours hold bulk sends until morning in each user's own timezone." },
  { icon: BadgeCheck, title: "Critical sends", text: "One-time codes and security alerts are marked critical: they skip opt-outs and caps, travel in the transactional lane and are never held." },
  { icon: UserCheck, title: "Approvals for production", text: "A production send from the dashboard waits for a second team member to approve it. Nobody blasts every customer by mistake." },
  { icon: Activity, title: "Delivery and open analytics", text: "Sent, failed, skipped and opened for every notification, a delivery chart per environment, and the problems worth fixing, by provider." },
  { icon: Webhook, title: "Signed webhooks", text: "Your backend hears about acceptance, deliveries, failures, opens and dead tokens, signed with HMAC, retried for a day, with a log and replay." },
  { icon: Layers, title: "Many apps, one install", text: "Each app has development and production environments. Services call the API with scoped keys; test keys never reach production." },
  { icon: Code2, title: "SDKs for your apps", text: "Android and Web SDKs register devices, tie them to signed-in users, report opens and manage preferences. iOS is next." },
];

function Features() {
  return (
    <Section
      id="features"
      eyebrow="Features"
      title="Everything a product team needs to reach its users"
      intro="One platform for every app and service you run, from a single OTP to a broadcast to your whole user base."
    >
      <div className="grid grid-cols-1 gap-4 md:grid-cols-2 lg:grid-cols-3">
        {features.map((f) => (
          <GlassCard key={f.title}>
            <IconBox><f.icon className="h-5 w-5" strokeWidth={1.75} /></IconBox>
            <h3 className="mt-4 text-base font-semibold">{f.title}</h3>
            <p className="mt-1.5 text-sm leading-6 text-ink/70">{f.text}</p>
          </GlassCard>
        ))}
      </div>
    </Section>
  );
}

function How() {
  const steps: { icon: LucideIcon; title: string; text: string }[] = [
    { icon: Server, title: "Install on your servers", text: "One binary or container, with PostgreSQL and Redis. Run every role on one machine, or split API, planners and workers as you grow." },
    { icon: KeyRound, title: "Connect your apps", text: "Create an app, upload each push service's credential in the dashboard, and issue scoped API keys for your backend services." },
    { icon: Rocket, title: "Send from your backend", text: "Call one endpoint with a list of users or everyone. Rezify plans, renders, respects preferences and delivers to every device." },
  ];
  return (
    <Section id="how" eyebrow="How it works" title="Live in an afternoon" intro="Rezify fits next to the systems you already run. Your backend keeps owning users; Rezify owns delivery.">
      <div className="grid gap-6 lg:grid-cols-[minmax(0,1fr)_minmax(0,1.1fr)]">
        <ol className="space-y-4">
          {steps.map((s, i) => (
            <li key={s.title}>
              <GlassCard className="!flex-row gap-4">
                <div className="flex flex-col items-center">
                  <span className="grid h-9 w-9 place-items-center rounded-full bg-ink text-sm font-semibold text-white">{i + 1}</span>
                </div>
                <div>
                  <h3 className="flex items-center gap-2 text-base font-semibold"><s.icon className="h-4 w-4 text-pine" /> {s.title}</h3>
                  <p className="mt-1 text-sm leading-6 text-ink/70">{s.text}</p>
                </div>
              </GlassCard>
            </li>
          ))}
        </ol>
        <InkPanel className="p-5 sm:p-6">
          <div className="flex items-center gap-2 text-xs font-semibold text-mist/60">
            <span className="rounded-md border border-white/10 bg-white/[0.06] px-2 py-0.5 text-emerald-200">POST</span>
            /v1/environments/{"{env}"}/notifications
          </div>
          <pre className="mt-4 overflow-x-auto font-mono text-[12.5px] leading-6 text-mist/90">
{`curl -X POST "$REZIFY/v1/environments/$ENV/notifications" \\
  -H "Authorization: Bearer $REZIFY_KEY" \\
  -H "Content-Type: application/json" \\
  -d '{
    "audience": {"subscribers": {"externalIds": ["u-123"]}},
    "workflow": "order-shipped",
    "payload": {"order_id": "4821", "items": 3}
  }'`}
          </pre>
          <div className="mt-5 rounded-lg border border-white/10 bg-white/[0.04] p-3 font-mono text-[12px] leading-5 text-emerald-200/90">
            {`{"notification": {"id": "0193…", "status": "PLANNED", "lane": "LANE_TRANSACTIONAL"}}`}
          </div>
          <p className="mt-5 text-sm text-mist/65">
            The same call works over gRPC and Connect. Retries are safe with an idempotency key.{" "}
            <Link to="/docs/sending" className="font-semibold text-emerald-200 hover:text-white">See the sending guide →</Link>
          </p>
        </InkPanel>
      </div>
    </Section>
  );
}

function Security() {
  const items: { icon: LucideIcon; title: string; text: string }[] = [
    { icon: LockKeyhole, title: "Envelope encryption", text: "Provider credentials, webhook secrets and TOTP secrets are sealed with AES-256-GCM under versioned master keys, with online rotation." },
    { icon: Database, title: "Tenant isolation in the database", text: "Every row carries its environment, enforced by PostgreSQL row-level security. Rezify runs as a role that owns nothing." },
    { icon: KeyRound, title: "Scoped keys", text: "Keys are stored as hashes, carry only the scopes they need, and test keys cannot touch production." },
    { icon: Fingerprint, title: "Verified users", text: "Apps prove who their user is with an HMAC from your backend, so nobody can register a phone as someone else." },
    { icon: ShieldCheck, title: "Hardened dashboard", text: "Argon2id passwords, TOTP for every member, secure session cookies with CSRF tokens, and a role check on every call." },
    { icon: Gauge, title: "Rate limits and audit", text: "Limits per address, per key and per device; an append-only audit log of every sensitive change." },
  ];
  return (
    <section id="security" className="mx-auto max-w-6xl px-5 pt-24">
      <InkPanel className="p-6 sm:p-10">
        <div className="max-w-2xl">
          <Eyebrow dark>Security</Eyebrow>
          <h2 className="mt-4 text-3xl font-semibold tracking-tight text-white">Built for teams that answer to auditors</h2>
          <p className="mt-3 text-base leading-7 text-mist/70">Notifications touch your users' phones and your providers' keys. Rezify treats both as secrets from the first line of code.</p>
        </div>
        <div className="mt-10 grid gap-x-8 gap-y-7 sm:grid-cols-2 lg:grid-cols-3">
          {items.map((it) => (
            <div key={it.title} className="flex gap-3.5">
              <IconBox dark><it.icon className="h-5 w-5" strokeWidth={1.75} /></IconBox>
              <div>
                <h3 className="text-sm font-semibold text-white">{it.title}</h3>
                <p className="mt-1 text-sm leading-6 text-mist/65">{it.text}</p>
              </div>
            </div>
          ))}
        </div>
        <Link to="/docs/security" className={`${btn.ghostDark} mt-10`}>
          Read the security model <ArrowRight className="h-4 w-4" />
        </Link>
      </InkPanel>
    </section>
  );
}

function Business() {
  const who: { icon: LucideIcon; title: string; text: string }[] = [
    { icon: Store, title: "Product companies", text: "E-commerce, fintech, media and ride-hailing teams that send millions of pushes and want delivery they can see and control." },
    { icon: Building2, title: "Enterprises and banks", text: "Organisations whose user data must stay on their own servers, in their own country, under their own security policy." },
    { icon: Users, title: "Agencies", text: "Studios that build apps for many clients: one install, one app per client, each with its own keys, members and credentials." },
  ];
  const why = [
    "Your users' data and devices never leave your infrastructure",
    "No per-message or per-user fees, however large you grow",
    "Works where FCM struggles: Huawei, Xiaomi, OPPO and vivo phones",
    "Bangla and other languages in every template",
    "Approvals, audit logs and roles for regulated teams",
    "Scales from one machine to separate API, planner and worker fleets",
  ];
  const offers: { icon: LucideIcon; title: string; text: string; points: string[] }[] = [
    { icon: KeyRound, title: "Self-hosted license", text: "Run Rezify on your own servers or cloud account.", points: ["The full platform and SDKs", "Updates and security releases", "Setup guide and documentation"] },
    { icon: Handshake, title: "Managed setup", text: "We install, configure and hand over a production-ready Rezify.", points: ["Installation on your infrastructure", "Provider setup: Firebase, Apple, Huawei and more", "Load test and go-live checklist"] },
    { icon: LifeBuoy, title: "Support plans", text: "A team that knows Rezify inside out, when you need it.", points: ["Priority help by email and chat", "Upgrade assistance", "Integration and SDK guidance"] },
  ];
  return (
    <Section
      id="business"
      eyebrow="For business"
      title="A notification platform you own, with a team behind it"
      intro="Rezify is built in Bangladesh for product teams everywhere. Run it yourself, or let us set it up and support it for you."
    >
      <div className="grid gap-4 md:grid-cols-3">
        {who.map((w) => (
          <GlassCard key={w.title}>
            <IconBox><w.icon className="h-5 w-5" strokeWidth={1.75} /></IconBox>
            <h3 className="mt-4 text-base font-semibold">{w.title}</h3>
            <p className="mt-1.5 text-sm leading-6 text-ink/70">{w.text}</p>
          </GlassCard>
        ))}
      </div>

      <GlassCard className="mt-4 !p-6 sm:!p-8">
        <div className="grid gap-8 lg:grid-cols-[minmax(0,0.9fr)_minmax(0,1.1fr)]">
          <div>
            <h3 className="text-xl font-semibold tracking-tight">Why teams choose self-hosted</h3>
            <p className="mt-2 text-sm leading-6 text-ink/70">
              Hosted notification services charge per message and keep your users' devices on their servers. Rezify gives you the same capabilities with none of that.
            </p>
          </div>
          <ul className="grid gap-3 sm:grid-cols-2">
            {why.map((w) => (
              <li key={w} className="flex gap-2.5 text-sm leading-6 text-ink/80">
                <CheckCircle2 className="mt-0.5 h-4 w-4 shrink-0 text-pine" /> {w}
              </li>
            ))}
          </ul>
        </div>
      </GlassCard>

      <h3 className="mt-14 text-xl font-semibold tracking-tight">Ways to work with us</h3>
      <div className="mt-5 grid gap-4 md:grid-cols-3">
        {offers.map((o, i) => (
          <GlassCard key={o.title} active={i === 1}>
            <div className="flex items-center gap-3">
              <IconBox><o.icon className="h-5 w-5" strokeWidth={1.75} /></IconBox>
              <h4 className="text-base font-semibold">{o.title}</h4>
            </div>
            <p className="mt-3 text-sm leading-6 text-ink/70">{o.text}</p>
            <ul className="mt-4 space-y-2 border-t border-pine/10 pt-4">
              {o.points.map((p) => (
                <li key={p} className="flex gap-2 text-sm text-ink/80">
                  <CheckCircle2 className="mt-0.5 h-4 w-4 shrink-0 text-pine" /> {p}
                </li>
              ))}
            </ul>
            <div className="mt-auto pt-5">
              <p className="text-sm font-semibold text-ink/60">Contact us for pricing</p>
              <a href={contactHref(`Rezify: ${o.title}`)} className={`${i === 1 ? btn.primary : btn.secondary} mt-3 w-full`}>
                Talk to us
              </a>
            </div>
          </GlassCard>
        ))}
      </div>
    </Section>
  );
}

function Contact() {
  return (
    <section className="mx-auto max-w-6xl px-5 pt-24">
      <InkPanel className="p-8 sm:p-12">
        <div className="flex flex-col gap-8 lg:flex-row lg:items-center lg:justify-between">
          <div className="max-w-xl">
            <Globe2 className="h-6 w-6 text-emerald-300" strokeWidth={1.75} />
            <h2 className="mt-4 text-3xl font-semibold tracking-tight text-white">See Rezify with your own apps</h2>
            <p className="mt-3 text-base leading-7 text-mist/70">
              Tell us about your apps and your users. We will walk you through the dashboard and plan a rollout that fits your infrastructure.
            </p>
          </div>
          <div className="flex flex-wrap gap-3">
            <a href={contactHref("Rezify demo")} className={btn.light}>
              Book a demo <ArrowRight className="h-4 w-4" />
            </a>
            <a href={DASHBOARD_URL} className={btn.ghostDark}>Open dashboard</a>
          </div>
        </div>
      </InkPanel>
    </section>
  );
}
