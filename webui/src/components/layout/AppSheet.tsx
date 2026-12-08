import { permissionLabel } from "../../lib/config-label";
import { createSignal, For, Match, Show, Switch } from "solid-js";
import type { Component } from "solid-js";
import type { AgentId, AgentInfo, ConnectionState, InitializeResponse, SessionConfigOption, UsageUpdate } from "../../types/acp";
import { CheckIcon, LinkIcon, ModelIcon, SearchIcon, TrashIcon } from "../Icons";
import { BottomSheet } from "./BottomSheet";

export type SheetKind = "config" | "usage" | "connection" | "session" | "create" | null;

interface AppSheetProps {
  kind: SheetKind;
  initialization?: InitializeResponse;
  connection: ConnectionState;
  agents: readonly AgentInfo[];
  configOptions: readonly SessionConfigOption[];
  usage?: UsageUpdate;
  defaultCwd: string;
  defaultAgentId: AgentId;
  clientSupportsFormElicitation: boolean;
  onClose: () => void;
  onConfigChange: (configId: string, type: "id" | "boolean", value: string | boolean) => void;
  onCreateSession: (cwd: string, agentId: AgentId) => void;
  onDeleteSession: () => void;
  onCloseSession: () => void;
  endpoint?: string;
  onConnectEndpoint?: (url: string) => void;
}

type SelectValue = { value: string; name: string; description?: string | null };
type SelectOption = Extract<SessionConfigOption, { type: "select" }>;

const selectValues = (option: SelectOption): SelectValue[] => {
  if (!("options" in option) || !Array.isArray(option.options)) return [];
  return option.options.flatMap((entry) => "options" in entry ? entry.options : [entry]);
};

const currentValue = (option: SelectOption) => "currentValue" in option && typeof option.currentValue === "string" ? option.currentValue : "";

const titleFor = (kind: SheetKind) => ({
  config: "Session configuration",
  usage: "Session usage",
  connection: "Agent connection",
  session: "Session",
  create: "New session",
}[kind ?? "config"]);

const descriptionFor = (kind: SheetKind) => ({
  config: "Search and select a model or another advertised option.",
  usage: "Live usage values for the active context.",
  connection: "Connected rla ACP daemon endpoint and status.",
  session: "Actions for the active session.",
  create: "Start an rla session in any workspace.",
}[kind ?? "config"]);

const SheetSearch: Component<{ value: string; placeholder: string; onInput: (value: string) => void }> = (props) => (
  <label class="search sheet-search">
    <SearchIcon />
    <input value={props.value} placeholder={props.placeholder} aria-label={props.placeholder} onInput={(event) => props.onInput(event.currentTarget.value)} />
  </label>
);

const ConfigSelect: Component<{ option: SelectOption; onChange: AppSheetProps["onConfigChange"] }> = (props) => (
  <>
    <div class="sheet-section">{props.option.name}</div>
    <label class="config-select">
      <select value={currentValue(props.option)} onChange={(event) => props.onChange(props.option.configId, "id", event.currentTarget.value)}>
        <For each={selectValues(props.option)}>
          {(value) => <option value={value.value}>{props.option.configId === "permission" ? permissionLabel(value.value, value.name) : value.name}</option>}
        </For>
      </select>
    </label>
  </>
);

