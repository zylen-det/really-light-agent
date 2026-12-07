import { Show } from "solid-js";
import type { Component } from "solid-js";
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

const stateLabel = (state: AgentState) => state === "running" ? "Working" : state === "requires_action" ? "Waiting" : "Idle";

const usagePercentage = (usage: UsageUpdate) => usage.size > 0
  ? Math.min(100, Math.max(0, usage.used / usage.size * 100))
  : 0;

export const Topbar: Component<TopbarProps> = (props) => (
  <header class="topbar">
    <div class="top-left">
      <button class="round" type="button" aria-label="Sessions" onClick={props.onOpenSessions}>
        <MenuIcon />
      </button>
      <div class="identity">
        <div class="identity-title">{props.sessionTitle}</div>
        <div class="identity-sub">
          <span class="dot" />
          <span>{stateLabel(props.agentState)}</span>
          <span aria-hidden="true">·</span>
          <span class="identity-agent">{props.agentName}</span>
          <span aria-hidden="true">·</span>
          <span class="identity-workspace">{props.workspace}</span>
        </div>
      </div>
    </div>
    <div class="top-right">
      <Show when={props.usage} keyed>
        {(usage) => (
          <button class="usage-chip" type="button" aria-label="Session usage" onClick={props.onOpenUsage}>
            <span
              class="usage-ring"
              style={{ "--usage-percentage": `${usagePercentage(usage)}%` }}
              role="progressbar"
              aria-label="Context usage"
              aria-valuemin="0"
              aria-valuemax="100"
              aria-valuenow={Math.round(usagePercentage(usage))}
            />
            <span class="usage-text">{Math.round(usage.used / 1000)}k</span>
          </button>
        )}
      </Show>
      <button class="round" type="button" aria-label="Session settings" onClick={props.onOpenSettings}>
        <MoreIcon />
      </button>
    </div>
  </header>
);
