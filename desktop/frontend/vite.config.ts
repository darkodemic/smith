import { fileURLToPath } from "node:url";
import { defineConfig } from "vitest/config";
import react from "@vitejs/plugin-react";
import tailwindcss from "@tailwindcss/vite";
import wails from "@wailsio/runtime/plugins/vite";

// There is no router plugin here on purpose: the route tree is written in
// code as data (src/routes.tsx), never generated from files (plan P9).
export default defineConfig({
  resolve: { alias: { "@": fileURLToPath(new URL("./src", import.meta.url)) } },
  server: {
    host: "127.0.0.1",
    port: Number(process.env.WAILS_VITE_PORT) || 9245,
    strictPort: true,
  },
  build: {
    // Fonts and icons are bundled; nothing is fetched at run time.
    assetsInlineLimit: 0,
    chunkSizeWarningLimit: 1200,
  },
  plugins: [react(), tailwindcss(), wails("./bindings")],
  test: {
    environment: "jsdom",
    globals: true,
    setupFiles: ["./src/test/setup.ts"],
    css: false,
  },
});
