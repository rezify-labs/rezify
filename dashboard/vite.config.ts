import { defineConfig, loadEnv } from "vite";
import react from "@vitejs/plugin-react";
import tailwindcss from "@tailwindcss/vite";

// In development the API runs separately (dev/up.sh); Vite forwards API paths to it, so
// the browser sees one origin, as it will when the build is embedded in the binary.
const api = "http://127.0.0.1:8080";

export default defineConfig(({ mode }) => ({
  // Served under a path behind a proxy (e.g. /app/) when REZIFY_DASHBOARD_BASE is set at build.
  base: loadEnv(mode, ".", "REZIFY_").REZIFY_DASHBOARD_BASE || "/",
  plugins: [react(), tailwindcss()],
  server: {
    port: 5173,
    strictPort: true,
    proxy: {
      "/v1": api,
      "^/rezify\\.v1\\.": api,
    },
  },
  // Built into the Go package that embeds it (internal/dashboardui).
  build: {
    outDir: "../internal/dashboardui/dist", emptyOutDir: true, sourcemap: false,
    // The Content Security Policy allows no data: fonts, so small ones stay files too.
    assetsInlineLimit: (file) => (file.endsWith(".woff2") ? false : undefined),
  },
}));
