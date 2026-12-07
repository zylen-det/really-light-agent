import { createEffect, For, onSettled } from "solid-js";
import type { Component } from "solid-js";
import type { AgentState } from "../../types/acp";
import { PlusIcon, SendIcon, StopIcon } from "../Icons";

interface ComposerProps {
  value: string;
  agentState: AgentState;
  sessionReady: boolean;
  modeLabel: string;
  onInput: (value: string) => void;
  onSubmit: () => void;
  onCancel: () => void;
  attachments: File[];
  onAttach: (files: File[]) => void;
  onRemoveAttachment: (index: number) => void;
  onOpenConfig: () => void;
  onComposerRef: (element: HTMLElement) => void;
}

export const Composer: Component<ComposerProps> = (props) => {
  let textarea!: HTMLTextAreaElement;
  let fileInput!: HTMLInputElement;

  const resize = () => {
    textarea.style.height = "auto";
    textarea.style.height = textarea.value
      ? `${Math.min(textarea.scrollHeight, 145)}px`
      : "40px";
  };

  onSettled(() => {
    resize();
  });

  // Programmatic changes (notably clearing after send) do not fire input.
  // Wait until the controlled value has reached the DOM before measuring.
  createEffect(() => props.value, () => {
    onSettled(() => { if (textarea) resize(); });
  });

  const isActive = () => props.agentState !== "idle";
  const submit = () => {
    if (isActive()) props.onCancel();
    else if (props.sessionReady) props.onSubmit();
  };

  return (
    <div class="composer-wrap" ref={props.onComposerRef}>
      <div class="composer-right" role="toolbar" aria-label="Composer tools">
        <input ref={fileInput} type="file" multiple hidden aria-label="Choose attachments" onChange={(event) => { props.onAttach(Array.from(event.currentTarget.files ?? [])); event.currentTarget.value = ""; }} />
        <button class="comp-icon" type="button" aria-label="Attach files" title="Attach files" onClick={() => fileInput.click()}><PlusIcon /></button>
        <button class="mode-btn" type="button" title={props.modeLabel} aria-label={`Configuration: ${props.modeLabel}`} onClick={props.onOpenConfig}><span>{props.modeLabel}</span><span aria-hidden="true">▾</span></button>
      </div>
      <div class={{ composer: true, empty: !props.value && !props.attachments.length }}>
        <div class="attachment-list"><For each={props.attachments}>{(file, index) => <span class="attachment-chip">{file.name} <button type="button" aria-label={`Remove ${file.name}`} onClick={() => props.onRemoveAttachment(index())}>×</button></span>}</For></div>
        <textarea
          ref={textarea}
          class="prompt"
          rows="1"
          value={props.value}
          placeholder={props.sessionReady ? "Message ACP Agent" : "Resume or create a session to continue"}
          aria-label="Message ACP Agent"
          disabled={!props.sessionReady && !isActive()}
          onPaste={(event) => {
            const images = Array.from(event.clipboardData?.files ?? []).filter((file) => file.type.startsWith("image/"));
            if (images.length) { event.preventDefault(); props.onAttach(images); }
          }}
          onInput={(event) => {
            props.onInput(event.currentTarget.value);
            resize();
          }}
          onKeyDown={(event) => {
            const isPhoneInput = window.matchMedia("(pointer: coarse)").matches;
            if (event.key === "Enter" && !event.shiftKey && !isPhoneInput) {
              event.preventDefault();
              if (isActive() || props.value.trim() || props.attachments.length) submit();
            }
          }}
        />
        <button
          class={{ send: true, stop: isActive() }}
          type="button"
          disabled={!isActive() && (!props.sessionReady || !props.value.trim() && !props.attachments.length)}
          aria-label={isActive() ? "Cancel active session work" : "Send"}
          onClick={submit}
        >
          <SendIcon />
          <span class="stopmark"><StopIcon /></span>
        </button>
      </div>
    </div>
  );
};
