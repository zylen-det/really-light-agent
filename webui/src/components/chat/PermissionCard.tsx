import { For, Show } from "solid-js";
import type { Component } from "solid-js";
import type { PendingPermission, ToolCallUpdate } from "../../types/acp";
import { ShieldIcon } from "../Icons";

interface PermissionCardProps {
  permission: PendingPermission;
  onSelect: (optionId: string) => void;
}

const subjectDetail = (permission: PendingPermission) => {
  const subject = permission.request.subject;
  if (!subject) return "";
  if (subject.type === "command" && typeof subject.command === "string") {
    return `${subject.command} · ${String(subject.cwd)}`;
  }
  if (subject.type === "tool_call" && "toolCall" in subject) {
    const toolCall = subject.toolCall as ToolCallUpdate;
    return toolCall.locations?.[0]?.path ?? toolCall.title ?? "";
  }
  return "";
};

const resultLabel = (permission: PendingPermission) => {
  const outcome = permission.response?.outcome;
  if (!outcome) return "";
  if (outcome.outcome === "cancelled") return "Cancelled";
  if (outcome.outcome === "selected" && "optionId" in outcome) {
    return permission.request.options.find((option) => option.optionId === outcome.optionId)?.name ?? "Selected";
  }
  return "Resolved";
};

export const PermissionCard: Component<PermissionCardProps> = (props) => (
  <div class={{ permission: true, resolved: Boolean(props.permission.response) }}>
    <div class="permission-main">
      <div class="permission-kicker"><ShieldIcon />Permission required</div>
      <div class="permission-title">{props.permission.request.title}</div>
      <Show when={props.permission.request.description}>
        <div class="permission-desc">{props.permission.request.description}</div>
      </Show>
      <Show when={subjectDetail(props.permission)}>
        <div class="command">{subjectDetail(props.permission)}</div>
      </Show>
    </div>
    <Show when={!props.permission.response} fallback={
      <div class="permission-resolved">{resultLabel(props.permission)} · session/request_permission resolved</div>
    }>
      <div class="permission-actions">
        <For each={props.permission.request.options}>
          {(option) => (
            <button
              class={option.kind.startsWith("allow") ? "allow" : "deny"}
              type="button"
              onClick={() => props.onSelect(option.optionId)}
            >
              {option.name}
            </button>
          )}
        </For>
      </div>
    </Show>
  </div>
);
