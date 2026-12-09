import { StrictMode } from "react";
import { createRoot } from "react-dom/client";
import { App } from "./App";
import { acpClient as mockAcpClient } from "./api/mock-acp-client";
import { acpClient as openCodeAcpClient } from "./api/websocket-acp-client";
import "./styles/design-tokens.css";
import "./styles.css";

const themeColor = getComputedStyle(document.documentElement)
  .getPropertyValue("--color-background-canvas")
  .trim();
if (themeColor) {
  const meta = document.createElement("meta");
  meta.name = "theme-color";
  meta.content = themeColor;
  document.head.append(meta);
}

const root = document.getElementById("root");
if (!root) throw new Error("Missing #root mount element");

const acpClient = import.meta.env.VITE_ACP_MODE === "mock" ? mockAcpClient : openCodeAcpClient;

createRoot(root).render(
  <StrictMode>
    <App client={acpClient} />
  </StrictMode>,
);