const ConfigOptions: Component<{ options: readonly SessionConfigOption[]; onChange: AppSheetProps["onConfigChange"] }> = (props) => {
  const [query, setQuery] = createSignal("");
  const normalizedQuery = () => query().trim().toLocaleLowerCase();
  const matches = (value: string) => value.toLocaleLowerCase().includes(normalizedQuery());
  const modelOption = () => props.options.find((option): option is SelectOption => option.configId === "model" && option.type === "select");
  const modelValues = () => {
    const option = modelOption();
    return option ? selectValues(option).filter((value) => !normalizedQuery() || matches(`${value.name} ${value.value} ${value.description ?? ""}`)) : [];
  };
  const otherOptions = () => props.options.filter((option) => option.configId !== "model");
  return (
    <>
      <Show when={modelOption()} keyed fallback={<div class="empty-sessions">No model options advertised</div>}>
        {(option) => (
          <>
            <div class="sheet-section">{option.name}</div>
            <SheetSearch value={query()} placeholder="Search models" onInput={setQuery} />
            <div class="model-options-scroll">
              <For each={modelValues()} fallback={<div class="empty-sessions">No matching models</div>}>
                {(value) => (
                  <button class={{ "option-row": true, selected: currentValue(option) === value.value }} type="button" onClick={() => props.onChange(option.configId, "id", value.value)}>
                    <div class="option-icon"><ModelIcon /></div>
                    <div class="option-main"><div class="option-title">{value.name}</div><div class="option-desc">{value.description}</div></div>
                    <span class="check"><CheckIcon /></span>
                  </button>
                )}
              </For>
            </div>
          </>
        )}
      </Show>
      <For each={otherOptions()}>
        {(option) => (
          <Show when={option.type === "select"}>
            <ConfigSelect option={option as SelectOption} onChange={props.onChange} />
          </Show>
        )}
      </For>
    </>
  );
};

const CreateSessionForm: Component<{ agents: readonly AgentInfo[]; cwd: string; agentId: AgentId; onCreate: (cwd: string, agentId: AgentId) => void }> = (props) => {
  const [cwd, setCwd] = createSignal(props.cwd);
  const [agentId, setAgentId] = createSignal<AgentId>(props.agentId);
  const valid = () => cwd().trim().startsWith("/");
  return (
    <form class="create-session-form" onSubmit={(event) => { event.preventDefault(); if (valid()) props.onCreate(cwd().trim(), agentId()); }}>
      <label class="field-label" for="new-session-cwd">Working directory</label>
      <input id="new-session-cwd" class="dialog-input" value={cwd()} placeholder="/absolute/path/to/project" autocomplete="off" spellcheck={false} onInput={(event) => setCwd(event.currentTarget.value)} />
      <div class="field-label">Agent</div>
      <div class="agent-choice-grid">
        <For each={props.agents}>
          {(agent) => (
            <button class={{ "agent-choice": true, selected: agentId() === agent.id }} type="button" onClick={() => setAgentId(agent.id)}>
              <span class="option-icon"><ModelIcon /></span>
              <span class="option-main"><span class="option-title">{agent.name}</span><span class="option-desc">{agent.description}</span></span>
              <span class="check"><CheckIcon /></span>
            </button>
          )}
        </For>
      </div>
      <button class="create-session-submit" type="submit" disabled={!valid()}>Create session</button>
    </form>
  );
};

const ConnectionForm: Component<{ endpoint: string; connection: ConnectionState; onSubmit: (url: string) => void }> = (props) => {
  const [value, setValue] = createSignal(props.endpoint);
  const normalized = () => {
    const raw = value().trim();
    if (!raw) return "";
    return /^[a-z][a-z0-9+.-]*:\/\//i.test(raw) ? raw : `ws://${raw}`;
  };
  const valid = () => {
    try {
      const url = new URL(normalized());
      return url.protocol === "ws:" || url.protocol === "wss:";
    } catch {
      return false;
    }
  };
  const unchanged = () => normalized() === props.endpoint && props.connection === "ready";
  return (
    <form class="create-session-form" onSubmit={(event) => { event.preventDefault(); if (valid() && !unchanged()) props.onSubmit(normalized()); }}>
      <div class="sheet-section">Daemon endpoint</div>
      <label class="field-label" for="acp-endpoint">WebSocket URL</label>
      <input id="acp-endpoint" class="dialog-input" value={value()} placeholder="ws://127.0.0.1:8788" autocomplete="off" spellcheck={false} onInput={(event) => setValue(event.currentTarget.value)} />
      <button class="create-session-submit" type="submit" disabled={!valid() || props.connection === "connecting" || unchanged()}>
        {props.connection === "connecting" ? "Connecting…" : "Connect"}
      </button>
    </form>
  );
};

