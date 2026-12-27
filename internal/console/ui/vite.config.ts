/// <reference types="vitest/config" />
import react from "@vitejs/plugin-react";
import { defineConfig } from "vite";

// The build goes to ../web, which the Go binary embeds (internal/console/console.go). The console
// is served at the root of the same origin as the API, so assets use absolute paths.
export default defineConfig({
  plugins: [react()],
  base: "/",
  // cssTarget: browsers that have light-dark(). For older ones it is rewritten to follow only the
  // system setting, and the theme chosen in the account menu does nothing.
  build: { outDir: "../web", emptyOutDir: true, sourcemap: false, cssTarget: ["chrome123", "edge123", "firefox120", "safari17.5"] },
  server: {
    proxy: {
      // The Host stays the browser's: the service compares it with the Origin.
      "/v1": { target: "http://127.0.0.1:8080", changeOrigin: false },
      "/config.json": "http://127.0.0.1:8080",
      "/api": "http://127.0.0.1:8080",
    },
  },
  test: { environment: "jsdom", globals: true, setupFiles: ["./src/test-setup.ts"] },
});
