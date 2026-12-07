import type {
  PlanEntry,
  RequestPermissionRequest,
  SessionConfigOption,
  SessionInfo,
  UsageUpdate,
} from "../types/acp";

const mockAgent = { agentId: "opencode", agentName: "Mock ACP Agent" } as const;

export const demoSessions: SessionInfo[] = [
  {
    ...mockAgent,
    sessionId: "auth",
    cwd: "/workspace/acp-mobile",
    title: "Fix authentication race",
    updatedAt: "2026-09-03T12:58:00Z",
  },
  {
    ...mockAgent,
    sessionId: "resume",
    cwd: "/workspace/acp-mobile",
    title: "Reconnect trace",
    updatedAt: "2026-09-02T16:20:00Z",
  },
  {
    ...mockAgent,
    sessionId: "palette",
    cwd: "/workspace/acp-mobile",
    title: "Command palette refactor",
    updatedAt: "2026-09-01T09:15:00Z",
  },
  {
    ...mockAgent,
    sessionId: "perf",
    cwd: "/workspace/acp-mobile",
    title: "Profile startup performance",
    updatedAt: "2026-08-30T11:30:00Z",
  },
];

export const demoUsage: UsageUpdate = {
  used: 38_200,
  size: 100_000,
  cost: { amount: 0.045, currency: "USD" },
};

export const demoConfigOptions: SessionConfigOption[] = [
  {
    configId: "mode",
    name: "Mode",
    category: "mode",
    type: "select",
    currentValue: "agent",
    options: [
      { value: "agent", name: "Agent", description: "Can inspect, edit and execute tools" },
      { value: "plan", name: "Plan", description: "Reason and propose changes without writing" },
    ],
  },
  {
    configId: "model",
    name: "Model",
    category: "model",
    type: "select",
    currentValue: "gpt-5.6",
    options: [
      { value: "gpt-5.6", name: "GPT-5.6", description: "Default · high reasoning" },
      { value: "claude-sonnet", name: "Claude Sonnet", description: "Available through current agent" },
    ],
  },
];

export const demoPermissionRequest: RequestPermissionRequest = {
  sessionId: "auth",
  title: "Edit auth.ts",
  description: "Allow this agent to write one file in the current workspace.",
  subject: {
    type: "tool_call",
    toolCall: {
      toolCallId: "edit-auth",
      title: "Edit auth.ts",
      kind: "edit",
      status: "pending",
      locations: [{ path: "/workspace/acp-mobile/src/lib/auth.ts" }],
    },
  },
  options: [
    { optionId: "allow-once", name: "Allow once", kind: "allow_once" },
    { optionId: "reject-once", name: "Deny", kind: "reject_once" },
  ],
};

export const initialPlanEntries: PlanEntry[] = [
  { content: "Trace session refresh flow", priority: "high", status: "completed" },
  { content: "Prepare single-flight patch", priority: "high", status: "completed" },
  { content: "Run auth tests", priority: "medium", status: "pending" },
];
