import type { FC } from "react";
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

export const PermissionCard: FC<PermissionCardProps> = ({ permission, onSelect }) => {
  const rawDetail = subjectDetail(permission);
  const detail = rawDetail && rawDetail !== permission.request.title ? rawDetail : "";

  return (
    <div className={["permission", permission.response && "resolved"].filter(Boolean).join(" ")}>
      <div className="permission-main">
        <div className="permission-kicker">
          <ShieldIcon />
          Permission required
        </div>
        <div className="permission-title">{permission.request.title}</div>
        {permission.request.description && (
          <div className="permission-desc">{permission.request.description}</div>
        )}
        {detail && <div className="command">{detail}</div>}
      </div>
      {!permission.response ? (
        <div className="permission-actions">
          {permission.request.options.map((option) => (
            <button
              key={option.optionId}
              className={option.kind.startsWith("allow") ? "allow" : "deny"}
              type="button"
              onClick={() => onSelect(option.optionId)}
            >
              {option.name}
            </button>
          ))}
        </div>
      ) : (
        <div className="permission-resolved">
          {resultLabel(permission)} · session/request_permission resolved
        </div>
      )}
    </div>
  );
};
