import type { CSSProperties, FC } from "react";
import type { AgentState, ConnectionState, UsageUpdate } from "../../types/acp";
import { MenuIcon, MoreIcon, PlusIcon } from "../Icons";

interface TopbarProps {
  connection: ConnectionState;
  hasSession: boolean;
  agentState: AgentState;
  agentName: string;
  sessionTitle: string;
  workspace: string;
  usage?: UsageUpdate;
  onOpenSessions: () => void;
  onNewSession: () => void;
  onOpenUsage: () => void;
  onOpenSettings: () => void;
}

const stateLabel = (connection: ConnectionState, hasSession: boolean, state: AgentState) => {
  if (connection === "disconnected") return "Daemon disconnected";
  if (connection === "connecting") return "Connecting…";
  if (!hasSession) return "No active session";
  return state === "running" ? "Working" : state === "requires_action" ? "Waiting" : "Idle";
};

const formatCompactTokens = (value: number): string =>
  value >= 1000 ? `${Math.round(value / 1000)}k` : `${value}`;

const usagePercentage = (usage: UsageUpdate) =>
  usage.size > 0 ? Math.min(100, Math.max(0, (usage.used / usage.size) * 100)) : 0;

export const Topbar: FC<TopbarProps> = ({
  connection,
  hasSession,
  agentState,
  agentName,
  sessionTitle,
  workspace,
  usage,
  onOpenSessions,
  onNewSession,
  onOpenUsage,
  onOpenSettings,
}) => {
  const dotClass =
    connection === "disconnected"
      ? "dot disconnected"
      : connection === "connecting"
        ? "dot connecting"
        : !hasSession
          ? "dot inactive"
          : "dot";

  const title =
    connection !== "ready" && !hasSession
      ? "Really Light Agent"
      : hasSession
        ? sessionTitle
        : "Really Light Agent";

  return (
    <header className="topbar">
      <div className="top-left">
        <button className="round sessions-btn" type="button" aria-label="Sessions" onClick={onOpenSessions}>
          <MenuIcon />
        </button>
        <div className="identity">
          <div className="identity-title">{title}</div>
          <div className="identity-sub">
            <span className={dotClass} />
            <span>{stateLabel(connection, hasSession, agentState)}</span>
            {hasSession && (
              <>
                <span aria-hidden="true">·</span>
                <span className="identity-agent">{agentName}</span>
                {workspace && (
                  <>
                    <span aria-hidden="true">·</span>
                    <span className="identity-workspace">{workspace}</span>
                  </>
                )}
              </>
            )}
          </div>
        </div>
      </div>
      <div className="top-right">
        {usage && (
          <button className="usage-chip" type="button" aria-label="Session usage" onClick={onOpenUsage}>
            <span
              className="usage-ring"
              style={{ "--usage-percentage": `${usagePercentage(usage)}%` } as CSSProperties}
              role="progressbar"
              aria-label="Context usage"
              aria-valuemin={0}
              aria-valuemax={100}
              aria-valuenow={Math.round(usagePercentage(usage))}
            />
            <span className="usage-text">
              {usage.size > 0
                ? `${formatCompactTokens(usage.used)}/${formatCompactTokens(usage.size)}`
                : formatCompactTokens(usage.used)}
            </span>
          </button>
        )}
        <button
          className="round"
          type="button"
          aria-label="New session"
          title="New session"
          disabled={connection !== "ready"}
          onClick={onNewSession}
        >
          <PlusIcon />
        </button>
        <button className="round" type="button" aria-label="Session settings" onClick={onOpenSettings}>
          <MoreIcon />
        </button>
      </div>
    </header>
  );
};
