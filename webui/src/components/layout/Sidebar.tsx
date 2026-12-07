import { createMemo, createSignal, For, onSettled, Show } from "solid-js";
import type { Component, Element } from "solid-js";
import { gsap } from "gsap";
import type { ConnectionState, SessionInfo } from "../../types/acp";
import { ChevronIcon, LinkIcon, PlusIcon, SearchIcon } from "../Icons";

interface SidebarProps {
  open: boolean;
  sessions: readonly SessionInfo[];
  activeSessionId: string;
  search: string;
  connection: ConnectionState;
  adapterSummary: string;
  onOpen: () => void;
  onClose: () => void;
  onSearch: (value: string) => void;
  onCreate: () => void;
  onSelect: (session: SessionInfo) => void;
  onOpenConnection: () => void;
}

const SCROLL_LOCK_PX = 4;
const ENGAGE_PX = 8;
const OPEN_SNAP_RATIO = 0.3;
const CLOSE_SNAP_RATIO = 0.3;
const FLING_PX_PER_SECOND = 420;
const HORIZONTAL_DOMINANCE = 1.15;
const DRAWER_TRAVEL_RATIO = 0.94;
const MAIN_SCALE_LOSS = 0.006;

type DragState = {
  pointerId: number;
  direction: "open" | "close";
  startX: number;
  startY: number;
  startProgress: 0 | 1;
  engaged: boolean;
  lastX: number;
  lastTime: number;
  velocityX: number;
  progress: number;
};

const clamp = (value: number, minimum: number, maximum: number) =>
  Math.max(minimum, Math.min(maximum, value));

const isHorizontalScroller = (target: EventTarget | null, boundary: Element) => {
  for (let node = target; node && node !== boundary && node !== document.body;) {
    if (!(node instanceof Element)) return false;
    const style = getComputedStyle(node);
    const scrollable = (style.overflowX === "auto" || style.overflowX === "scroll")
      && node.scrollWidth > node.clientWidth + 2;
    if (scrollable) return true;
    node = node.parentElement;
  }
  return false;
};

const isBlockedInteractive = (target: EventTarget | null) => {
  if (!(target instanceof Element)) return false;
  if (target.closest(".sheet-shell.open")) return true;
  if (target.closest(".main-scrim, .sidebar .session, .disc-head")) return false;
  return target.closest('button, a, input, select, [role="button"], [contenteditable], label') !== null;
};

const workspaceName = (cwd: string) => cwd.split("/").filter(Boolean).at(-1) ?? cwd;
const updatedLabel = (updatedAt?: string | null) => updatedAt
  ? new Date(updatedAt).toLocaleString(undefined, { month: "short", day: "numeric", hour: "2-digit", minute: "2-digit", second: "2-digit" })
  : "";

interface SidebarSectionProps {
  title: string;
  count: number;
  initiallyOpen?: boolean;
  children: Element;
}

let nextSidebarSectionId = 0;

const SidebarSection: Component<SidebarSectionProps> = (props) => {
  const [open, setOpen] = createSignal(props.initiallyOpen ?? true);
  const panelId = `sidebar-section-${++nextSidebarSectionId}`;

  return (
    <section class={{ "sidebar-section": true, open: open() }}>
      <button
        class="section-label"
        type="button"
        aria-expanded={open() ? "true" : "false"}
        aria-controls={panelId}
        onClick={() => setOpen((current) => !current)}
      >
        <span class="section-label-copy">{props.title}</span>
        <span class="section-count">{props.count}</span>
        <span class="section-chevron" aria-hidden="true"><ChevronIcon /></span>
      </button>
      <div id={panelId} class="sidebar-section-panel" aria-hidden={open() ? "false" : "true"}>
        <div class="sidebar-section-clip">
          <div class="sidebar-section-content">{props.children}</div>
        </div>
      </div>
    </section>
  );
};

interface SessionCardProps {
  session: SessionInfo;
  active: boolean;
  onSelect: (session: SessionInfo) => void;
}

