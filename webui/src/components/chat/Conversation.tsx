import { createEffect, createMemo, createSignal, For, Match, onCleanup, onSettled, Show, Switch } from "solid-js";
import type { Accessor, Component, Setter } from "solid-js";
import {
  elementScroll,
  measureElement as measureVirtualElement,
  observeElementOffset,
  observeElementRect,
  Virtualizer,
} from "@tanstack/virtual-core";
import type { VirtualItem } from "@tanstack/virtual-core";
import { gsap } from "gsap";
import { marked } from "marked";
import DOMPurify from "dompurify";
import { requestIdKey } from "../../types/acp";
import type {
  AgentError,
  AgentState,
  ChatMessage,
  ContentBlock,
  ConversationItem,
  CreateElicitationResponse,
  PendingElicitation,
  PendingPermission,
  PlanView,
  TerminalView,
  ToolCallUpdate,
} from "../../types/acp";
import { CheckIcon, FileIcon } from "../Icons";
import { AgentErrorCard } from "./AgentErrorCard";
import { Thinking } from "./Disclosure";
import { ElicitationCard } from "./ElicitationCard";
import { PermissionCard } from "./PermissionCard";
import { PlanCard } from "./PlanCard";
import { ToolActivity } from "./ToolActivity";
import { BottomSheet } from "../layout/BottomSheet";

interface ConversationProps {
  timeline: readonly ConversationItem[];
  agentState: AgentState;
  messages: readonly ChatMessage[];
  errors: readonly AgentError[];
  plans: readonly PlanView[];
  toolCalls: readonly ToolCallUpdate[];
  terminals: readonly TerminalView[];
  permissions: readonly PendingPermission[];
  elicitations: readonly PendingElicitation[];
  onScrollerReady: (scroller: ConversationScroller) => void;
  onScrollStateChange: (showScrollToBottom: boolean) => void;
  onLoadOlder?: () => void;
  onResolvePermission: (requestId: PendingPermission["requestId"], optionId: string) => void;
  onRespondElicitation: (requestId: PendingElicitation["requestId"], response: CreateElicitationResponse) => void;
}

export interface ConversationScroller {
  scrollToLatest: (behavior?: "auto" | "smooth") => void;
  reset: () => void;
  syncLayout: () => void;
}

type ConversationRow =
  | { kind: "date"; key: string }
  | { kind: "timeline"; key: string; item: ConversationItem }
  | { kind: "elicitation"; key: string; elicitation: PendingElicitation }
  | { kind: "typing"; key: string };

type RenderedVirtualRow = {
  key: VirtualItem["key"];
  index: Accessor<number>;
  setIndex: Setter<number>;
};

const contentText = (block: ContentBlock) => block.type === "text" && "text" in block ? String(block.text) : undefined;
const resourceLink = (block: ContentBlock) => block.type === "resource_link" && "uri" in block && "name" in block ? block : undefined;
type RenderBlock = { kind: "text"; text: string } | { kind: "resource"; block: ContentBlock } | { kind: "image"; data: string; mimeType: string };

const renderBlocks = (content: readonly ContentBlock[]) => content.reduce<RenderBlock[]>((blocks, block) => {
  const text = contentText(block);
  if (text !== undefined) {
    const previous = blocks.at(-1);
    if (previous?.kind === "text") previous.text += text;
    else blocks.push({ kind: "text", text });
  } else if (block.type === "image" && "data" in block && typeof block.data === "string" && "mimeType" in block && typeof block.mimeType === "string" && ["image/png", "image/jpeg", "image/gif", "image/webp"].includes(block.mimeType)) {
    blocks.push({ kind: "image", data: block.data, mimeType: block.mimeType });
  } else if (resourceLink(block)) {
    blocks.push({ kind: "resource", block });
  }
  return blocks;
}, []);

// marked is framework-agnostic (solid-markdown only supports Solid v1 runtime).
// DOMPurify strips any raw HTML / scripts from agent output; links open in a new tab.
marked.setOptions({ gfm: true, breaks: true });
DOMPurify.addHook("afterSanitizeAttributes", (node) => {
  if (node.tagName === "A") {
    node.setAttribute("target", "_blank");
    node.setAttribute("rel", "noopener noreferrer");
  }
});

