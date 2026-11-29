import { defineConfig } from "vite";
import react from "@vitejs/plugin-react";
import tailwindcss from "@tailwindcss/vite";

// The public site: served at the root of the Rezify domain, next to the dashboard (/app/)
// and the API (/v1/). The server answers index.html for its own routes (/docs/...).
export default defineConfig({
  plugins: [react(), tailwindcss()],
  base: "/",
  build: { outDir: "dist", emptyOutDir: true, sourcemap: false },
});
