import { createSignal, onSettled } from "solid-js";
import type { Component, Element } from "solid-js";

interface BottomSheetProps {
  open: boolean;
  title: string;
  description: string;
  children?: Element;
  onClose: () => void;
}

const SCROLL_LOCK_PX = 4;
const ENGAGE_PX = 8;
const CLOSE_SNAP_RATIO = 0.3;
const FLING_PX_PER_SECOND = 420;
const VERTICAL_DOMINANCE = 1.15;

type DragState = {
  pointerId: number;
  startX: number;
  startY: number;
  engaged: boolean;
  lastY: number;
  lastTime: number;
  velocityY: number;
  progress: number;
};

const clamp = (value: number, minimum: number, maximum: number) =>
  Math.max(minimum, Math.min(maximum, value));

const isBlockedInteractive = (target: EventTarget | null) => {
  if (!(target instanceof Element)) return false;
  if (target.closest(".grab, .sheet .option-row")) return false;
  return target.closest('button, a, input, textarea, select, [role="button"], [contenteditable], label') !== null;
};

export const BottomSheet: Component<BottomSheetProps> = (props) => {
  const [dragProgress, setDragProgress] = createSignal<number | null>(null);
  const [dragging, setDragging] = createSignal(false);
  let shellElement!: HTMLDivElement;
  let sheetElement!: HTMLElement;
  let contentElement!: HTMLDivElement;
  let drag: DragState | null = null;
  let lastDragEnd = -Infinity;

  const sheetHeight = () => Math.max(1, sheetElement?.clientHeight ?? 1);
  const sheetTransform = () => {
    const progress = dragProgress();
    return progress === null ? undefined : `translate(-50%, ${sheetHeight() * progress}px)`;
  };
  const scrimOpacity = () => {
    const progress = dragProgress();
    return progress === null ? undefined : String(1 - progress);
  };

  const abortDrag = () => {
    drag = null;
    shellElement?.style.removeProperty("user-select");
  };

  const settle = (close: boolean) => {
    if (close) props.onClose();
    setDragging(false);
    setDragProgress(null);
    shellElement?.style.removeProperty("user-select");
  };

  const pointerDown = (event: PointerEvent) => {
    if (!props.open || drag || !sheetElement.contains(event.target as Node)) return;
    if (event.pointerType === "mouse" && event.button !== 0) return;
    const fromHandle = event.target instanceof Element && Boolean(event.target.closest(".sheet-handle"));
    if ((!fromHandle && contentElement.scrollTop > 0) || isBlockedInteractive(event.target)) return;

    const now = performance.now();
    drag = {
      pointerId: event.pointerId,
      startX: event.clientX,
      startY: event.clientY,
      engaged: false,
      lastY: event.clientY,
      lastTime: now,
      velocityY: 0,
      progress: 0,
    };
  };

  const pointerMove = (event: PointerEvent) => {
    if (!drag || event.pointerId !== drag.pointerId) return;

    const deltaX = event.clientX - drag.startX;
    const deltaY = event.clientY - drag.startY;
    if (!drag.engaged) {
      const fromHandle = event.target instanceof Element && Boolean(event.target.closest(".sheet-handle"));
      const vertical = Math.abs(deltaY) > Math.abs(deltaX) * VERTICAL_DOMINANCE;
      const horizontal = Math.abs(deltaX) >= ENGAGE_PX
        && Math.abs(deltaX) > Math.abs(deltaY) * VERTICAL_DOMINANCE;
      if (horizontal || (deltaY <= -ENGAGE_PX && vertical) || (!fromHandle && contentElement.scrollTop > 0)) {
        abortDrag();
        return;
      }
      if (deltaY < ENGAGE_PX || !vertical) return;

      drag.engaged = true;
      setDragging(true);
      shellElement.style.userSelect = "none";
      try { sheetElement.setPointerCapture(event.pointerId); } catch { /* capture is best-effort */ }
    }

    if (event.cancelable) event.preventDefault();
    const now = performance.now();
    const elapsed = now - drag.lastTime;
    if (elapsed > 0) {
      const velocity = (event.clientY - drag.lastY) / elapsed;
      drag.velocityY = drag.velocityY * 0.55 + velocity * 0.45;
      drag.lastY = event.clientY;
      drag.lastTime = now;
    }

    drag.progress = clamp(deltaY / sheetHeight(), 0, 1);
    setDragProgress(drag.progress);
  };

  const finishDrag = (cancelled: boolean, event: PointerEvent) => {
    if (!drag || event.pointerId !== drag.pointerId) return;
    const completed = drag;
    drag = null;
    shellElement?.style.removeProperty("user-select");
    if (!completed.engaged) return;

    const shouldClose = !cancelled && (
      completed.velocityY > FLING_PX_PER_SECOND / 1000
      || completed.progress >= CLOSE_SNAP_RATIO
    );
    lastDragEnd = performance.now();
    settle(shouldClose);
  };

  const preventScrollDuringCloseIntent = (event: TouchEvent) => {
    if (!drag || event.touches.length !== 1 || !event.cancelable) return;
    const fromHandle = event.target instanceof Element && Boolean(event.target.closest(".sheet-handle"));
    if (!fromHandle && contentElement.scrollTop > 0) return;
    const touch = event.touches[0];
    const deltaX = touch.clientX - drag.startX;
    const deltaY = touch.clientY - drag.startY;
    const downwardIntent = deltaY >= SCROLL_LOCK_PX
      && Math.abs(deltaY) > Math.abs(deltaX) * VERTICAL_DOMINANCE;
    if (drag.engaged || downwardIntent) event.preventDefault();
  };

  const suppressPostDragClick = (event: MouseEvent) => {
    if (performance.now() - lastDragEnd >= 400) return;
    event.preventDefault();
    event.stopPropagation();
  };
  const pointerUp = (event: PointerEvent) => finishDrag(false, event);
  const pointerCancel = (event: PointerEvent) => finishDrag(true, event);

  onSettled(() => {
    const onKeyDown = (event: KeyboardEvent) => { if (props.open && event.key === "Escape") props.onClose(); };
    document.addEventListener("keydown", onKeyDown);
    document.addEventListener("pointerdown", pointerDown, { passive: true });
    document.addEventListener("pointermove", pointerMove, { passive: false });
    document.addEventListener("pointerup", pointerUp, { passive: true });
    document.addEventListener("pointercancel", pointerCancel, { passive: true });
    document.addEventListener("touchmove", preventScrollDuringCloseIntent, { passive: false, capture: true });
    document.addEventListener("click", suppressPostDragClick, true);

    return () => {
      document.removeEventListener("keydown", onKeyDown);
      document.removeEventListener("pointerdown", pointerDown);
      document.removeEventListener("pointermove", pointerMove);
      document.removeEventListener("pointerup", pointerUp);
      document.removeEventListener("pointercancel", pointerCancel);
      document.removeEventListener("touchmove", preventScrollDuringCloseIntent, true);
      document.removeEventListener("click", suppressPostDragClick, true);
      abortDrag();
    };
  });

  return (
    <div
      ref={shellElement}
      class={{ "sheet-shell": true, open: props.open, dragging: dragging() }}
      aria-hidden={props.open ? "false" : "true"}
    >
      <button
        class="sheet-scrim"
        type="button"
        aria-label="Close sheet"
        onClick={props.onClose}
        style={{ opacity: scrimOpacity() }}
      />
      <section
        ref={sheetElement}
        class="sheet"
        aria-modal="true"
        role="dialog"
        aria-label={props.title}
        style={{ transform: sheetTransform() }}
      >
        <div class="sheet-handle" aria-hidden="true"><div class="grab" /></div>
        <div class="sheet-body" ref={contentElement}>
          <div class="sheet-title">{props.title}</div>
          <div class="sheet-sub">{props.description}</div>
          {props.children}
        </div>
      </section>
    </div>
  );
};