const MarkdownText: Component<{ text: string; streaming?: boolean }> = (props) => {
  const html = createMemo(() => DOMPurify.sanitize(marked.parse(props.text, { async: false }) as string));
  return (
    <div class={["md", { "stream-cursor": Boolean(props.streaming) }]} innerHTML={html()} />
  );
};

const MessageContent: Component<{ message: ChatMessage }> = (props) => (
  <For each={renderBlocks(props.message.content)}>
    {(block) => (
      <Show when={block.kind === "image" ? block : undefined} keyed fallback={<Show when={block.kind === "resource" ? resourceLink(block.block) : undefined} keyed fallback={
        <Show
          when={props.message.role === "user"}
          fallback={<MarkdownText text={block.kind === "text" ? block.text : ""} streaming={props.message.streaming} />}
        >
          <p class={{ "stream-cursor": Boolean(props.message.streaming) }} style={{ "white-space": "pre-wrap" }}>
            {block.kind === "text" ? block.text : ""}
          </p>
        </Show>
      }>
        {(resource) => (
          <div class={props.message.role === "user" ? "attach-inline" : "result-area"}>
            <div class={props.message.role === "user" ? "file-pill" : "resource"}>
              <div class={props.message.role === "user" ? "file-icon" : "resource-icon"}><FileIcon /></div>
              <div>
                <div class={props.message.role === "user" ? "file-name" : "resource-name"}>{String(resource.name)}</div>
                <div class={props.message.role === "user" ? "file-meta" : "resource-meta"}>
                  {resource.mimeType ?? "Resource"}{typeof resource.size === "number" ? ` · ${(resource.size / 1000).toFixed(1)} KB` : resource.title ? ` · ${resource.title}` : ""}
                </div>
              </div>
              <Show when={props.message.role !== "user"}><span class="resource-check"><CheckIcon /></span></Show>
            </div>
          </div>
        )}
      </Show>}>
        {(image) => <img class="attachment-image" src={`data:${image.mimeType};base64,${image.data}`} alt="Attached image" />}
      </Show>
    )}
  </For>
);

