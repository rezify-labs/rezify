// Every user-facing string goes through t(), so Bangla can be added without touching
// screens (spec: English first behind i18n).
const en = {
  "app.name": "Rezify",
  "login.title": "Sign in to Rezify",
  "login.email": "Email",
  "login.password": "Password",
  "login.totp": "Authenticator code",
  "login.totpTitle": "Two-factor sign-in",
  "login.totpHint": "Enter the 6-digit code from your authenticator app.",
  "login.back": "Use another account",
  "login.verify": "Verify",
  "login.submit": "Sign in",
  "login.busy": "Signing in…",
  "login.failed": "Wrong email or password.",
  "login.codeFailed": "That code did not work. Try the current one.",
  "nav.overview": "Overview",
  "nav.setup": "Setup",
  "nav.send": "Send",
  "nav.notifications": "Notifications",
  "nav.templates": "Templates",
  "nav.subscribers": "Subscribers",
  "nav.webhooks": "Webhooks",
  "nav.keys": "API keys",
  "nav.members": "Members",
  "shell.signOut": "Sign out",
  "shell.owner": "Owner",
  "env.development": "Development",
  "env.production": "Production",
  "overview.title": "Overview",
  "overview.welcome": "Welcome to Rezify",
  "overview.next": "Next: connect a push provider and send a test notification.",
  "overview.roles": "Your access",
  "overview.noRoles": "You have no role on any app yet. Ask an owner to add you.",
  "common.soon": "This screen is being built.",
  "common.cancel": "Cancel",
  "common.create": "Create",
  "workspace.app": "App",
  "workspace.newApp": "New app",
  "workspace.newAppTitle": "Create an app",
  "workspace.newAppHint": "Each app gets a development and a production environment.",
  "workspace.name": "Name",
  "workspace.noApps": "No apps yet.",
  "workspace.productionWarning": "Production: changes here reach real users.",
} as const;

export type Key = keyof typeof en;

export function t(key: Key): string {
  return en[key];
}
