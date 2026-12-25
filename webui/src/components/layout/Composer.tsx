import { useRef } from "react";
import type { FC } from "react";
import { ComposerPrimitive, useAui, useAuiState } from "@assistant-ui/react";
import type { AgentState, ConnectionState } from "../../types/acp";
import { PlusIcon, SendIcon, StopIcon } from "../Icons";

interface ComposerProps {
  connection: ConnectionState;
  modalOpen: boolean;
  agentState: AgentState;
  sessionReady: boolean;
  modeLabel: string;
  onSubmitAttachmentsOnly: () => void;
  onCancel: () => void;
  attachments: File[];
  onAttach: (files: File[]) => void;
  onRemoveAttachment: (index: number) => void;
  onOpenConfig: () => void;
  onComposerRef: (element: HTMLDivElement | null) => void;
}

export const Composer: FC<ComposerProps> = ({
  connection,
  modalOpen,
  agentState,
  sessionReady,
  modeLabel,
  onSubmitAttachmentsOnly,
  onCancel,
  attachments,
  onAttach,
  onRemoveAttachment,
  onOpenConfig,
  onComposerRef,
}) => {
  const fileInputRef = useRef<HTMLInputElement>(null);
  const aui = useAui();
  const text = useAuiState((s) => s.composer.text);

  const isConnected = connection === "ready";
  const isActive = isConnected && agentState !== "idle";
  const isEmpty = !text && !attachments.length;
  const interactive = isConnected && !modalOpen;
  const canSend = interactive && (isActive || (sessionReady && (Boolean(text.trim()) || attachments.length > 0)));
  const inputDisabled = !interactive || (!sessionReady && !isActive);
  const placeholder =
    connection === "disconnected"
      ? "Daemon disconnected — auto-reconnecting…"
      : connection === "connecting"
        ? "Connecting to rla daemon…"
        : sessionReady
          ? "Message ACP Agent (or /fork, /compact, /model, /mcp, /skill, /connect)"
          : "Resume or create a session to continue";

  const submit = () => {
    if (isActive) {
      onCancel();
      return;
    }
    if (!sessionReady) return;
    if (text.trim()) {
      aui.composer().send();
    } else if (attachments.length > 0) {
      onSubmitAttachmentsOnly();
    }
  };

  return (
    <div className="composer-wrap" ref={onComposerRef}>
      <div className="composer-right" role="toolbar" aria-label="Composer tools">
        <input
          ref={fileInputRef}
          type="file"
          multiple
          hidden
          aria-label="Choose attachments"
          onChange={(event) => {
            onAttach(Array.from(event.currentTarget.files ?? []));
            event.currentTarget.value = "";
          }}
        />
        <button
          className="comp-icon"
          type="button"
          aria-label="Attach files"
          title="Attach files"
          disabled={!interactive || !sessionReady}
          onClick={() => fileInputRef.current?.click()}
        >
          <PlusIcon />
        </button>
        <button
          className="mode-btn"
          type="button"
          title={modeLabel}
          aria-label={`Configuration: ${modeLabel}`}
          disabled={!interactive}
          onClick={onOpenConfig}
        >
          <span>{modeLabel}</span>
          <span aria-hidden="true">▾</span>
        </button>
      </div>
      <ComposerPrimitive.Root
        className={["composer", isEmpty && "empty"].filter(Boolean).join(" ")}
      >
        <div className="attachment-list">
          {attachments.map((file, index) => (
            <span key={`${file.name}-${index}`} className="attachment-chip">
              {file.name}{" "}
              <button
                type="button"
                aria-label={`Remove ${file.name}`}
                onClick={() => onRemoveAttachment(index)}
              >
                ×
              </button>
            </span>
          ))}
        </div>
        <ComposerPrimitive.Input
          className="prompt"
          rows={1}
          maxRows={6}
          placeholder={placeholder}
          aria-label="Message ACP Agent"
          disabled={inputDisabled}
          submitMode="enter"
          unstable_insertNewlineOnTouchEnter
          addAttachmentOnPaste={false}
          onPaste={(event) => {
            const images = Array.from(event.clipboardData?.files ?? []).filter((file) =>
              file.type.startsWith("image/"),
            );
            if (images.length) {
              event.preventDefault();
              onAttach(images);
            }
          }}
          onKeyDown={(event) => {
            const isPhoneInput = window.matchMedia("(pointer: coarse)").matches;
            if (event.key === "Enter" && !event.shiftKey && !isPhoneInput) {
              if (!text.trim() && attachments.length > 0 && sessionReady && !isActive) {
                event.preventDefault();
                onSubmitAttachmentsOnly();
              } else if (isActive) {
                event.preventDefault();
                onCancel();
              }
            }
          }}
        />
        <button
          className={["send", isActive && "stop"].filter(Boolean).join(" ")}
          type="button"
          disabled={!canSend}
          aria-label={isActive ? "Cancel active session work" : "Send"}
          onClick={submit}
        >
          <SendIcon />
          <span className="stopmark">
            <StopIcon />
          </span>
        </button>
      </ComposerPrimitive.Root>
    </div>
  );
};
