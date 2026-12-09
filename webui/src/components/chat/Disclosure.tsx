import { useRef, useState } from "react";
import type { FC, ReactNode } from "react";
import { CheckIcon, ChevronIcon } from "../Icons";

interface DisclosureProps {
  title: string;
  meta: ReactNode;
  icon: ReactNode;
  state?: "complete" | "running" | "failed";
  initiallyOpen?: boolean;
  onOpenChange?: (open: boolean) => void;
  onActivate?: () => void;
  children: ReactNode;
  onExpand?: (element: HTMLElement) => void;
}

export const Disclosure: FC<DisclosureProps> = ({
  title,
  meta,
  icon,
  state,
  initiallyOpen = false,
  onOpenChange,
  onActivate,
  children,
  onExpand,
}) => {
  const [open, setOpen] = useState(initiallyOpen);
  const rootRef = useRef<HTMLDivElement>(null);

  const toggle = () => {
    if (onActivate) {
      onActivate();
      return;
    }
    const expanding = !open;
    setOpen(expanding);
    onOpenChange?.(expanding);
    if (expanding && rootRef.current) onExpand?.(rootRef.current);
  };

  return (
    <div ref={rootRef} className={["disclosure", open && "open"].filter(Boolean).join(" ")}>
      <button
        className="disc-head"
        type="button"
        aria-expanded={open ? "true" : "false"}
        onClick={toggle}
      >
        <div className="disc-icon">{icon}</div>
        <div className="disc-copy">
          <div className="disc-title">{title}</div>
          <div className="disc-meta">
            {meta}
            {state && <span aria-hidden="true">·</span>}
            {state === "complete" && (
              <span className="status-ok" aria-label="Complete">
                <CheckIcon />
              </span>
            )}
            {state === "running" && <span className="status-spin" aria-label="Pending" />}
            {state === "failed" && (
              <span className="status-fail" aria-label="Failed">
                ×
              </span>
            )}
          </div>
        </div>
        <span className="direction-arrow tool-arrow">
          <ChevronIcon />
        </span>
      </button>
      <div className="disc-panel">
        <div className="disc-clip">
          <div className="disc-content">{children}</div>
        </div>
      </div>
    </div>
  );
};

interface ThinkingProps {
  title: string;
  children: ReactNode;
  onExpand?: (element: HTMLElement) => void;
}

export const Thinking: FC<ThinkingProps> = ({ title, children, onExpand }) => {
  const [open, setOpen] = useState(false);
  const rootRef = useRef<HTMLDivElement>(null);

  const toggle = () => {
    const expanding = !open;
    setOpen(expanding);
    if (expanding && rootRef.current) onExpand?.(rootRef.current);
  };

  return (
    <div ref={rootRef} className={["thinking", open && "open"].filter(Boolean).join(" ")}>
      <button
        className="thinking-summary"
        type="button"
        aria-expanded={open ? "true" : "false"}
        onClick={toggle}
      >
        {title}
        <span className="direction-arrow thinking-arrow" aria-hidden="true" />
      </button>
      <div className="thinking-panel">
        <div className="thinking-clip">
          <div className="thinking-body">{children}</div>
        </div>
      </div>
    </div>
  );
};
