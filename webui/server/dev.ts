export {};

const env = {
  ...process.env,
  NODE_ENV: "development",
  ACP_HOST: process.env.ACP_HOST ?? "0.0.0.0",
  ACP_ALLOW_ANY_ORIGIN: process.env.ACP_ALLOW_ANY_ORIGIN ?? "1",
};
const backend = Bun.spawn(["bun", "--watch", "server/index.ts"], {
  stdin: "inherit",
  stdout: "inherit",
  stderr: "inherit",
  env,
});
const vite = Bun.spawn(["bunx", "vite", "--host", process.env.VITE_HOST ?? "0.0.0.0"], {
  stdin: "inherit",
  stdout: "inherit",
  stderr: "inherit",
  env,
});

let stopping = false;
const stop = (signal: NodeJS.Signals = "SIGTERM") => {
  if (stopping) return;
  stopping = true;
  backend.kill(signal);
  vite.kill(signal);
};

process.on("SIGINT", () => stop("SIGINT"));
process.on("SIGTERM", () => stop("SIGTERM"));

const [name, exitCode] = await Promise.race([
  backend.exited.then((code) => ["backend", code] as const),
  vite.exited.then((code) => ["vite", code] as const),
]);
stop();
await Promise.allSettled([backend.exited, vite.exited]);
if (!stopping || exitCode !== 0) console.error(`${name} exited with code ${exitCode}`);
process.exit(exitCode);
