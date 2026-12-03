import { defineConfig } from "vite";
import react from "@vitejs/plugin-react";

// In dev, the Go server runs on :8080 and Vite proxies the API and
// WebSocket to it, so the browser only ever talks to one origin.
export default defineConfig({
  plugins: [react()],
  server: {
    host: true,
    proxy: {
      "/api": "http://localhost:8080",
      "/ws": { target: "ws://localhost:8080", ws: true },
    },
  },
});
