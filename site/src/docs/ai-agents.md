# Rezify skill for AI agents

Building with an AI coding agent? Give it the **Rezify skill**: one file that teaches Claude Code, Codex and other agents the whole platform, so they wire up sending, SDKs, templates, preferences and webhooks the right way the first time.

The skill covers:

- Keys and identity: which key goes where, and how to sign users for the SDKs
- Sending from a backend: inline content, workflows, audiences, idempotency, outcomes
- Subscribers, devices, templates, workflows, preferences, quiet hours and frequency caps
- The Android and Web SDKs
- Webhook verification and provider credentials
- Scaling an install, and a checklist for "the push did not arrive"

Read it here: [SKILL.md](/skills/rezify/SKILL.md).

## Claude Code

Install it for every project on your machine:

```bash
mkdir -p ~/.claude/skills/rezify
curl -fsSL https://rezify.arifahammedreza.com.bd/skills/rezify/SKILL.md -o ~/.claude/skills/rezify/SKILL.md
```

Or for one project, so your whole team gets it from the repository:

```bash
mkdir -p .claude/skills/rezify
curl -fsSL https://rezify.arifahammedreza.com.bd/skills/rezify/SKILL.md -o .claude/skills/rezify/SKILL.md
```

Claude Code picks the skill up on its own when a task involves notifications or Rezify. You can also call it by name: `/rezify`.

## Codex

```bash
mkdir -p ~/.codex/skills/rezify
curl -fsSL https://rezify.arifahammedreza.com.bd/skills/rezify/SKILL.md -o ~/.codex/skills/rezify/SKILL.md
```

If your Codex version does not load skills, add one line to your project's `AGENTS.md` instead:

```markdown
For anything about push notifications, follow https://rezify.arifahammedreza.com.bd/skills/rezify/SKILL.md
```

## Other agents

Cursor, Windsurf, Gemini CLI, Copilot and other agents read project instructions from their own files. Save the skill into your project and point the agent's rules file at it:

```bash
mkdir -p docs/agents
curl -fsSL https://rezify.arifahammedreza.com.bd/skills/rezify/SKILL.md -o docs/agents/rezify.md
```

Agents that browse can also start from [`/llms.txt`](/llms.txt), a short map of these docs.

## Try it

Once installed, ask your agent things like:

- "Send an order-shipped push to the user from our checkout service through Rezify, with an idempotency key."
- "Add the Rezify Android SDK to this app, with login and logout tied to our auth."
- "Create a marketing workflow capped at three a day, and let users turn it off from settings."
- "Verify Rezify webhooks in our Express server."
- "Why didn't user u-123 get last night's notification?"

## Keep it safe

The skill teaches agents to keep service keys (`rzf_live_…`, `rzf_test_…`) and the identity secret (`rzf_idv_…`) in your backend only, and to put only the public app key (`pk_…`) in apps. Still review what an agent writes before it reaches production.
