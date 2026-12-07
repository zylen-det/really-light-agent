import { createSignal, Show, untrack } from "solid-js";
import type { Component, Element } from "solid-js";
import { CheckIcon, ChevronIcon } from "../Icons";

interface DisclosureProps {
  title: string;
  meta: string | Element;
  icon: Element;
  state?: "complete" | "running" | "failed";
  initiallyOpen?: boolean;
  onOpenChange?: (open: boolean) => void;
  onActivate?: () => void;
  children: Element;
  onExpand?: (element: HTMLElement) => void;
}

export const Disclosure: Component<DisclosureProps> = (props) => {
  const [open, setOpen] = createSignal(untrack(() => props.initiallyOpen ?? false));
  let root!: HTMLDivElement;

  const toggle = () => {
    if (props.onActivate) { props.onActivate(); return; }
    const expanding = !open();
    setOpen(expanding);
    props.onOpenChange?.(expanding);
    if (expanding) props.onExpand?.(root);
  };

  return (
    <div ref={root} class={{ disclosure: true, open: open() }}>
      <button class="disc-head" type="button" aria-expanded={open() ? "true" : "false"} onClick={toggle}>
        <div class="disc-icon">{props.icon}</div>
        <div class="disc-copy">
          <div class="disc-title">{props.title}</div>
          <div class="disc-meta">
            {props.meta}
            <Show when={props.state}><span aria-hidden="true">·</span></Show>
            <Show when={props.state === "complete"}><span class="status-ok" aria-label="Complete"><CheckIcon /></span></Show>
            <Show when={props.state === "running"}><span class="status-spin" aria-label="Pending" /></Show>
            <Show when={props.state === "failed"}><span class="status-fail" aria-label="Failed">×</span></Show>
          </div>
        </div>
        <span class="direction-arrow tool-arrow"><ChevronIcon /></span>
      </button>
      <div class="disc-panel"><div class="disc-clip"><div class="disc-content">{props.children}</div></div></div>
    </div>
  );
};

interface ThinkingProps {
  title: string;
  children: Element;
  onExpand?: (element: HTMLElement) => void;
}

export const Thinking: Component<ThinkingProps> = (props) => {
  const [open, setOpen] = createSignal(false);
  let root!: HTMLDivElement;

  const toggle = () => {
    const expanding = !open();
    setOpen(expanding);
    if (expanding) props.onExpand?.(root);
  };

  return (
    <div ref={root} class={{ thinking: true, open: open() }}>
      <button
        class="thinking-summary"
        type="button"
        aria-expanded={open() ? "true" : "false"}
        onClick={toggle}
      >
        {props.title}
        <span class="direction-arrow thinking-arrow" aria-hidden="true" />
      </button>
      <div class="thinking-panel">
        <div class="thinking-clip">
          <div class="thinking-body">{props.children}</div>
        </div>
      </div>
    </div>
  );
};
