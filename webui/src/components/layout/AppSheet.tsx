import { useEffect, useState } from "react";
import type { FC } from "react";
import { permissionLabel } from "../../lib/config-label";
import type {
  AgentId,
  AgentInfo,
  ConnectionState,
  InitializeResponse,
  SessionConfigOption,
  TerminalView,
  ToolCallUpdate,
  UsageUpdate,
} from "../../types/acp";
import { CheckIcon, LinkIcon, ModelIcon, SearchIcon, TrashIcon } from "../Icons";
import { ToolActivity } from "../chat/ToolActivity";
import { BottomSheet } from "./BottomSheet";

export type SheetKind = "config" | "usage" | "connection" | "session" | "create" | "tool" | null;

interface AppSheetProps {
  kind: SheetKind;
  initialization?: InitializeResponse;
  connection: ConnectionState;
  agents: readonly AgentInfo[];
  configOptions: readonly SessionConfigOption[];
  usage?: UsageUpdate;
  toolCall?: ToolCallUpdate;
  terminals?: readonly TerminalView[];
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
  return option.options.flatMap((entry) => ("options" in entry ? entry.options : [entry]));
};

const currentValue = (option: SelectOption) =>
  "currentValue" in option && typeof option.currentValue === "string" ? option.currentValue : "";

const titleFor = (kind: SheetKind) =>
  ({
    config: "Session configuration",
    usage: "Session usage",
    connection: "Agent connection",
    session: "Session",
    create: "New session",
    tool: "Tool call",
  })[kind ?? "config"];

const descriptionFor = (kind: SheetKind) =>
  ({
    config: "Search and select a model or another advertised option.",
    usage: "Live usage values for the active context.",
    connection: "Connected rla ACP daemon endpoint and status.",
    session: "Actions for the active session.",
    create: "Start an rla session in any workspace.",
    tool: "",
  })[kind ?? "config"];

const SheetSearch: FC<{ value: string; placeholder: string; onInput: (value: string) => void }> = ({
  value,
  placeholder,
  onInput,
}) => (
  <label className="search sheet-search">
    <SearchIcon />
    <input
      value={value}
      placeholder={placeholder}
      aria-label={placeholder}
      onChange={(event) => onInput(event.currentTarget.value)}
    />
  </label>
);

const ConfigSelect: FC<{ option: SelectOption; onChange: AppSheetProps["onConfigChange"] }> = ({
  option,
  onChange,
}) => (
  <>
    <div className="sheet-section">{option.name}</div>
    <label className="config-select">
      <select
        value={currentValue(option)}
        onChange={(event) => onChange(option.configId, "id", event.currentTarget.value)}
      >
        {selectValues(option).map((value) => (
          <option key={value.value} value={value.value}>
            {option.configId === "permission" ? permissionLabel(value.value, value.name) : value.name}
          </option>
        ))}
      </select>
    </label>
  </>
);

const ConfigOptions: FC<{
  options: readonly SessionConfigOption[];
  onChange: AppSheetProps["onConfigChange"];
}> = ({ options, onChange }) => {
  const [query, setQuery] = useState("");
  const trimmedQuery = query.trim();
  const normalizedQuery = trimmedQuery.toLocaleLowerCase();
  const matches = (value: string) => value.toLocaleLowerCase().includes(normalizedQuery);
  const modelOption = options.find(
    (option): option is SelectOption => option.configId === "model" && option.type === "select",
  );
  const allModelValues = modelOption ? selectValues(modelOption) : [];
  const modelValues = allModelValues.filter(
    (value) => !normalizedQuery || matches(`${value.name} ${value.value} ${value.description ?? ""}`),
  );
  const hasExactMatch = trimmedQuery !== "" && allModelValues.some((value) => value.value === trimmedQuery);
  const showCustomOption = trimmedQuery !== "" && !hasExactMatch;
  const otherOptions = options.filter((option) => option.configId !== "model");

  return (
    <>
      {modelOption ? (
        <>
          <div className="sheet-section">{modelOption.name}</div>
          <SheetSearch value={query} placeholder="Search or enter custom model ID" onInput={setQuery} />
          <div className="model-options-scroll">
            {modelValues.length > 0 || showCustomOption ? (
              <>
                {modelValues.map((value) => (
                  <button
                    key={value.value}
                    className={["option-row", currentValue(modelOption) === value.value && "selected"]
                      .filter(Boolean)
                      .join(" ")}
                    type="button"
                    onClick={() => onChange(modelOption.configId, "id", value.value)}
                  >
                    <div className="option-icon">
                      <ModelIcon />
                    </div>
                    <div className="option-main">
                      <div className="option-title">{value.name}</div>
                      <div className="option-desc">{value.description}</div>
                    </div>
                    <span className="check">
                      <CheckIcon />
                    </span>
                  </button>
                ))}
                {showCustomOption ? (
                  <button
                    key={`custom:${trimmedQuery}`}
                    className={["option-row", currentValue(modelOption) === trimmedQuery && "selected"]
                      .filter(Boolean)
                      .join(" ")}
                    type="button"
                    onClick={() => onChange(modelOption.configId, "id", trimmedQuery)}
                  >
                    <div className="option-icon">
                      <ModelIcon />
                    </div>
                    <div className="option-main">
                      <div className="option-title">Use custom model &ldquo;{trimmedQuery}&rdquo;</div>
                      <div className="option-desc">Custom model ID</div>
                    </div>
                    <span className="check">
                      <CheckIcon />
                    </span>
                  </button>
                ) : null}
              </>
            ) : (
              <div className="empty-sessions">No matching models</div>
            )}
          </div>
        </>
      ) : (
        <div className="empty-sessions">No model options advertised</div>
      )}
      {otherOptions.map((option) =>
        option.type === "select" ? (
          <ConfigSelect key={option.configId} option={option as SelectOption} onChange={onChange} />
        ) : null,
      )}
    </>
  );
};

