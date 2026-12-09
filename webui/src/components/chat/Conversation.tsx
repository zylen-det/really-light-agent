import { createContext, useContext, useEffect, useLayoutEffect, useMemo, useRef, useState } from "react";
import type { FC } from "react";
import { MessagePrimitive, ThreadPrimitive, useAuiState } from "@assistant-ui/react";
import { gsap } from "gsap";
import { marked } from "marked";
import DOMPurify from "dompurify";
import { requestIdKey } from "../../types/acp";
import type {
  AgentError,
  AgentState,
  ChatMessage,
  ContentBlock,
  CreateElicitationResponse,
  PendingElicitation,
  PendingPermission,
  PlanView,
  TerminalView,
  ToolCallUpdate,
} from "../../types/acp";
import { CheckIcon, DownIcon, FileIcon } from "../Icons";
import { AgentErrorCard } from "./AgentErrorCard";
import { Thinking } from "./Disclosure";
import { ElicitationCard } from "./ElicitationCard";
import { PermissionCard } from "./PermissionCard";
import { PlanCard } from "./PlanCard";
import { ToolActivity } from "./ToolActivity";
import { BottomSheet } from "../layout/BottomSheet";

marked.setOptions({ gfm: true, breaks: true });
DOMPurify.addHook("afterSanitizeAttributes", (node) => {
  if (node.tagName === "A") {
    node.setAttribute("target", "_blank");
    node.setAttribute("rel", "noopener noreferrer");
  }
});

const MarkdownText: FC<{ text: string; streaming?: boolean }> = ({ text, streaming }) => {
  const html = useMemo(
    () => DOMPurify.sanitize(marked.parse(text, { async: false }) as string),
    [text],
  );
  return (
    <div
      className={["md", streaming && "stream-cursor"].filter(Boolean).join(" ")}
      dangerouslySetInnerHTML={{ __html: html }}
    />
  );
};

interface ConversationDataContextValue {
  messages: readonly ChatMessage[];
  errors: readonly AgentError[];
  plans: readonly PlanView[];
  toolCalls: readonly ToolCallUpdate[];
  terminals: readonly TerminalView[];
  permissions: readonly PendingPermission[];
  elicitations: readonly PendingElicitation[];
  expandedToolCalls: Set<string>;
  onExpandElement: (target: HTMLElement) => void;
  onOpenMobileTool: (toolCallId: string) => void;
  onResolvePermission: (requestId: PendingPermission["requestId"], optionId: string) => void;
  onRespondElicitation: (
    requestId: PendingElicitation["requestId"],
    response: CreateElicitationResponse,
  ) => void;
}

const ConversationDataContext = createContext<ConversationDataContextValue | null>(null);

const useConversationData = () => {
  const ctx = useContext(ConversationDataContext);
  if (!ctx) throw new Error("Missing ConversationDataContext");
  return ctx;
};

type ResourceBlock = Extract<ContentBlock, { type: "resource_link" }>;

const ResourcePill: FC<{ role: "user" | "assistant" | "thought"; resource: ResourceBlock }> = ({
  role,
  resource,
}) => (
  <div className={role === "user" ? "attach-inline" : "result-area"}>
    <div className={role === "user" ? "file-pill" : "resource"}>
      <div className={role === "user" ? "file-icon" : "resource-icon"}>
        <FileIcon />
      </div>
      <div>
        <div className={role === "user" ? "file-name" : "resource-name"}>
          {String(resource.name)}
        </div>
        <div className={role === "user" ? "file-meta" : "resource-meta"}>
          {resource.mimeType ?? "Resource"}
          {typeof resource.size === "number"
            ? ` · ${(resource.size / 1000).toFixed(1)} KB`
            : resource.title
              ? ` · ${resource.title}`
              : ""}
        </div>
      </div>
      {role !== "user" && (
        <span className="resource-check">
          <CheckIcon />
        </span>
      )}
    </div>
  </div>
);

