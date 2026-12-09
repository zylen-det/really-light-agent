import type { FC } from "react";
import type { AgentError } from "../../types/acp";
import { ErrorIcon } from "../Icons";

const sourceLabel = (_source: AgentError["source"]) => "rla ACP";
const kindLabel = (kind: AgentError["kind"]) => kind.replaceAll("_", " ");

export const AgentErrorCard: FC<{ error: AgentError }> = ({ error }) => (
  <div className="agent-error-card" role="alert">
    <div className="agent-error-head">
      <span className="agent-error-icon">
        <ErrorIcon />
      </span>
      <span className="agent-error-title">Agent error</span>
      <span className="agent-error-source">{sourceLabel(error.source)}</span>
    </div>
    <div className="agent-error-message">{error.message}</div>
    <div className="agent-error-meta">
      <span>{error.phase}</span>
      <span>{kindLabel(error.kind)}</span>
      {error.statusCode !== undefined && <span>HTTP {error.statusCode}</span>}
      {error.code !== undefined && <span>Code {String(error.code)}</span>}
      {error.retryable === true && <span>Retryable</span>}
    </div>
  </div>
);
