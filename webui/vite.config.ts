import { defineConfig } from "vite";
import solid from "@solidjs/vite-plugin";

const backendPort = Number(process.env.ACP_SERVER_PORT ?? 8787);

export default defineConfig({
  plugins: [solid()],
  server: {
    proxy: {
      "/acp": {
        target: `http://127.0.0.1:${backendPort}`,
        ws: true,
      },
    },
  },
});
