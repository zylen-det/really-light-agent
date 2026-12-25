export {};

const env = {
  ...process.env,
  NODE_ENV: "development",
};
const host = process.env.VITE_HOST ?? "127.0.0.1";
const port = process.env.VITE_PORT ?? "5173";
const vite = Bun.spawn(["bunx", "vite", "--host", host, "--port", port], {
  stdin: "inherit",
  stdout: "inherit",
  stderr: "inherit",
  env,
});

if (host !== "127.0.0.1" && host !== "localhost" && host !== "::1") {
  console.warn(`WARNING: rla Web UI dev server is exposed on ${host}:${port} (non-localhost).`);
}
console.log(`rla Web UI: http://${host === "0.0.0.0" ? "127.0.0.1" : host}:${port}`);
console.log(`rla ACP daemon: ${process.env.VITE_ACP_WS_URL ?? "ws://127.0.0.1:8788"}`);
console.log("rla Web UI connects directly to the ACP daemon; no proxy is started.");

let stopping = false;
const stop = (signal: NodeJS.Signals = "SIGTERM") => {
  if (stopping) return;
  stopping = true;
  vite.kill(signal);
};

process.on("SIGINT", () => stop("SIGINT"));
process.on("SIGTERM", () => stop("SIGTERM"));

const exitCode = await vite.exited;
stop();
if (!stopping || exitCode !== 0) console.error(`vite exited with code ${exitCode}`);
process.exit(exitCode);