export const Conversation: Component<ConversationProps> = (props) => {
  let chatElement: HTMLElement | undefined;
  let expansionScrollTween: gsap.core.Tween | undefined;
  let followingLatest = true;
  const expandedToolCalls = new Set<string>();
  const [sheetToolId, setSheetToolId] = createSignal<string>();
  const sheetTool = () => props.toolCalls.find((tool) => tool.toolCallId === sheetToolId());

  const rows = createMemo<ConversationRow[]>(() => {
    const conversationRows: ConversationRow[] = [
      { kind: "date", key: "session-date" },
      ...props.timeline.map((item) => ({
        kind: "timeline" as const,
        key: `timeline:${item.kind}:${item.id}`,
        item,
      })),
      ...props.elicitations
        .filter((candidate) => !("sessionId" in candidate.request))
        .map((elicitation) => ({
          kind: "elicitation" as const,
          key: `global-elicitation:${requestIdKey(elicitation.requestId)}`,
          elicitation,
        })),
    ];
    if (props.agentState === "running" && !props.messages.some((message) => message.streaming)) {
      conversationRows.push({ kind: "typing", key: "agent-typing" });
    }
    return conversationRows;
  });

  const [scrollElement, setScrollElement] = createSignal<HTMLElement>();
  const [renderedRows, setRenderedRows] = createSignal<RenderedVirtualRow[]>([]);
  const virtualRowsByKey = new Map<VirtualItem["key"], RenderedVirtualRow>();
  const animatingVirtualRows = new WeakSet<HTMLDivElement>();
  const [paddingBefore, setPaddingBefore] = createSignal(0);
  const [paddingAfter, setPaddingAfter] = createSignal(0);

  const syncVirtualState = (instance: Virtualizer<HTMLElement, HTMLDivElement>) => {
    instance._willUpdate();
    const items = instance.getVirtualItems();
    const nextRows = items.map((item) => {
      let rendered = virtualRowsByKey.get(item.key);
      if (!rendered) {
        const [index, setIndex] = createSignal(item.index);
        rendered = { key: item.key, index, setIndex };
        virtualRowsByKey.set(item.key, rendered);
      } else {
        rendered.setIndex(item.index);
      }
      return rendered;
    });

    // Only the mounted range is virtualized. Rows inside that range remain in
    // normal document flow, so expanding content moves its siblings through
    // native layout instead of a ResizeObserver -> JS `top` update each frame.
    const first = items[0];
    const last = items.at(-1);
    setPaddingBefore(first?.start ?? 0);
    setPaddingAfter(last ? Math.max(0, instance.getTotalSize() - last.end) : 0);
    setRenderedRows((current) => current.length === nextRows.length && current.every((row, index) => row === nextRows[index])
      ? current
      : nextRows);

    const visibleKeys = new Set(nextRows.map((row) => row.key));
    for (const key of virtualRowsByKey.keys()) {
      if (!visibleKeys.has(key)) virtualRowsByKey.delete(key);
    }

    const atEnd = instance.isAtEnd(24);
    if (atEnd) followingLatest = true;
    else if (instance.scrollDirection === "backward") followingLatest = false;
    props.onScrollStateChange(!followingLatest && !atEnd);
    if (instance.scrollDirection === "backward" && (items[0]?.index ?? 1) <= 1) props.onLoadOlder?.();
  };

  const virtualizerOptions = (
    currentRows: readonly ConversationRow[],
    currentScrollElement?: HTMLElement,
  ) => ({
    count: currentRows.length,
    getScrollElement: () => currentScrollElement ?? null,
    estimateSize: (index: number) => {
      const row = currentRows[index];
      if (row?.kind === "date") return 66;
      if (row?.kind === "typing") return 48;
      if (row?.kind === "timeline" && row.item.kind === "tool") return 72;
      return 112;
    },
    getItemKey: (index: number) => currentRows[index]?.key ?? index,
    // When virtualization is enabled after the user has already scrolled,
    // preserve the viewport's current position instead of letting the
    // virtualizer's default initial offset reset it to the top.
    initialOffset: () => currentScrollElement?.scrollTop ?? 0,
    overscan: 4,
    anchorTo: "end" as const,
    followOnAppend: "auto" as const,
    scrollEndThreshold: 24,
    shouldAdjustScrollPositionOnItemSizeChange: (_item: VirtualItem, _delta: number, instance: Virtualizer<HTMLElement, HTMLDivElement>) => {
      const viewportHeight = instance.scrollRect?.height ?? 0;
      const scrollOffset = instance.scrollOffset ?? 0;
      const remainingDistance = instance.getTotalSize() - (scrollOffset + viewportHeight);
      return remainingDistance > 24;
    },
    useAnimationFrameWithResizeObserver: true,
    measureElement: (
      element: HTMLDivElement,
      entry: ResizeObserverEntry | undefined,
      instance: Virtualizer<HTMLElement, HTMLDivElement>,
    ) => {
      if (entry && animatingVirtualRows.has(element)) {
        const index = instance.indexFromElement(element);
        const key = instance.options.getItemKey(index);
        const cached = instance.itemSizeCache.get(key);
        if (cached !== undefined) return cached;
      }
      return measureVirtualElement(element, entry, instance);
    },
    paddingStart: 37,
    observeElementRect,
    observeElementOffset,
    scrollToFn: elementScroll,
    onChange: syncVirtualState,
  });

  const rowVirtualizer = new Virtualizer<HTMLElement, HTMLDivElement>(virtualizerOptions([]));

  createEffect(
    () => [rows(), scrollElement()] as const,
    ([currentRows, currentScrollElement]) => {
      rowVirtualizer.setOptions(virtualizerOptions(currentRows, currentScrollElement));
      syncVirtualState(rowVirtualizer);
    },
  );

  const cleanupVirtualizer = rowVirtualizer._didMount();
  onCleanup(cleanupVirtualizer);

  const scrollToLatest = (behavior: "auto" | "smooth" = "smooth") => {
    followingLatest = true;
    props.onScrollStateChange(false);
    onSettled(() => rowVirtualizer.scrollToEnd({ behavior }));
  };

  const reset = () => {
    expandedToolCalls.clear();
    setSheetToolId(undefined);
    followingLatest = true;
    props.onScrollStateChange(false);
    onSettled(() => rowVirtualizer.scrollToOffset(0, { behavior: "auto" }));
  };

  const syncLayout = () => {
    if (followingLatest) scrollToLatest("auto");
  };

  const setChatRef = (element: HTMLElement) => {
    chatElement = element;
    setScrollElement(element);
    props.onScrollerReady({ scrollToLatest, reset, syncLayout });
  };

  const stopFollowingOnIntent = () => {
    if (rowVirtualizer.isAtEnd(24)) return;
    followingLatest = false;
    rowVirtualizer.scrollToOffset(rowVirtualizer.scrollOffset ?? 0, { behavior: "auto" });
    props.onScrollStateChange(true);
  };

  const disclosureTransitionRow = (event: TransitionEvent) => {
    if (event.propertyName !== "grid-template-rows" || !(event.target instanceof HTMLElement)) return;
    if (!event.target.matches(".disc-panel, .thinking-panel")) return;
    return event.target.closest<HTMLDivElement>(".virtual-row") ?? undefined;
  };

  const startDisclosureTransition = (event: TransitionEvent) => {
    const row = disclosureTransitionRow(event);
    if (row) animatingVirtualRows.add(row);
  };

  const finishDisclosureTransition = (event: TransitionEvent) => {
    const row = disclosureTransitionRow(event);
    if (!row) return;
    animatingVirtualRows.delete(row);
    const index = Number(row.dataset.index);
    if (row.isConnected && Number.isInteger(index)) {
      rowVirtualizer.resizeItem(index, row.getBoundingClientRect().height);
    }
  };

  const finishExpansionScroll = () => {
    chatElement?.classList.remove("syncing-expansion");
    expansionScrollTween = undefined;
  };

  const revealExpandedContent = (target: HTMLElement) => {
    expansionScrollTween?.kill();
    finishExpansionScroll();
    const scrollElement = chatElement;
    if (!scrollElement) return;

    const panel = target.querySelector<HTMLElement>(".disc-panel, .thinking-panel");
    const clip = target.querySelector<HTMLElement>(".disc-clip, .thinking-clip");
    if (!panel || !clip) return;

    const expandedBy = Math.max(0, clip.scrollHeight - panel.getBoundingClientRect().height);
    const chatBounds = scrollElement.getBoundingClientRect();
    const bottomPadding = Number.parseFloat(getComputedStyle(scrollElement).paddingBottom) || 0;
    const visibleBottom = chatBounds.bottom - bottomPadding;
    const finalOverflow = target.getBoundingClientRect().bottom + expandedBy - visibleBottom;
    if (finalOverflow <= 0) return;

    const futureMaxScrollTop = Math.max(0, scrollElement.scrollHeight + expandedBy - scrollElement.clientHeight);
    const destination = Math.min(futureMaxScrollTop, scrollElement.scrollTop + finalOverflow);
    const reducedMotion = window.matchMedia("(prefers-reduced-motion: reduce)").matches;
    const duration = reducedMotion ? 0.01 : target.classList.contains("thinking") ? 0.34 : 0.42;

    scrollElement.classList.add("syncing-expansion");
    expansionScrollTween = gsap.to(scrollElement, {
      scrollTop: destination,
      duration,
      ease: "power3.out",
      overwrite: "auto",
      onComplete: finishExpansionScroll,
      onInterrupt: finishExpansionScroll,
    });
  };

  const renderTimelineItem = (item: ConversationItem) => {
    const message = () => props.messages.find((candidate) => candidate.id === item.id);
    const error = () => props.errors.find((candidate) => candidate.errorId === item.id);
    const plan = () => props.plans.find((candidate) => candidate.planId === item.id);
    const toolCall = () => props.toolCalls.find((candidate) => candidate.toolCallId === item.id);
    const permission = () => props.permissions.find((candidate) => requestIdKey(candidate.requestId) === item.id);
    const elicitation = () => props.elicitations.find((candidate) => requestIdKey(candidate.requestId) === item.id);
    return (
      <Switch>
        <Match when={item.kind === "message" && message()} keyed>
          {(current) => (
            <Show when={current.role === "thought"} fallback={
              <div class={{ message: true, user: current.role === "user" }}>
                <Show when={current.role === "user"} fallback={
                  <div class="assistant"><MessageContent message={current} /></div>
                }>
                  <div class="user-bubble"><MessageContent message={current} /></div>
                </Show>
              </div>
            }>
              <div class="message"><div class="assistant">
                <Thinking title="Agent thought" onExpand={revealExpandedContent}><MessageContent message={current} /></Thinking>
              </div></div>
            </Show>
          )}
        </Match>
        <Match when={item.kind === "error" && error()} keyed>
          {(current) => <div class="message"><div class="assistant"><AgentErrorCard error={current} /></div></div>}
        </Match>
        <Match when={item.kind === "plan" && plan()} keyed>
          {(current) => <div class="message"><div class="assistant"><PlanCard entries={current.entries} /></div></div>}
        </Match>
        <Match when={item.kind === "tool" && toolCall()} keyed>
          {(current) => <div class="message"><div class="assistant"><ToolActivity toolCalls={[current]} terminals={props.terminals} onExpand={revealExpandedContent} onOpenMobile={setSheetToolId} isOpen={(id) => expandedToolCalls.has(id)} onOpenChange={(id, open) => { if (open) expandedToolCalls.add(id); else expandedToolCalls.delete(id); }} /></div></div>}
        </Match>
        <Match when={item.kind === "permission" && permission()} keyed>
          {(current) => <div class="message"><div class="assistant"><PermissionCard permission={current} onSelect={(optionId) => props.onResolvePermission(current.requestId, optionId)} /></div></div>}
        </Match>
        <Match when={item.kind === "elicitation" && elicitation()} keyed>
          {(current) => <div class="message"><div class="assistant"><ElicitationCard elicitation={current} onRespond={(response) => props.onRespondElicitation(current.requestId, response)} /></div></div>}
        </Match>
      </Switch>
    );
  };

  onCleanup(() => {
    expansionScrollTween?.kill();
    chatElement?.classList.remove("syncing-expansion");
    virtualRowsByKey.clear();
  });

  return (
    <main
      class="chat"
      ref={setChatRef}
      onWheel={() => {
        stopFollowingOnIntent();
        if ((chatElement?.scrollTop ?? 1) <= 8) props.onLoadOlder?.();
      }}
      onPointerDown={() => {
        stopFollowingOnIntent();
        if ((chatElement?.scrollTop ?? 1) <= 8) props.onLoadOlder?.();
      }}
      onTransitionRun={startDisclosureTransition}
      onTransitionEnd={finishDisclosureTransition}
      onTransitionCancel={finishDisclosureTransition}
    >
      <div class="thread">
        <div class="virtual-spacer" style={{ height: `${paddingBefore()}px` }} aria-hidden="true" />
        <For each={renderedRows()}>
          {(virtualRow) => {
            const row = () => rows()[virtualRow.index()];
            return (
              <div
                class="virtual-row"
                data-index={virtualRow.index()}
                ref={(element) => {
                  // Solid invokes refs before applying attributes or children.
                  // Defer so TanStack sees both the index and final row content.
                  queueMicrotask(() => {
                    if (element.isConnected) rowVirtualizer.measureElement(element);
                  });
                }}
              >
                <Switch>
                  <Match when={row()?.kind === "date"}>
                    <div class="date">ACP v2 session</div>
                  </Match>
                  <Match when={row()?.kind === "timeline" ? row() as Extract<ConversationRow, { kind: "timeline" }> : undefined} keyed>
                    {(current) => renderTimelineItem(current.item)}
                  </Match>
                  <Match when={row()?.kind === "elicitation" ? row() as Extract<ConversationRow, { kind: "elicitation" }> : undefined} keyed>
                    {(current) => (
                      <div class="message"><div class="assistant">
                        <ElicitationCard elicitation={current.elicitation} onRespond={(response) => props.onRespondElicitation(current.elicitation.requestId, response)} />
                      </div></div>
                    )}
                  </Match>
                  <Match when={row()?.kind === "typing"}>
                    <div class="message"><div class="assistant">
                      <div class="typing" role="status" aria-label="Agent is working"><i /><i /><i /></div>
                    </div></div>
                  </Match>
                </Switch>
              </div>
            );
          }}
        </For>
        <div class="virtual-spacer" style={{ height: `${paddingAfter()}px` }} aria-hidden="true" />
      </div>
      <BottomSheet open={Boolean(sheetTool())} title="Tool call" description="" onClose={() => setSheetToolId(undefined)}>
        <div class="tool-sheet-content">
          <button class="tool-sheet-close" type="button" aria-label="Close tool details" onClick={() => setSheetToolId(undefined)}>×</button>
          <Show when={sheetTool()} keyed>{(tool) => <ToolActivity toolCalls={[tool]} terminals={props.terminals} sheetDetail />}</Show>
        </div>
      </BottomSheet>
    </main>
  );
};