const SessionCard: Component<SessionCardProps> = (props) => (
  <button
    class={{ session: true, active: props.active }}
    type="button"
    onClick={() => props.onSelect(props.session)}
  >
    <div class="session-title">{props.session.title ?? "Untitled session"}</div>
    <div class="session-meta">
      <span>{updatedLabel(props.session.updatedAt)}</span>
      <span class="session-context">
        <span class="session-agent">{props.session.agentName}</span>
        <span aria-hidden="true">·</span>
        <span>{workspaceName(props.session.cwd)}</span>
      </span>
    </div>
  </button>
);

interface WorkspaceGroupProps {
  cwd: string;
  sessions: readonly SessionInfo[];
  activeSessionId: string;
  onSelect: (session: SessionInfo) => void;
}

let nextWorkspacePanelId = 0;

const WorkspaceGroup: Component<WorkspaceGroupProps> = (props) => {
  const [open, setOpen] = createSignal(false);
  const panelId = `workspace-sessions-${++nextWorkspacePanelId}`;
  let panel!: HTMLDivElement;
  let content!: HTMLDivElement;
  let arrow!: HTMLSpanElement;
  let timeline: gsap.core.Timeline | undefined;
  let expansionDuration = 0.38;

  onSettled(() => {
    const reducedMotion = window.matchMedia("(prefers-reduced-motion: reduce)").matches;
    expansionDuration = reducedMotion ? 0.01 : 0.38;
    gsap.set(panel, { height: 0 });
    gsap.set(content, { autoAlpha: 0, y: -7 });
    gsap.set(arrow, { rotation: 0 });

    timeline = gsap.timeline({ paused: true })
      .to(panel, { height: "auto", duration: expansionDuration, ease: "power3.inOut" }, 0)
      .to(content, { autoAlpha: 1, y: 0, duration: expansionDuration * 0.78, ease: "power2.out" }, expansionDuration * 0.18)
      .to(arrow, { rotation: 180, duration: expansionDuration * 0.85, ease: "power2.inOut" }, 0);

    return () => timeline?.kill();
  });

  const toggle = () => {
    const nextOpen = !open();
    setOpen(nextOpen);
    if (nextOpen) timeline?.play();
    else timeline?.reverse();
  };

  return (
    <div class={{ "workspace-group": true, open: open() }}>
      <button
        class="session workspace-toggle"
        type="button"
        aria-expanded={open() ? "true" : "false"}
        aria-controls={panelId}
        onClick={toggle}
      >
        <div class="workspace-toggle-copy">
          <div class="session-title">{workspaceName(props.cwd)}</div>
          <div class="session-meta">
            <span class="workspace-path">{props.cwd}</span>
            <span>{props.sessions.length} {props.sessions.length === 1 ? "session" : "sessions"}</span>
          </div>
        </div>
        <span ref={arrow} class="workspace-chevron" aria-hidden="true"><ChevronIcon /></span>
      </button>
      <div
        ref={panel}
        id={panelId}
        class="workspace-session-panel"
        aria-hidden={open() ? "false" : "true"}
      >
        <div ref={content} class="workspace-session-content">
          <For each={props.sessions}>
            {(session) => (
              <SessionCard
                session={session}
                active={props.activeSessionId === session.sessionId}
                onSelect={props.onSelect}
              />
            )}
          </For>
        </div>
      </div>
    </div>
  );
};

