import { For } from "solid-js";
import type { Component } from "solid-js";
import type { PlanEntry } from "../../types/acp";
import { CheckIcon } from "../Icons";

interface PlanCardProps {
  entries: readonly PlanEntry[];
}

export const PlanCard: Component<PlanCardProps> = (props) => {
  const completed = () => props.entries.filter((entry) => entry.status === "completed").length;
  const progress = () => props.entries.length === 0 ? 0 : Math.round(completed() / props.entries.length * 100);
  const displayState = (status: string) => status === "completed" ? "done" : status === "in_progress" ? "current" : "pending";

  return (
    <div class="plan">
      <div class="plan-top">
        <div class="plan-label">Plan</div>
        <div class="plan-progress">{completed()} of {props.entries.length}</div>
      </div>
      <div class="plan-line"><span style={{ width: `${progress()}%` }} /></div>
      <div class="plan-items">
        <For each={props.entries}>
          {(entry) => {
            const state = () => displayState(entry.status);
            return (
              <div class="plan-item">
                <div class={{ "plan-state": true, [state()]: true }}>{state() === "done" && <CheckIcon />}</div>
                <div>
                  <div class="plan-name">{entry.content}</div>
                  <div class="plan-note">{entry.priority} priority · {entry.status.replace("_", " ")}</div>
                </div>
              </div>
            );
          }}
        </For>
      </div>
    </div>
  );
};
