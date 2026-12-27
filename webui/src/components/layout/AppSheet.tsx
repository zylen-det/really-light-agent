import { useEffect, useState } from "react";
import type { FC } from "react";
import { permissionLabel } from "../../lib/config-label";
import type {
  AgentId,
  AgentInfo,
  ConnectionState,
  EcosystemManagedItem,
  InitializeResponse,
  ProviderSummary,
  SessionConfigOption,
  TerminalView,
  ToolCallUpdate,
  UsageUpdate,
} from "../../types/acp";
import { CheckIcon, LinkIcon, ModelIcon, SearchIcon, TrashIcon } from "../Icons";
import { ToolActivity } from "../chat/ToolActivity";
import { BottomSheet } from "./BottomSheet";

export type SheetKind =
  | "config"
  | "usage"
  | "connection"
  | "session"
  | "create"
  | "tool"
  | "ecosystem"
  | "providers"
  | null;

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
  knownCwds?: readonly string[];
  createError?: string;
  creatingSession?: boolean;
  defaultAgentId: AgentId;
  hasActiveSession?: boolean;
  activeSessionTitle?: string;
  clientSupportsFormElicitation: boolean;
  onClose: () => void;
  onOpenSheet?: (kind: SheetKind) => void;
  onConfigChange: (configId: string, type: "id" | "boolean", value: string | boolean) => void;
  onCreateSession: (cwd: string, agentId: AgentId) => void;
  onDeleteSession: () => void;
  onCloseSession: () => void;
  onForkSession?: () => void;
  onCompactSession?: () => void;
  providers?: readonly ProviderSummary[];
  onRefreshProviders?: () => void;
  onConnectProvider?: (params: {
    id: string;
    name?: string;
    protocol?: string;
    baseUrl?: string;
    apiKey?: string;
  }) => Promise<void>;
  onRemoveProvider?: (id: string) => Promise<void>;
  ecosystemTab?: "mcp" | "skill" | "extension";
  onChangeEcosystemTab?: (tab: "mcp" | "skill" | "extension") => void;
  ecosystemItems?: readonly EcosystemManagedItem[];
  onRefreshEcosystem?: (kind: "mcp" | "skill" | "extension") => void;
  onToggleEcosystem?: (item: EcosystemManagedItem) => Promise<void>;
  onRemoveEcosystem?: (item: EcosystemManagedItem) => Promise<void>;
  onAddEcosystem?: (params: {
    kind: "mcp" | "skill";
    name: string;
    transport?: string;
    source: string;
  }) => Promise<void>;
  endpoint?: string;
  onConnectEndpoint?: (url: string) => void;
}

type SelectValue = { value: string; name: string; description?: string | null };
type SelectOption = Extract<SessionConfigOption, { type: "select" }> & { disabled?: boolean };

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
    ecosystem: "Extensions",
    providers: "Providers & Keys",
  })[kind ?? "config"];