const ConversationMessage: FC = () => {
  const data = useConversationData();
  const role = useAuiState((s) => s.message.role);
  const status = useAuiState((s) => s.message.status);
  const isStreaming = status?.type === "running";

  return (
    <MessagePrimitive.Root className={["message", role === "user" && "user"].filter(Boolean).join(" ")}>
      <div className={role === "user" ? "user-bubble" : "assistant"}>
        <MessagePrimitive.Parts>
          {({ part }) => {
            if (part.type === "text") {
              if (role === "user") {
                return (
                  <p
                    className={isStreaming ? "stream-cursor" : undefined}
                    style={{ whiteSpace: "pre-wrap" }}
                  >
                    {part.text}
                  </p>
                );
              }
              return <MarkdownText text={part.text} streaming={isStreaming} />;
            }

            if (part.type === "reasoning") {
              return (
                <Thinking title="Agent thought" onExpand={data.onExpandElement}>
                  <MarkdownText text={part.text} streaming={isStreaming} />
                </Thinking>
              );
            }

            if (part.type === "image") {
              return <img className="attachment-image" src={part.image} alt="Attached image" />;
            }

            if (part.type === "data") {
              const payload = part.data as Record<string, unknown>;
              if (part.name === "acp-resource") {
                return (
                  <ResourcePill
                    role={payload.role as "user" | "assistant" | "thought"}
                    resource={payload.resource as ResourceBlock}
                  />
                );
              }
              if (part.name === "acp-tool") {
                const toolCall = data.toolCalls.find(
                  (candidate) => candidate.toolCallId === payload.toolCallId,
                );
                if (!toolCall) return null;
                return (
                  <ToolActivity
                    toolCalls={[toolCall]}
                    terminals={data.terminals}
                    onExpand={data.onExpandElement}
                    onOpenMobile={data.onOpenMobileTool}
                    isOpen={(id) => data.expandedToolCalls.has(id)}
                    onOpenChange={(id, open) => {
                      if (open) data.expandedToolCalls.add(id);
                      else data.expandedToolCalls.delete(id);
                    }}
                  />
                );
              }
              if (part.name === "acp-plan") {
                const plan = data.plans.find((candidate) => candidate.planId === payload.planId);
                if (!plan) return null;
                return <PlanCard entries={plan.entries} />;
              }
              if (part.name === "acp-permission") {
                const permission = data.permissions.find(
                  (candidate) => requestIdKey(candidate.requestId) === payload.key,
                );
                if (!permission) return null;
                return (
                  <PermissionCard
                    permission={permission}
                    onSelect={(optionId) =>
                      data.onResolvePermission(permission.requestId, optionId)
                    }
                  />
                );
              }
              if (part.name === "acp-elicitation") {
                const elicitation = data.elicitations.find(
                  (candidate) => requestIdKey(candidate.requestId) === payload.key,
                );
                if (!elicitation) return null;
                return (
                  <ElicitationCard
                    elicitation={elicitation}
                    onRespond={(response) =>
                      data.onRespondElicitation(elicitation.requestId, response)
                    }
                  />
                );
              }
              if (part.name === "acp-error") {
                const error = data.errors.find((candidate) => candidate.errorId === payload.errorId);
                if (!error) return null;
                return <AgentErrorCard error={error} />;
              }
            }

            return null;
          }}
        </MessagePrimitive.Parts>
      </div>
    </MessagePrimitive.Root>
  );
};

const ScrollToBottomButton: FC = () => (
  <ThreadPrimitive.ScrollToBottom
    behavior="smooth"
    className="scroll-to-bottom"
    aria-label="Go to latest message"
  >
    <DownIcon />
  </ThreadPrimitive.ScrollToBottom>
);

export interface ConversationScroller {
  scrollToLatest: (behavior?: "auto" | "smooth") => void;
  reset: () => void;
  syncLayout: () => void;
}

interface ConversationProps {
  agentState: AgentState;
  snapToken: number;
  messages: readonly ChatMessage[];
  errors: readonly AgentError[];
  plans: readonly PlanView[];
  toolCalls: readonly ToolCallUpdate[];
  terminals: readonly TerminalView[];
  permissions: readonly PendingPermission[];
  elicitations: readonly PendingElicitation[];
  onScrollerReady: (scroller: ConversationScroller) => void;
  onLoadOlder?: () => void;
  onResolvePermission: (requestId: PendingPermission["requestId"], optionId: string) => void;
  onRespondElicitation: (
    requestId: PendingElicitation["requestId"],
    response: CreateElicitationResponse,
  ) => void;
}