export const AppSheet: Component<AppSheetProps> = (props) => (
  <BottomSheet open={props.kind !== null} title={titleFor(props.kind)} description={descriptionFor(props.kind)} onClose={props.onClose}>
    <Switch>
      <Match when={props.kind === "config"}><ConfigOptions options={props.configOptions} onChange={props.onConfigChange} /></Match>
      <Match when={props.kind === "usage"}>
        <Show when={props.usage} keyed fallback={<div class="empty-sessions">No usage update received</div>}>
          {(usage) => (
            <><UsageMetric label="Context" value={`${(usage.used / 1000).toFixed(1)}k / ${(usage.size / 1000).toFixed(0)}k`} percentage={usage.size === 0 ? 0 : Math.round(usage.used / usage.size * 100)} />
              <Show when={usage.cost} keyed>{(cost) => <div class="sheet-section">Cumulative cost · {cost.amount.toFixed(3)} {cost.currency}</div>}</Show></>
          )}
        </Show>
      </Match>
      <Match when={props.kind === "connection"}>
        <div class="sheet-section">ACP daemon</div>
        <div class="option-row static-row">
          <div class="option-icon"><LinkIcon /></div>
          <div class="option-main">
            <div class="option-title">rla daemon</div>
            <div class="option-desc">{props.endpoint ?? "ws://127.0.0.1:8788"} · {props.connection === "ready" ? "connected" : props.connection}</div>
          </div>
          <Show when={props.connection === "ready"}><span class="check visible"><CheckIcon /></span></Show>
        </div>
        <Show when={props.onConnectEndpoint}>
          <ConnectionForm endpoint={props.endpoint ?? "ws://127.0.0.1:8788"} connection={props.connection} onSubmit={(url) => props.onConnectEndpoint?.(url)} />
        </Show>
        <div class="sheet-section">Agent adapters</div>
        <div class="cap-grid">
          <For each={props.agents} fallback={<div class="cap"><div class="cap-name">Adapters</div><div class="cap-state">Waiting for initialization</div></div>}>
            {(agent) => (
              <div class="cap">
                <div class="cap-name">{agent.name}</div>
                <div class="cap-state">
                  {agent.id === "pi"
                    ? "JSONL RPC · started on demand"
                    : `ACP v1 · process per connection${props.initialization ? ` · v${props.initialization.info.version}` : ""}`}
                </div>
              </div>
            )}
          </For>
        </div>
        <Show when={props.initialization} keyed>
          {(initialization) => <div class="sheet-section">Browser event contract · ACP v{initialization.protocolVersion}-shaped</div>}
        </Show>
      </Match>
      <Match when={props.kind === "session"}>
        <button class="option-row" type="button" onClick={props.onCloseSession}><div class="option-icon"><LinkIcon /></div><div class="option-main"><div class="option-title">Close session</div><div class="option-desc">Release active session resources</div></div></button>
        <button class="option-row danger-row" type="button" onClick={props.onDeleteSession}><div class="option-icon"><TrashIcon /></div><div class="option-main"><div class="option-title">Delete session</div><div class="option-desc">Permanently remove this session and its history</div></div></button>
      </Match>
      <Match when={props.kind === "create"}><CreateSessionForm agents={props.agents} cwd={props.defaultCwd} agentId={props.defaultAgentId} onCreate={props.onCreateSession} /></Match>
    </Switch>
  </BottomSheet>
);

interface UsageMetricProps { label: string; value: string; percentage: number; }
const UsageMetric: Component<UsageMetricProps> = (props) => <div class="metric"><div class="metric-top"><span>{props.label}</span><span>{props.value}</span></div><div class="metric-bar"><span style={{ width: `${props.percentage}%` }} /></div></div>;
