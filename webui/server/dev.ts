export {};

const env = {
  ...process.env,
  NODE_ENV: "development",
};
const vite = Bun.spawn(["bunx", "vite", "--host", process.env.VITE_HOST ?? "0.0.0.0", "--port", process.env.VITE_PORT ?? "5173"], {
  stdin: "inherit",
  stdout: "inherit",
  stderr: "inherit",
  env,
});

console.log(`rla Web UI: http://127.0.0.1:${process.env.VITE_PORT ?? "5173"}`);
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