export const Conversation: FC<ConversationProps> = ({
  agentState,
  snapToken,
  messages,
  errors,
  plans,
  toolCalls,
  terminals,
  permissions,
  elicitations,
  onScrollerReady,
  onLoadOlder,
  onResolvePermission,
  onRespondElicitation,
}) => {
  const chatRef = useRef<HTMLDivElement>(null);
  const expansionScrollTweenRef = useRef<gsap.core.Tween | undefined>(undefined);
  const expandedToolCallsRef = useRef(new Set<string>());
  const scrollAnchorRef = useRef<{ scrollHeight: number; scrollTop: number } | null>(null);
  const [sheetToolId, setSheetToolId] = useState<string>();
  const sheetTool = toolCalls.find((tool) => tool.toolCallId === sheetToolId);

  useLayoutEffect(() => {
    const el = chatRef.current;
    if (!el || snapToken === 0) return;
    scrollAnchorRef.current = null;
    el.scrollTop = el.scrollHeight;
  }, [snapToken]);

  useLayoutEffect(() => {
    const el = chatRef.current;
    const anchor = scrollAnchorRef.current;
    if (!el || !anchor) return;
    const delta = el.scrollHeight - anchor.scrollHeight;
    if (delta > 0) {
      el.scrollTop = anchor.scrollTop + delta;
      scrollAnchorRef.current = null;
    }
  });

  const finishExpansionScroll = () => {
    chatRef.current?.classList.remove("syncing-expansion");
    expansionScrollTweenRef.current = undefined;
  };

  const revealExpandedContent = (target: HTMLElement) => {
    expansionScrollTweenRef.current?.kill();
    finishExpansionScroll();
    const scrollElement = chatRef.current;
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

    const futureMaxScrollTop = Math.max(
      0,
      scrollElement.scrollHeight + expandedBy - scrollElement.clientHeight,
    );
    const destination = Math.min(futureMaxScrollTop, scrollElement.scrollTop + finalOverflow);
    const reducedMotion = window.matchMedia("(prefers-reduced-motion: reduce)").matches;
    const duration = reducedMotion ? 0.01 : target.classList.contains("thinking") ? 0.34 : 0.42;

    scrollElement.classList.add("syncing-expansion");
    expansionScrollTweenRef.current = gsap.to(scrollElement, {
      scrollTop: destination,
      duration,
      ease: "power3.out",
      overwrite: "auto",
      onComplete: finishExpansionScroll,
      onInterrupt: finishExpansionScroll,
    });
  };

  useEffect(() => {
    const scrollToLatest = (behavior: "auto" | "smooth" = "smooth") => {
      const el = chatRef.current;
      if (!el) return;
      el.scrollTo({ top: el.scrollHeight, behavior });
    };

    const reset = () => {
      expandedToolCallsRef.current.clear();
      setSheetToolId(undefined);
      const el = chatRef.current;
      if (el) el.scrollTop = 0;
    };

    const syncLayout = () => {
      const el = chatRef.current;
      if (!el) return;
      const atBottom = el.scrollHeight - el.scrollTop - el.clientHeight <= 28;
      if (atBottom) scrollToLatest("auto");
    };

    onScrollerReady({ scrollToLatest, reset, syncLayout });

    return () => {
      expansionScrollTweenRef.current?.kill();
      chatRef.current?.classList.remove("syncing-expansion");
    };
  }, [onScrollerReady]);

  const contextValue = useMemo<ConversationDataContextValue>(
    () => ({
      messages,
      errors,
      plans,
      toolCalls,
      terminals,
      permissions,
      elicitations,
      expandedToolCalls: expandedToolCallsRef.current,
      onExpandElement: revealExpandedContent,
      onOpenMobileTool: setSheetToolId,
      onResolvePermission,
      onRespondElicitation,
    }),
    [
      messages,
      errors,
      plans,
      toolCalls,
      terminals,
      permissions,
      elicitations,
      onResolvePermission,
      onRespondElicitation,
    ],
  );

  const hasStreaming = messages.some((message) => message.streaming);

  return (
    <ConversationDataContext.Provider value={contextValue}>
      <ThreadPrimitive.Root style={{ display: "contents" }}>
        <ThreadPrimitive.Viewport
          ref={chatRef}
          className="chat"
          autoScroll
          scrollToBottomOnInitialize
          scrollToBottomOnRunStart
          scrollToBottomOnThreadSwitch
          onScroll={() => {
            const el = chatRef.current;
            if (el && el.scrollTop <= 8 && el.scrollHeight > el.clientHeight) {
              scrollAnchorRef.current = { scrollHeight: el.scrollHeight, scrollTop: el.scrollTop };
              onLoadOlder?.();
            }
          }}
        >
          <div className="thread">
            <div className="date">ACP v2 session</div>
            <ThreadPrimitive.Messages>{() => <ConversationMessage />}</ThreadPrimitive.Messages>
            {agentState === "running" && !hasStreaming && (
              <div className="message">
                <div className="assistant">
                  <div className="typing" role="status" aria-label="Agent is working">
                    <i />
                    <i />
                    <i />
                  </div>
                </div>
              </div>
            )}
          </div>
          <BottomSheet
            open={Boolean(sheetTool)}
            title="Tool call"
            description=""
            onClose={() => setSheetToolId(undefined)}
          >
            <div className="tool-sheet-content">
              <button
                className="tool-sheet-close"
                type="button"
                aria-label="Close tool details"
                onClick={() => setSheetToolId(undefined)}
              >
                ×
              </button>
              {sheetTool && (
                <ToolActivity toolCalls={[sheetTool]} terminals={terminals} sheetDetail />
              )}
            </div>
          </BottomSheet>
        </ThreadPrimitive.Viewport>
        <ScrollToBottomButton />
      </ThreadPrimitive.Root>
    </ConversationDataContext.Provider>
  );
};
