import type { FC } from "react";
import type { PlanEntry } from "../../types/acp";
import { CheckIcon } from "../Icons";

interface PlanCardProps {
  entries: readonly PlanEntry[];
}

const displayState = (status: string) =>
  status === "completed" ? "done" : status === "in_progress" ? "current" : "pending";

export const PlanCard: FC<PlanCardProps> = ({ entries }) => {
  const completed = entries.filter((entry) => entry.status === "completed").length;
  const progress = entries.length === 0 ? 0 : Math.round((completed / entries.length) * 100);

  return (
    <div className="plan">
      <div className="plan-top">
        <div className="plan-label">Plan</div>
        <div className="plan-progress">
          {completed} of {entries.length}
        </div>
      </div>
      <div className="plan-line">
        <span style={{ width: `${progress}%` }} />
      </div>
      <div className="plan-items">
        {entries.map((entry, index) => {
          const state = displayState(entry.status);
          return (
            <div key={`${entry.content}-${index}`} className="plan-item">
              <div className={`plan-state ${state}`}>{state === "done" && <CheckIcon />}</div>
              <div>
                <div className="plan-name">{entry.content}</div>
                <div className="plan-note">
                  {entry.priority} priority · {entry.status.replace("_", " ")}
                </div>
              </div>
            </div>
          );
        })}
      </div>
    </div>
  );
};
