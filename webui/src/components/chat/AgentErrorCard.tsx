import { Show } from "solid-js";
import type { Component } from "solid-js";
import type { AgentError } from "../../types/acp";
import { ErrorIcon } from "../Icons";

const sourceLabel = (source: AgentError["source"]) => source === "rla-acp"
  ? "rla ACP"
  : "AgentBridge";

const kindLabel = (kind: AgentError["kind"]) => kind.replaceAll("_", " ");

export const AgentErrorCard: Component<{ error: AgentError }> = (props) => (
  <div class="agent-error-card" role="alert">
    <div class="agent-error-head">
      <span class="agent-error-icon"><ErrorIcon /></span>
      <span class="agent-error-title">Agent error</span>
      <span class="agent-error-source">{sourceLabel(props.error.source)}</span>
    </div>
    <div class="agent-error-message">{props.error.message}</div>
    <div class="agent-error-meta">
      <span>{props.error.phase}</span>
      <span>{kindLabel(props.error.kind)}</span>
      <Show when={props.error.statusCode !== undefined}><span>HTTP {props.error.statusCode}</span></Show>
      <Show when={props.error.code !== undefined}><span>Code {String(props.error.code)}</span></Show>
      <Show when={props.error.retryable === true}><span>Retryable</span></Show>
    </div>
  </div>
);