export const Sidebar: Component<SidebarProps> = (props) => {
  const [dragging, setDragging] = createSignal(false);
  const workspaceGroups = createMemo(() => {
    const groups = new Map<string, SessionInfo[]>();
    for (const session of props.sessions) {
      const sessions = groups.get(session.cwd) ?? [];
      sessions.push(session);
      groups.set(session.cwd, sessions);
    }
    return Array.from(groups, ([cwd, sessions]) => ({ cwd, sessions }));
  });
  let sidebarElement!: HTMLElement;
  let drag: DragState | null = null;
  let lastDragEnd = -Infinity;
  // Drag hot-path state uses plain vars: sampling pointer events must not
  // trigger reactive re-renders per move (see flushDragFrame).
  // Full drawer width (closed = -100%, fully offscreen: the drawer now
  // overlays the app surface, so no sliver may peek out like the old -94%).
  let drawerWidthCache = 1;
  let dragDirty = false;
  let mainElement: HTMLElement | null = null;
  let scrimElement: HTMLElement | null = null;
  let edgeElement: HTMLElement | null = null;
  let chatElement: HTMLElement | null = null;
  let setDrawerX: (value: number) => void = () => {};

  // Geometry is measured once per gesture (plus resize), never per frame.
  const refreshTravelCache = () => {
    drawerWidthCache = Math.max(1, sidebarElement?.clientWidth ?? 1);
  };
  const drawerTravel = () => drawerWidthCache * DRAWER_TRAVEL_RATIO;

  const clearAppDragStyles = () => {
    // Stale-safety for pre-inline-style values; nothing writes these now.
    for (const target of [mainElement, document.querySelector<HTMLElement>(".app")]) {
      target?.style.removeProperty("--sidebar-main-x");
      target?.style.removeProperty("--sidebar-main-scale");
      target?.style.removeProperty("--sidebar-main-radius");
      target?.style.removeProperty("--sidebar-scrim-opacity");
      target?.style.removeProperty("--sidebar-edge-opacity");
    }
  };

  const clearDragInlineStyles = () => {
    sidebarElement.style.removeProperty("transform");
    mainElement?.style.removeProperty("transform");
    scrimElement?.style.removeProperty("opacity");
    edgeElement?.style.removeProperty("opacity");
  };

  // Per-frame writes go to inline styles on the consuming elements only.
  // transform/opacity are not inherited, so each write restyles exactly one
  // element. (Inherited CSS custom properties recascade the whole subtree
  // in Gecko — that was the 11k-elements-per-frame restyle in the profiler.)
  const renderDragProgress = (progress: number, snap: (value: number) => number = (value) => value) => {
    if (mainElement) {
      mainElement.style.transform =
        `translate3d(${snap(drawerTravel() * progress)}px, 0, 0) scale(${1 - MAIN_SCALE_LOSS * progress})`;
    }
    // Border-radius is kept out of the hot path (paint-heavy): the
    // edge-rounded class below covers the drag, idle CSS covers the rest.
    if (scrimElement) scrimElement.style.opacity = String(0.11 * progress);
    if (edgeElement) edgeElement.style.opacity = String(0.9 * progress);
  };

  const abortDrag = () => {
    drag = null;
    dragDirty = false;
    mainElement?.classList.remove("edge-rounded");
    chatElement?.classList.remove("chat-locked");
    clearDragInlineStyles();
    clearAppDragStyles();
  };

  const settle = (open: boolean) => {
    if (open) props.onOpen();
    else props.onClose();
    setDragging(false);
    clearAppDragStyles();
  };

  const pointerDown = (event: PointerEvent) => {
    if (drag) return;
    if (event.pointerType === "mouse" && event.button !== 0) return;
    const app = document.querySelector<HTMLElement>(".app");
    if (!app || isHorizontalScroller(event.target, app) || isBlockedInteractive(event.target)) return;

    const open = props.open;
    const now = performance.now();
    drag = {
      pointerId: event.pointerId,
      direction: open ? "close" : "open",
      startX: event.clientX,
      startY: event.clientY,
      startProgress: open ? 1 : 0,
      engaged: false,
      lastX: event.clientX,
      lastTime: now,
      velocityX: 0,
      progress: open ? 1 : 0,
    };
  };

  const pointerMove = (event: PointerEvent) => {
    if (!drag || event.pointerId !== drag.pointerId) return;

    const deltaX = event.clientX - drag.startX;
    const deltaY = event.clientY - drag.startY;
    if (!drag.engaged) {
      const horizontal = Math.abs(deltaX) > Math.abs(deltaY) * HORIZONTAL_DOMINANCE;
      const vertical = Math.abs(deltaY) >= ENGAGE_PX
        && Math.abs(deltaY) > Math.abs(deltaX) * HORIZONTAL_DOMINANCE;
      if (vertical) {
        abortDrag();
        return;
      }
      if (Math.abs(deltaX) < ENGAGE_PX || !horizontal) return;
      if ((drag.direction === "open" && deltaX < 0) || (drag.direction === "close" && deltaX > 0)) {
        abortDrag();
        return;
      }

      refreshTravelCache();
      drag.engaged = true;
      setDragging(true);
      mainElement?.classList.add("edge-rounded");
      // Single-element restyle: freezes chat scroll and suppresses :hover
      // churn while the pointer sweeps the long conversation.
      chatElement?.classList.add("chat-locked");
      // NOTE: no user-select styling here — it is inherited, so toggling it
      // on .app restyles the whole tree (see profiler). Text selection is
      // suppressed via the selectstart guard registered in onSettled instead.
      try { document.querySelector<HTMLElement>(".app")?.setPointerCapture(event.pointerId); } catch { /* capture is best-effort */ }
    }

    if (event.cancelable) event.preventDefault();
    const now = performance.now();
    const elapsed = now - drag.lastTime;
    if (elapsed > 0) {
      const instantVelocity = (event.clientX - drag.lastX) / elapsed;
      drag.velocityX = drag.velocityX * 0.55 + instantVelocity * 0.45;
      drag.lastX = event.clientX;
      drag.lastTime = now;
    }

    drag.progress = clamp(drag.startProgress + deltaX / drawerTravel(), 0, 1);
    dragDirty = true;
  };

  // Pointer events only sample state; GSAP's ticker flushes at most one visual
  // update per frame, so a burst of pointermoves can't thrash layout/paint.
  // Positions snap to physical pixels: fractional offsets force the GPU to
  // resample the whole (very tall) app layer every frame on phones.
  const flushDragFrame = () => {
    if (!dragDirty || !drag?.engaged) return;
    dragDirty = false;
    const quant = 1 / Math.min(3, Math.max(1, window.devicePixelRatio || 1));
    const snap = (value: number) => Math.round(value / quant) * quant;
    setDrawerX(snap(-drawerWidthCache * (1 - drag.progress)));
    renderDragProgress(drag.progress, snap);
  };

  const finishDrag = (cancelled: boolean, event: PointerEvent) => {
    if (!drag || event.pointerId !== drag.pointerId) return;
    const completed = drag;
    drag = null;
    dragDirty = false;
    clearDragInlineStyles();
    mainElement?.classList.remove("edge-rounded");
    chatElement?.classList.remove("chat-locked");
    if (!completed.engaged) return;

    const shouldOpen = cancelled
      ? completed.startProgress >= 0.5
      : Math.abs(completed.velocityX) > FLING_PX_PER_SECOND / 1000
        ? completed.velocityX > 0
        : completed.direction === "open"
          ? completed.progress >= OPEN_SNAP_RATIO
          : completed.progress > 1 - CLOSE_SNAP_RATIO;
    lastDragEnd = performance.now();
    settle(shouldOpen);
  };

  const preventScrollDuringHorizontalIntent = (event: TouchEvent) => {
    if (!drag || event.touches.length !== 1 || !event.cancelable) return;
    const touch = event.touches[0];
    const deltaX = touch.clientX - drag.startX;
    const deltaY = touch.clientY - drag.startY;
    const correctDirection = drag.direction === "open" ? deltaX > 0 : deltaX < 0;
    const horizontalIntent = Math.abs(deltaX) >= SCROLL_LOCK_PX
      && Math.abs(deltaX) > Math.abs(deltaY) * HORIZONTAL_DOMINANCE;
    if (correctDirection && (drag.engaged || horizontalIntent)) event.preventDefault();
  };

  const suppressPostDragClick = (event: MouseEvent) => {
    if (performance.now() - lastDragEnd >= 400) return;
    event.preventDefault();
    event.stopPropagation();
  };
  // Suppress text selection only while a swipe owns the pointer. A style
  // toggle (user-select) would be inherited by the whole tree and force a
  // full restyle on every engage/release; an event guard costs nothing.
  const preventSelectDuringDrag = (event: Event) => {
    if (drag?.engaged) event.preventDefault();
  };
  const pointerUp = (event: PointerEvent) => finishDrag(false, event);
  const pointerCancel = (event: PointerEvent) => finishDrag(true, event);

  onSettled(() => {
    mainElement = document.querySelector<HTMLElement>(".app .main-surface");
    scrimElement = mainElement?.querySelector<HTMLElement>(".main-scrim") ?? null;
    edgeElement = mainElement?.querySelector<HTMLElement>(".sidebar-edge-light") ?? null;
    chatElement = document.querySelector<HTMLElement>(".app .chat");
    setDrawerX = gsap.quickSetter(sidebarElement, "x", "px") as (value: number) => void;
    gsap.ticker.add(flushDragFrame);
    const onResize = () => refreshTravelCache();
    window.addEventListener("resize", onResize);
    document.addEventListener("pointerdown", pointerDown, { passive: true });
    document.addEventListener("pointermove", pointerMove, { passive: false });
    document.addEventListener("pointerup", pointerUp, { passive: true });
    document.addEventListener("pointercancel", pointerCancel, { passive: true });
    document.addEventListener("touchmove", preventScrollDuringHorizontalIntent, { passive: false, capture: true });
    document.addEventListener("click", suppressPostDragClick, true);
    document.addEventListener("selectstart", preventSelectDuringDrag);

    return () => {
      window.removeEventListener("resize", onResize);
      document.removeEventListener("pointerdown", pointerDown);
      document.removeEventListener("pointermove", pointerMove);
      document.removeEventListener("pointerup", pointerUp);
      document.removeEventListener("pointercancel", pointerCancel);
      document.removeEventListener("touchmove", preventScrollDuringHorizontalIntent, true);
      document.removeEventListener("click", suppressPostDragClick, true);
      document.removeEventListener("selectstart", preventSelectDuringDrag);
      gsap.ticker.remove(flushDragFrame);
      abortDrag();
    };
  });

  return (
    <div
      class={{ "sidebar-shell": true, open: props.open, dragging: dragging() }}
      aria-hidden={props.open || dragging() ? "false" : "true"}
    >
      <aside
        ref={sidebarElement}
        class="sidebar"
        aria-label="Sessions"
      >
        <div class="sidebar-content">
          <div class="side-head">
            <div class="brand">ACP</div>
            <button class="new" type="button" aria-label="New session" onClick={props.onCreate}><PlusIcon /></button>
          </div>
          <div class="search-wrap">
            <label class="search">
              <SearchIcon />
              <input
                value={props.search}
                placeholder="Search sessions or workspaces"
                aria-label="Search sessions or workspaces"
                onInput={(event) => props.onSearch(event.currentTarget.value)}
              />
            </label>
          </div>
          <div class="sidebar-scroll">
            <SidebarSection title="Recent sessions" count={props.sessions.length}>
              <For each={props.sessions} fallback={<div class="empty-sessions">No matching sessions</div>}>
                {(session) => (
                  <SessionCard
                    session={session}
                    active={props.activeSessionId === session.sessionId}
                    onSelect={props.onSelect}
                  />
                )}
              </For>
            </SidebarSection>
            <Show when={workspaceGroups().length > 0}>
              <SidebarSection title="Workspace(cwd)" count={workspaceGroups().length}>
                <For each={workspaceGroups()}>
                  {(workspace) => (
                    <WorkspaceGroup
                      cwd={workspace.cwd}
                      sessions={workspace.sessions}
                      activeSessionId={props.activeSessionId}
                      onSelect={props.onSelect}
                    />
                  )}
                </For>
              </SidebarSection>
            </Show>
          </div>
          <button class="side-foot" type="button" onClick={props.onOpenConnection}>
            <div class="workspace-icon"><LinkIcon /></div>
            <div>
              <div class="workspace-name">rla ACP</div>
              <div class="workspace-meta">{props.connection === "ready" ? `${props.adapterSummary} ready` : props.connection === "disconnected" ? "Disconnected" : "Connecting…"}</div>
            </div>
          </button>
        </div>
      </aside>
    </div>
  );
};
