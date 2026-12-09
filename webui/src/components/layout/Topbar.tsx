import type { CSSProperties, FC } from "react";
import type { AgentState, UsageUpdate } from "../../types/acp";
import { MenuIcon, MoreIcon } from "../Icons";

interface TopbarProps {
  agentState: AgentState;
  agentName: string;
  sessionTitle: string;
  workspace: string;
  usage?: UsageUpdate;
  onOpenSessions: () => void;
  onOpenUsage: () => void;
  onOpenSettings: () => void;
}

const stateLabel = (state: AgentState) =>
  state === "running" ? "Working" : state === "requires_action" ? "Waiting" : "Idle";

const usagePercentage = (usage: UsageUpdate) =>
  usage.size > 0 ? Math.min(100, Math.max(0, (usage.used / usage.size) * 100)) : 0;

export const Topbar: FC<TopbarProps> = ({
  agentState,
  agentName,
  sessionTitle,
  workspace,
  usage,
  onOpenSessions,
  onOpenUsage,
  onOpenSettings,
}) => (
  <header className="topbar">
    <div className="top-left">
      <button className="round sessions-btn" type="button" aria-label="Sessions" onClick={onOpenSessions}>
        <MenuIcon />
      </button>
      <div className="identity">
        <div className="identity-title">{sessionTitle}</div>
        <div className="identity-sub">
          <span className="dot" />
          <span>{stateLabel(agentState)}</span>
          <span aria-hidden="true">·</span>
          <span className="identity-agent">{agentName}</span>
          <span aria-hidden="true">·</span>
          <span className="identity-workspace">{workspace}</span>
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
          <span className="usage-text">{Math.round(usage.used / 1000)}k</span>
        </button>
      )}
      <button className="round" type="button" aria-label="Session settings" onClick={onOpenSettings}>
        <MoreIcon />
      </button>
    </div>
  </header>
);
