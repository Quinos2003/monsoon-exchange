import { defineConfig } from "vite";

// In dev, /ws is proxied to the Go server so the page and the socket share
// an origin. Set MONSOON_SERVER to point elsewhere.
const proxy = {
  "/ws": { target: process.env.MONSOON_SERVER ?? "http://127.0.0.1:8080", ws: true },
};

export default defineConfig({
  server: { proxy },
  preview: { proxy },
});