const CreateSessionForm: FC<{
  agents: readonly AgentInfo[];
  cwd: string;
  agentId: AgentId;
  onCreate: (cwd: string, agentId: AgentId) => void;
}> = ({ agents, cwd: defaultCwd, agentId: defaultAgentId, onCreate }) => {
  const [cwd, setCwd] = useState(defaultCwd);
  const [agentId, setAgentId] = useState<AgentId>(defaultAgentId);

  useEffect(() => {
    setCwd(defaultCwd);
  }, [defaultCwd]);

  useEffect(() => {
    setAgentId(defaultAgentId);
  }, [defaultAgentId]);

  const valid = cwd.trim().startsWith("/");

  return (
    <form
      className="create-session-form"
      onSubmit={(event) => {
        event.preventDefault();
        if (valid) onCreate(cwd.trim(), agentId);
      }}
    >
      <label className="field-label" htmlFor="new-session-cwd">
        Working directory
      </label>
      <input
        id="new-session-cwd"
        className="dialog-input"
        value={cwd}
        placeholder="/absolute/path/to/project"
        autoComplete="off"
        spellCheck={false}
        onChange={(event) => setCwd(event.currentTarget.value)}
      />
      <div className="field-label">Agent</div>
      <div className="agent-choice-grid">
        {agents.map((agent) => (
          <button
            key={agent.id}
            className={["agent-choice", agentId === agent.id && "selected"].filter(Boolean).join(" ")}
            type="button"
            onClick={() => setAgentId(agent.id)}
          >
            <span className="option-icon">
              <ModelIcon />
            </span>
            <span className="option-main">
              <span className="option-title">{agent.name}</span>
              <span className="option-desc">{agent.description}</span>
            </span>
            <span className="check">
              <CheckIcon />
            </span>
          </button>
        ))}
      </div>
      <button className="create-session-submit" type="submit" disabled={!valid}>
        Create session
      </button>
    </form>
  );
};

const ConnectionForm: FC<{
  endpoint: string;
  connection: ConnectionState;
  onSubmit: (url: string) => void;
}> = ({ endpoint, connection, onSubmit }) => {
  const [value, setValue] = useState(endpoint);

  useEffect(() => {
    setValue(endpoint);
  }, [endpoint]);

  const raw = value.trim();
  const normalized = !raw ? "" : /^[a-z][a-z0-9+.-]*:\/\//i.test(raw) ? raw : `ws://${raw}`;
  let valid = false;
  try {
    const url = new URL(normalized);
    valid = url.protocol === "ws:" || url.protocol === "wss:";
  } catch {
    valid = false;
  }
  const unchanged = normalized === endpoint && connection === "ready";

  return (
    <form
      className="create-session-form"
      onSubmit={(event) => {
        event.preventDefault();
        if (valid && !unchanged) onSubmit(normalized);
      }}
    >
      <div className="sheet-section">Daemon endpoint</div>
      <label className="field-label" htmlFor="acp-endpoint">
        WebSocket URL
      </label>
      <input
        id="acp-endpoint"
        className="dialog-input"
        value={value}
        placeholder="ws://127.0.0.1:8788"
        autoComplete="off"
        spellCheck={false}
        onChange={(event) => setValue(event.currentTarget.value)}
      />
      <button
        className="create-session-submit"
        type="submit"
        disabled={!valid || connection === "connecting" || unchanged}
      >
        {connection === "connecting" ? "Connecting…" : "Connect"}
      </button>
    </form>
  );
};

