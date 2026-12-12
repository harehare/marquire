/// <reference types="vitest/config" />
import react from "@vitejs/plugin-react";
import { defineConfig } from "vite";

// The build goes to ../web, which the Go binary embeds (internal/console/console.go). The console
// is served at the root of the same origin as the API, so assets use absolute paths.
export default defineConfig({
  plugins: [react()],
  base: "/",
  build: { outDir: "../web", emptyOutDir: true, sourcemap: false },
  server: {
    proxy: {
      "/v1": "http://127.0.0.1:8080",
      "/config.json": "http://127.0.0.1:8080",
      "/api": "http://127.0.0.1:8080",
    },
  },
  test: { environment: "jsdom", globals: true, setupFiles: ["./src/test-setup.ts"] },
});