const descriptionFor = (kind: SheetKind) =>
  ({
    config: "Search and select a model or another advertised option.",
    usage: "Live usage values for the active context.",
    connection: "Connected rla ACP daemon endpoint and status.",
    session: "Actions for the active session.",
    create: "Start an rla session in an existing directory.",
    tool: "",
    ecosystem: "Manage MCP servers, skills, and hooks/extensions.",
    providers: "Connect model providers with an API key or custom endpoint.",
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
    <div className="sheet-section">
      {option.name}
      {option.disabled ? " (not supported by model)" : ""}
    </div>
    <label className="config-select">
      <select
        value={currentValue(option)}
        disabled={Boolean(option.disabled)}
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

const isValidCustomModelId = (value: string) => {
  const trimmed = value.trim();
  const slash = trimmed.indexOf("/");
  return trimmed === value && slash > 0 && slash < trimmed.length - 1 && !/\s/.test(trimmed);
};

const ConfigOptions: FC<{
  options: readonly SessionConfigOption[];
  onChange: AppSheetProps["onConfigChange"];
  onOpenSheet?: (kind: SheetKind) => void;
}> = ({ options, onChange, onOpenSheet }) => {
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
  const customValid = isValidCustomModelId(trimmedQuery);
  const otherOptions = options.filter((option) => option.configId !== "model");

  return (
    <>
      {modelOption ? (
        <>
          <div className="sheet-section">{modelOption.name}</div>
          <SheetSearch value={query} placeholder="Search models or enter provider/model" onInput={setQuery} />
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
                      {value.description ? <div className="option-desc">{value.description}</div> : null}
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
                    disabled={!customValid}
                    onClick={() => customValid && onChange(modelOption.configId, "id", trimmedQuery)}
                  >
                    <div className="option-icon">
                      <ModelIcon />
                    </div>
                    <div className="option-main">
                      <div className="option-title">Use custom model &ldquo;{trimmedQuery}&rdquo;</div>
                      <div className="option-desc">
                        {customValid ? "Custom model ID" : "Invalid format — expected provider/model"}
                      </div>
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
      {onOpenSheet && (
        <div className="sheet-quick-links">
          <button className="sheet-link-btn" type="button" onClick={() => onOpenSheet("providers")}>
            Providers &amp; API Keys
          </button>
          <button className="sheet-link-btn" type="button" onClick={() => onOpenSheet("ecosystem")}>
            MCP &amp; Skills
          </button>
        </div>
      )}
    </>
  );
};

const CreateSessionForm: FC<{
  agents: readonly AgentInfo[];
  cwd: string;
  knownCwds?: readonly string[];
  createError?: string;
  creating?: boolean;
  agentId: AgentId;
  onCreate: (cwd: string, agentId: AgentId) => void;
}> = ({ agents, cwd: defaultCwd, knownCwds = [], createError, creating, agentId: defaultAgentId, onCreate }) => {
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
        if (valid && !creating) onCreate(cwd.trim(), agentId);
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
      {knownCwds.length > 0 && (
        <div className="cwd-chips" aria-label="Recent workspaces">
          {knownCwds.slice(0, 6).map((dir) => (
            <button
              key={dir}
              type="button"
              className={["cwd-chip", cwd.trim() === dir && "active"].filter(Boolean).join(" ")}
              onClick={() => setCwd(dir)}
              title={dir}
            >
              {dir.split("/").filter(Boolean).at(-1) ?? dir}
            </button>
          ))}
        </div>
      )}
      {createError && <div className="inline-error">{createError}</div>}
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

const EcosystemPanel: FC<{
  tab: "mcp" | "skill" | "extension";
  onChangeTab: (tab: "mcp" | "skill" | "extension") => void;
  items: readonly EcosystemManagedItem[];
  hasActiveSession: boolean;
  onToggle: (item: EcosystemManagedItem) => Promise<void>;
  onRemove: (item: EcosystemManagedItem) => Promise<void>;
  onAdd: (params: { kind: "mcp" | "skill"; name: string; transport?: string; source: string }) => Promise<void>;
}> = ({ tab, onChangeTab, items, hasActiveSession, onToggle, onRemove, onAdd }) => {
  const [name, setName] = useState("");
  const [transport, setTransport] = useState("stdio");
  const [source, setSource] = useState("");
  const [busy, setBusy] = useState(false);
  const [err, setErr] = useState("");

  if (!hasActiveSession) {
    return <div className="empty-sessions">Open or create a session to manage MCP servers and skills.</div>;
  }

  return (
    <>
      <div className="sheet-tabs">
        <button
          type="button"
          className={["sheet-tab", tab === "mcp" && "active"].filter(Boolean).join(" ")}
          onClick={() => onChangeTab("mcp")}
        >
          MCP servers
        </button>
        <button
          type="button"
          className={["sheet-tab", tab === "skill" && "active"].filter(Boolean).join(" ")}
          onClick={() => onChangeTab("skill")}
        >
          Skills
        </button>
        <button
          type="button"
          className={["sheet-tab", tab === "extension" && "active"].filter(Boolean).join(" ")}
          onClick={() => onChangeTab("extension")}
        >
          Extensions
        </button>
      </div>
      <div className="eco-list">
        {items.length === 0 ? (
          <div className="empty-sessions">
            No {tab === "mcp" ? "MCP servers" : tab === "skill" ? "skills" : "extensions"} configured
          </div>
        ) : (
          items.map((item) => {
            const healthLabel =
              item.kind === "mcp"
                ? !item.enabled
                  ? "disabled"
                  : item.health === "error"
                    ? "error"
                    : item.health === "healthy"
                      ? `healthy · ${item.toolCount ?? 0} tools`
                      : "pending"
                : item.enabled
                  ? "enabled"
                  : "disabled";
            return (
              <div key={`${item.kind}:${item.name}`} className="eco-row">
                <div className="option-main">
                  <div className="option-title">
                    {item.name}{" "}
                    <span className={`health-badge health-${item.health ?? (item.enabled ? "enabled" : "disabled")}`}>
                      {healthLabel}
                    </span>
                  </div>
                  {item.error ? (
                    <div className="inline-error">{item.error}</div>
                  ) : item.description ? (
                    <div className="option-desc">{item.description}</div>
                  ) : null}
                </div>
                <div className="eco-actions">
                  <button
                    type="button"
                    className="sheet-link-btn"
                    onClick={() => void onToggle(item)}
                  >
                    {item.enabled ? "Disable" : "Enable"}
                  </button>
                  {item.removable && (
                    <button
                      type="button"
                      className="sheet-link-btn danger"
                      aria-label={`Delete ${item.name}`}
                      onClick={() => void onRemove(item)}
                    >
                      Delete
                    </button>
                  )}
                </div>
              </div>
            );
          })
        )}
      </div>
      {tab !== "extension" && (
      <form
        className="create-session-form"
        onSubmit={(event) => {
          event.preventDefault();
          if (!source.trim() || (tab === "mcp" && !name.trim())) return;
          setBusy(true);
          setErr("");
          void onAdd({ kind: tab, name: name.trim(), transport: tab === "mcp" ? transport : undefined, source: source.trim() })
            .then(() => {
              setName("");
              setSource("");
            })
            .catch((e: unknown) => setErr(e instanceof Error ? e.message : "Operation failed"))
            .finally(() => setBusy(false));
        }}
      >
        <div className="sheet-section">{tab === "mcp" ? "Connect MCP server" : "Install skill"}</div>
        <input
          className="dialog-input"
          value={name}
          placeholder={tab === "mcp" ? "Server name" : "Skill name (optional)"}
          onChange={(e) => setName(e.currentTarget.value)}
        />
        {tab === "mcp" && (
          <label className="config-select">
            <select value={transport} onChange={(e) => setTransport(e.currentTarget.value)}>
              <option value="stdio">stdio</option>
              <option value="http">http</option>
            </select>
          </label>
        )}
        <input
          className="dialog-input"
          value={source}
          placeholder={
            tab === "mcp"
              ? transport === "stdio"
                ? "Command (e.g. npx -y @modelcontextprotocol/server-filesystem /tmp)"
                : "HTTP URL (e.g. http://127.0.0.1:8080/mcp)"
              : "/absolute/path/to/skill-dir"
          }
          onChange={(e) => setSource(e.currentTarget.value)}
        />
        {err && <div className="inline-error">{err}</div>}
        <button className="create-session-submit" type="submit" disabled={busy || !source.trim() || (tab === "mcp" && !name.trim())}>
          {busy ? "Working…" : tab === "mcp" ? "Connect MCP" : "Install skill"}
        </button>
      </form>
      )}
    </>
  );
};

const ProvidersPanel: FC<{
  providers: readonly ProviderSummary[];
  onConnect: (params: { id: string; protocol?: string; baseUrl?: string; apiKey?: string }) => Promise<void>;
  onRemove: (id: string) => Promise<void>;
}> = ({ providers, onConnect, onRemove }) => {
  const [id, setId] = useState("openrouter");
  const [protocol, setProtocol] = useState("");
  const [baseUrl, setBaseUrl] = useState("");
  const [apiKey, setApiKey] = useState("");
  const [busy, setBusy] = useState(false);
  const [err, setErr] = useState("");

  return (
    <>
      <form
        className="create-session-form"
        onSubmit={(event) => {
          event.preventDefault();
          if (!id.trim()) return;
          setBusy(true);
          setErr("");
          void onConnect({
            id: id.trim(),
            protocol: protocol.trim() || undefined,
            baseUrl: baseUrl.trim() || undefined,
            apiKey: apiKey.trim() || undefined,
          })
            .then(() => setApiKey(""))
            .catch((e: unknown) => setErr(e instanceof Error ? e.message : "Failed to connect provider"))
            .finally(() => setBusy(false));
        }}
      >
        <div className="sheet-section">Connect provider</div>
        <input
          className="dialog-input"
          value={id}
          placeholder="Provider ID (e.g. openrouter, openai, anthropic, gemini)"
          onChange={(e) => setId(e.currentTarget.value)}
        />
        <input
          className="dialog-input"
          type="password"
          value={apiKey}
          placeholder="API key (leave blank for keyless local endpoint)"
          onChange={(e) => setApiKey(e.currentTarget.value)}
        />
        <input
          className="dialog-input"
          value={baseUrl}
          placeholder="Base URL override (optional, e.g. http://127.0.0.1:8080/v1)"
          onChange={(e) => setBaseUrl(e.currentTarget.value)}
        />
        <input
          className="dialog-input"
          value={protocol}
          placeholder="Protocol override (optional: openai-compatible, openai, anthropic, google)"
          onChange={(e) => setProtocol(e.currentTarget.value)}
        />
        {err && <div className="inline-error">{err}</div>}
        <button className="create-session-submit" type="submit" disabled={busy || !id.trim()}>
          {busy ? "Connecting…" : "Connect provider"}
        </button>
      </form>
      <div className="sheet-section">Configured providers</div>
      <div className="eco-list">
        {providers.filter((p) => p.connected).length === 0 ? (
          <div className="empty-sessions">No connected providers yet</div>
        ) : (
          providers
            .filter((p) => p.connected)
            .map((p) => (
              <div key={p.id} className="eco-row">
                <div className="option-main">
                  <div className="option-title">{p.name || p.id}</div>
                  <div className="option-desc">
                    {p.id} · {p.protocol}
                    {p.base_url ? ` · ${p.base_url}` : ""}
                  </div>
                </div>
                <button
                  type="button"
                  className="sheet-link-btn danger"
                  onClick={() => void onRemove(p.id)}
                >
                  Remove
                </button>
              </div>
            ))
        )}
      </div>
    </>
  );
};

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
  knownCwds = [],
  createError,
  creatingSession,
  defaultAgentId,
  hasActiveSession = false,
  activeSessionTitle = "Untitled session",
  onClose,
  onOpenSheet,
  onConfigChange,
  onCreateSession,
  onDeleteSession,
  onCloseSession,
  onForkSession,
  onCompactSession,
  providers = [],
  onConnectProvider,
  onRemoveProvider,
  ecosystemTab = "mcp",
  onChangeEcosystemTab,
  ecosystemItems = [],
  onToggleEcosystem,
  onRemoveEcosystem,
  onAddEcosystem,
  endpoint,
  onConnectEndpoint,
}) => {
  const [confirmDelete, setConfirmDelete] = useState(false);

  useEffect(() => {
    setConfirmDelete(false);
  }, [kind, activeSessionTitle]);

  return (
  <BottomSheet open={kind !== null} title={titleFor(kind)} description={descriptionFor(kind)} onClose={onClose}>
    {kind === "config" && (
      <ConfigOptions options={configOptions} onChange={onConfigChange} onOpenSheet={onOpenSheet} />
    )}
    {kind === "usage" &&
      (usage ? (
        <>
          <UsageMetric
            label="Context"
            value={`${(usage.used / 1000).toFixed(1)}k / ${usage.size > 0 ? `${(usage.size / 1000).toFixed(0)}k` : "—"}`}
            percentage={usage.size === 0 ? 0 : Math.round((usage.used / usage.size) * 100)}
          />
          {usage.cacheKnown && (() => {
            const uncached = usage.input ?? 0;
            const cached = usage.cacheRead ?? 0;
            const cacheWrite = usage.cacheWrite ?? 0;
            const promptTotal = uncached + cached + cacheWrite;
            const hitPct = promptTotal > 0 ? Math.round((cached / promptTotal) * 100) : 0;
            return (
              <UsageMetric
                label="Cache hit"
                value={`${hitPct}% · ${cached.toLocaleString()} cached / ${uncached.toLocaleString()} uncached`}
                percentage={hitPct}
              />
            );
          })()}
          {usage.inputKnown && !usage.cacheKnown && (
            <div className="sheet-section">
              Input · {(usage.inputTotal ?? usage.input ?? 0).toLocaleString()} tokens
            </div>
          )}
          {usage.outputKnown && (
            <div className="sheet-section">
              Output · {(usage.output ?? 0).toLocaleString()} tokens
              {usage.reasoningKnown ? ` (${(usage.reasoning ?? 0).toLocaleString()} reasoning)` : ""}
            </div>
          )}
          {!usage.outputKnown && usage.reasoningKnown && (
            <div className="sheet-section">
              Reasoning · {(usage.reasoning ?? 0).toLocaleString()} tokens
            </div>
          )}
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
                  {`rla · daemon${initialization?.info?.version ? ` · v${initialization.info.version}` : ""}`}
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
        {hasActiveSession && onForkSession && (
          <button className="option-row" type="button" onClick={onForkSession}>
            <div className="option-icon">
              <LinkIcon />
            </div>
            <div className="option-main">
              <div className="option-title">Fork session</div>
              <div className="option-desc">Branch conversation into a new session (/fork)</div>
            </div>
          </button>
        )}
        {hasActiveSession && onCompactSession && (
          <button className="option-row" type="button" onClick={onCompactSession}>
            <div className="option-icon">
              <ModelIcon />
            </div>
            <div className="option-main">
              <div className="option-title">Compact context</div>
              <div className="option-desc">Summarize older turns to free context (/compact)</div>
            </div>
          </button>
        )}
        {onOpenSheet && (
          <>
            <button className="option-row" type="button" onClick={() => onOpenSheet("ecosystem")}>
              <div className="option-icon">
                <ModelIcon />
              </div>
              <div className="option-main">
                <div className="option-title">Extensions (MCP, Skills &amp; Hooks)</div>
                <div className="option-desc">Inspect health, toggle, connect, or delete (/mcp, /skill, /extension)</div>
              </div>
            </button>
            <button className="option-row" type="button" onClick={() => onOpenSheet("providers")}>
              <div className="option-icon">
                <LinkIcon />
              </div>
              <div className="option-main">
                <div className="option-title">Providers &amp; Keys</div>
                <div className="option-desc">Connect API keys and custom endpoints (/connect)</div>
              </div>
            </button>
          </>
        )}
        {hasActiveSession && (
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
            {!confirmDelete ? (
              <button className="option-row danger-row" type="button" onClick={() => setConfirmDelete(true)}>
                <div className="option-icon">
                  <TrashIcon />
                </div>
                <div className="option-main">
                  <div className="option-title">Delete session</div>
                  <div className="option-desc">Permanently remove this session and its history</div>
                </div>
              </button>
            ) : (
              <div className="confirm-delete-box">
                <div className="option-title">Delete &ldquo;{activeSessionTitle}&rdquo;?</div>
                <div className="option-desc">This cannot be undone.</div>
                <div className="confirm-delete-actions">
                  <button
                    type="button"
                    className="sheet-link-btn danger"
                    onClick={() => {
                      setConfirmDelete(false);
                      onDeleteSession();
                    }}
                  >
                    Confirm delete
                  </button>
                  <button
                    type="button"
                    className="sheet-link-btn"
                    onClick={() => setConfirmDelete(false)}
                  >
                    Cancel
                  </button>
                </div>
              </div>
            )}
          </>
        )}
      </>
    )}
    {kind === "create" && (
      <CreateSessionForm
        agents={agents}
        cwd={defaultCwd}
        knownCwds={knownCwds}
        createError={createError}
        creating={creatingSession}
        agentId={defaultAgentId}
        onCreate={onCreateSession}
      />
    )}
    {kind === "ecosystem" && onChangeEcosystemTab && onToggleEcosystem && onRemoveEcosystem && onAddEcosystem && (
      <EcosystemPanel
        tab={ecosystemTab}
        onChangeTab={onChangeEcosystemTab}
        items={ecosystemItems}
        hasActiveSession={hasActiveSession}
        onToggle={onToggleEcosystem}
        onRemove={onRemoveEcosystem}
        onAdd={onAddEcosystem}
      />
    )}
    {kind === "providers" && onConnectProvider && onRemoveProvider && (
      <ProvidersPanel
        providers={providers}
        onConnect={onConnectProvider}
        onRemove={onRemoveProvider}
      />
    )}
    {kind === "tool" && toolCall && (
      <div className="tool-sheet-content">
        <ToolActivity toolCalls={[toolCall]} terminals={terminals} sheetDetail />
      </div>
    )}
  </BottomSheet>
  );
};