const UsageMetric: FC<{ label: string; value: string; percentage: number }> = ({
  label,
  value,
  percentage,
}) => (
  <div className="metric">
    <div className="metric-top">
      <span>{label}</span>
      <span>{value}</span>
    </div>
    <div className="metric-bar">
      <span style={{ width: `${percentage}%` }} />
    </div>
  </div>
);

export const AppSheet: FC<AppSheetProps> = ({
  kind,
  initialization,
  connection,
  agents,
  configOptions,
  usage,
  toolCall,
  terminals = [],
  defaultCwd,
  defaultAgentId,
  onClose,
  onConfigChange,
  onCreateSession,
  onDeleteSession,
  onCloseSession,
  endpoint,
  onConnectEndpoint,
}) => (
  <BottomSheet open={kind !== null} title={titleFor(kind)} description={descriptionFor(kind)} onClose={onClose}>
    {kind === "config" && <ConfigOptions options={configOptions} onChange={onConfigChange} />}
    {kind === "usage" &&
      (usage ? (
        <>
          <UsageMetric
            label="Context"
            value={`${(usage.used / 1000).toFixed(1)}k / ${(usage.size / 1000).toFixed(0)}k`}
            percentage={usage.size === 0 ? 0 : Math.round((usage.used / usage.size) * 100)}
          />
          {usage.cost && (
            <div className="sheet-section">
              Cumulative cost · {usage.cost.amount.toFixed(3)} {usage.cost.currency}
            </div>
          )}
        </>
      ) : (
        <div className="empty-sessions">No usage update received</div>
      ))}
    {kind === "connection" && (
      <>
        <div className="sheet-section">ACP daemon</div>
        <div className="option-row static-row">
          <div className="option-icon">
            <LinkIcon />
          </div>
          <div className="option-main">
            <div className="option-title">rla daemon</div>
            <div className="option-desc">
              {endpoint ?? "ws://127.0.0.1:8788"} · {connection === "ready" ? "connected" : connection}
            </div>
          </div>
          {connection === "ready" && (
            <span className="check visible">
              <CheckIcon />
            </span>
          )}
        </div>
        {onConnectEndpoint && (
          <ConnectionForm
            endpoint={endpoint ?? "ws://127.0.0.1:8788"}
            connection={connection}
            onSubmit={onConnectEndpoint}
          />
        )}
        <div className="sheet-section">Agent adapters</div>
        <div className="cap-grid">
          {agents.length > 0 ? (
            agents.map((agent) => (
              <div key={agent.id} className="cap">
                <div className="cap-name">{agent.name}</div>
                <div className="cap-state">
                  {agent.id === "pi"
                    ? "JSONL RPC · started on demand"
                    : `ACP v1 · process per connection${initialization ? ` · v${initialization.info.version}` : ""}`}
                </div>
              </div>
            ))
          ) : (
            <div className="cap">
              <div className="cap-name">Adapters</div>
              <div className="cap-state">Waiting for initialization</div>
            </div>
          )}
        </div>
        {initialization && (
          <div className="sheet-section">Browser event contract · ACP v{initialization.protocolVersion}-shaped</div>
        )}
      </>
    )}
    {kind === "session" && (
      <>
        <button className="option-row" type="button" onClick={onCloseSession}>
          <div className="option-icon">
            <LinkIcon />
          </div>
          <div className="option-main">
            <div className="option-title">Close session</div>
            <div className="option-desc">Release active session resources</div>
          </div>
        </button>
        <button className="option-row danger-row" type="button" onClick={onDeleteSession}>
          <div className="option-icon">
            <TrashIcon />
          </div>
          <div className="option-main">
            <div className="option-title">Delete session</div>
            <div className="option-desc">Permanently remove this session and its history</div>
          </div>
        </button>
      </>
    )}
    {kind === "create" && (
      <CreateSessionForm
        agents={agents}
        cwd={defaultCwd}
        agentId={defaultAgentId}
        onCreate={onCreateSession}
      />
    )}
    {kind === "tool" && toolCall && (
      <div className="tool-sheet-content">
        <ToolActivity toolCalls={[toolCall]} terminals={terminals} sheetDetail />
      </div>
    )}
  </BottomSheet>
);
