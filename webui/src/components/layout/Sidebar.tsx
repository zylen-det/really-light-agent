import { useEffect, useId, useLayoutEffect, useMemo, useRef, useState } from "react";
import type { FC, ReactNode } from "react";
import { gsap } from "gsap";
import type { ConnectionState, SessionInfo } from "../../types/acp";
import { relativeTime } from "../../lib/relative-time";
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
  for (let node = target; node && node !== boundary && node !== document.body; ) {
    if (!(node instanceof Element)) return false;
    const style = getComputedStyle(node);
    const scrollable =
      (style.overflowX === "auto" || style.overflowX === "scroll") &&
      node.scrollWidth > node.clientWidth + 2;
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
const updatedLabel = (updatedAt?: string | null) => relativeTime(updatedAt);

const SidebarSection: FC<{
  title: string;
  count: number;
  initiallyOpen?: boolean;
  children: ReactNode;
}> = ({ title, count, initiallyOpen = true, children }) => {
  const [open, setOpen] = useState(initiallyOpen);
  const panelId = useId();

  return (
    <section className={["sidebar-section", open && "open"].filter(Boolean).join(" ")}>
      <button
        className="section-label"
        type="button"
        aria-expanded={open ? "true" : "false"}
        aria-controls={panelId}
        onClick={() => setOpen((current) => !current)}
      >
        <span className="section-label-copy">{title}</span>
        <span className="section-count">{count}</span>
        <span className="section-chevron" aria-hidden="true">
          <ChevronIcon />
        </span>
      </button>
      <div id={panelId} className="sidebar-section-panel" aria-hidden={open ? "false" : "true"}>
        <div className="sidebar-section-clip">
          <div className="sidebar-section-content">{children}</div>
        </div>
      </div>
    </section>
  );
};

const SessionCard: FC<{
  session: SessionInfo;
  active: boolean;
  onSelect: (session: SessionInfo) => void;
}> = ({ session, active, onSelect }) => (
  <button
    className={["session", active && "active"].filter(Boolean).join(" ")}
    type="button"
    onClick={() => onSelect(session)}
  >
    <div className="session-title">{session.title ?? "Untitled session"}</div>
    <div className="session-meta">
      <span>{updatedLabel(session.updatedAt)}</span>
      <span className="session-context">
        <span className="session-agent">{session.agentName}</span>
        <span aria-hidden="true">·</span>
        <span>{workspaceName(session.cwd)}</span>
      </span>
    </div>
  </button>
);

const WorkspaceGroup: FC<{
  cwd: string;
  sessions: readonly SessionInfo[];
  activeSessionId: string;
  onSelect: (session: SessionInfo) => void;
}> = ({ cwd, sessions, activeSessionId, onSelect }) => {
  const [open, setOpen] = useState(false);
  const panelId = useId();
  const panelRef = useRef<HTMLDivElement>(null);
  const contentRef = useRef<HTMLDivElement>(null);
  const arrowRef = useRef<HTMLSpanElement>(null);
  const timelineRef = useRef<gsap.core.Timeline | undefined>(undefined);

  useEffect(() => {
    const panel = panelRef.current;
    const content = contentRef.current;
    const arrow = arrowRef.current;
    if (!panel || !content || !arrow) return;

    const reducedMotion = window.matchMedia("(prefers-reduced-motion: reduce)").matches;
    const expansionDuration = reducedMotion ? 0.01 : 0.38;
    gsap.set(panel, { height: 0 });
    gsap.set(content, { autoAlpha: 0, y: -7 });
    gsap.set(arrow, { rotation: 0 });

    const tl = gsap
      .timeline({ paused: true })
      .to(panel, { height: "auto", duration: expansionDuration, ease: "power3.inOut" }, 0)
      .to(
        content,
        { autoAlpha: 1, y: 0, duration: expansionDuration * 0.78, ease: "power2.out" },
        expansionDuration * 0.18,
      )
      .to(arrow, { rotation: 180, duration: expansionDuration * 0.85, ease: "power2.inOut" }, 0);

    timelineRef.current = tl;
    return () => {
      tl.kill();
      timelineRef.current = undefined;
    };
  }, []);

  const toggle = () => {
    const nextOpen = !open;
    setOpen(nextOpen);
    if (nextOpen) timelineRef.current?.play();
    else timelineRef.current?.reverse();
  };

  return (
    <div className={["workspace-group", open && "open"].filter(Boolean).join(" ")}>
      <button
        className="session workspace-toggle"
        type="button"
        aria-expanded={open ? "true" : "false"}
        aria-controls={panelId}
        onClick={toggle}
      >
        <div className="workspace-toggle-copy">
          <div className="session-title">{workspaceName(cwd)}</div>
          <div className="session-meta">
            <span className="workspace-path">{cwd}</span>
            <span>
              {sessions.length} {sessions.length === 1 ? "session" : "sessions"}
            </span>
          </div>
        </div>
        <span ref={arrowRef} className="workspace-chevron" aria-hidden="true">
          <ChevronIcon />
        </span>
      </button>
      <div
        ref={panelRef}
        id={panelId}
        className="workspace-session-panel"
        aria-hidden={open ? "false" : "true"}
      >
        <div ref={contentRef} className="workspace-session-content">
          {sessions.map((session) => (
            <SessionCard
              key={session.sessionId}
              session={session}
              active={activeSessionId === session.sessionId}
              onSelect={onSelect}
            />
          ))}
        </div>
      </div>
    </div>
  );
};

export const Sidebar: FC<SidebarProps> = ({
  open,
  sessions,
  activeSessionId,
  search,
  connection,
  adapterSummary,
  onOpen,
  onClose,
  onSearch,
  onCreate,
  onSelect,
  onOpenConnection,
}) => {
  const [dragging, setDragging] = useState(false);
  const sidebarRef = useRef<HTMLElement>(null);
  const pendingSettleRef = useRef(false);
  const clearDragInlineStylesRef = useRef<(() => void) | null>(null);
  const openRef = useRef(open);
  const onOpenRef = useRef(onOpen);
  const onCloseRef = useRef(onClose);
  openRef.current = open;
  onOpenRef.current = onOpen;
  onCloseRef.current = onClose;

  const workspaceGroups = useMemo(() => {
    const groups = new Map<string, SessionInfo[]>();
    for (const session of sessions) {
      const list = groups.get(session.cwd) ?? [];
      list.push(session);
      groups.set(session.cwd, list);
    }
    return Array.from(groups, ([cwd, groupSessions]) => ({ cwd, sessions: groupSessions }));
  }, [sessions]);

  useLayoutEffect(() => {
    if (dragging || !pendingSettleRef.current) return;
    pendingSettleRef.current = false;
    // Flush computed styles after `.dragging` (`transition: none`) is removed
    // while the dragged inline transform is still present, so clearing inline
    // styles transitions smoothly from the release position instead of snapping.
    void sidebarRef.current?.offsetWidth;
    clearDragInlineStylesRef.current?.();
  }, [open, dragging]);

  useEffect(() => {
    const sidebarElement = sidebarRef.current;
    if (!sidebarElement) return;

    let drag: DragState | null = null;
    let lastDragEnd = -Infinity;
    let drawerWidthCache = 1;
    let dragDirty = false;
    const mainElement = document.querySelector<HTMLElement>(".app .main-surface");
    const scrimElement = mainElement?.querySelector<HTMLElement>(".main-scrim") ?? null;
    const edgeElement = mainElement?.querySelector<HTMLElement>(".sidebar-edge-light") ?? null;
    const getChatElement = () => document.querySelector<HTMLElement>(".app .chat");
    const setDrawerX = gsap.quickSetter(sidebarElement, "x", "px") as (value: number) => void;

    const refreshTravelCache = () => {
      drawerWidthCache = Math.max(1, sidebarElement.clientWidth ?? 1);
    };
    const drawerTravel = () => drawerWidthCache * DRAWER_TRAVEL_RATIO;

    const clearAppDragStyles = () => {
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
    clearDragInlineStylesRef.current = clearDragInlineStyles;

    const renderDragProgress = (progress: number, snap: (value: number) => number = (v) => v) => {
      if (mainElement) {
        mainElement.style.transform = `translate3d(${snap(drawerTravel() * progress)}px, 0, 0) scale(${1 - MAIN_SCALE_LOSS * progress})`;
      }
      if (scrimElement) scrimElement.style.opacity = String(0.11 * progress);
      if (edgeElement) edgeElement.style.opacity = String(0.9 * progress);
    };

    const abortDrag = () => {
      drag = null;
      dragDirty = false;
      mainElement?.classList.remove("edge-rounded");
      getChatElement()?.classList.remove("chat-locked");
      clearDragInlineStyles();
      clearAppDragStyles();
    };

    const settle = (shouldOpen: boolean) => {
      if (shouldOpen) onOpenRef.current();
      else onCloseRef.current();
      setDragging(false);
      clearAppDragStyles();
    };

    const pointerDown = (event: PointerEvent) => {
      if (drag) return;
      if (event.pointerType === "mouse" || !window.matchMedia("(pointer: coarse)").matches) return;
      const app = document.querySelector<HTMLElement>(".app");
      if (!app || isHorizontalScroller(event.target, app) || isBlockedInteractive(event.target)) return;

      const isOpen = openRef.current;
      const now = performance.now();
      drag = {
        pointerId: event.pointerId,
        direction: isOpen ? "close" : "open",
        startX: event.clientX,
        startY: event.clientY,
        startProgress: isOpen ? 1 : 0,
        engaged: false,
        lastX: event.clientX,
        lastTime: now,
        velocityX: 0,
        progress: isOpen ? 1 : 0,
      };
    };

    const pointerMove = (event: PointerEvent) => {
      if (!drag || event.pointerId !== drag.pointerId) return;

      const deltaX = event.clientX - drag.startX;
      const deltaY = event.clientY - drag.startY;
      if (!drag.engaged) {
        const horizontal = Math.abs(deltaX) > Math.abs(deltaY) * HORIZONTAL_DOMINANCE;
        const vertical =
          Math.abs(deltaY) >= ENGAGE_PX && Math.abs(deltaY) > Math.abs(deltaX) * HORIZONTAL_DOMINANCE;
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
        getChatElement()?.classList.add("chat-locked");
        try {
          document.querySelector<HTMLElement>(".app")?.setPointerCapture(event.pointerId);
        } catch {
          // capture is best-effort
        }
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
      if (dragDirty && completed.engaged) flushDragFrame();
      drag = null;
      dragDirty = false;
      mainElement?.classList.remove("edge-rounded");
      getChatElement()?.classList.remove("chat-locked");
      if (!completed.engaged) {
        clearDragInlineStyles();
        return;
      }

      const shouldOpen = cancelled
        ? completed.startProgress >= 0.5
        : Math.abs(completed.velocityX) > FLING_PX_PER_SECOND / 1000
          ? completed.velocityX > 0
          : completed.direction === "open"
            ? completed.progress >= OPEN_SNAP_RATIO
            : completed.progress > 1 - CLOSE_SNAP_RATIO;
      lastDragEnd = performance.now();
      pendingSettleRef.current = true;
      settle(shouldOpen);
    };

    const preventScrollDuringHorizontalIntent = (event: TouchEvent) => {
      if (!drag || event.touches.length !== 1 || !event.cancelable) return;
      const touch = event.touches[0];
      const deltaX = touch.clientX - drag.startX;
      const deltaY = touch.clientY - drag.startY;
      const correctDirection = drag.direction === "open" ? deltaX > 0 : deltaX < 0;
      const horizontalIntent =
        Math.abs(deltaX) >= SCROLL_LOCK_PX && Math.abs(deltaX) > Math.abs(deltaY) * HORIZONTAL_DOMINANCE;
      if (correctDirection && (drag.engaged || horizontalIntent)) event.preventDefault();
    };

    const suppressPostDragClick = (event: MouseEvent) => {
      if (performance.now() - lastDragEnd >= 400) return;
      event.preventDefault();
      event.stopPropagation();
    };

    const preventSelectDuringDrag = (event: Event) => {
      if (drag?.engaged) event.preventDefault();
    };

    const pointerUp = (event: PointerEvent) => finishDrag(false, event);
    const pointerCancel = (event: PointerEvent) => finishDrag(true, event);

    gsap.ticker.add(flushDragFrame);
    window.addEventListener("resize", refreshTravelCache);
    document.addEventListener("pointerdown", pointerDown, { passive: true });
    document.addEventListener("pointermove", pointerMove, { passive: false });
    document.addEventListener("pointerup", pointerUp, { passive: true });
    document.addEventListener("pointercancel", pointerCancel, { passive: true });
    document.addEventListener("touchmove", preventScrollDuringHorizontalIntent, { passive: false, capture: true });
    document.addEventListener("click", suppressPostDragClick, true);
    document.addEventListener("selectstart", preventSelectDuringDrag);

    return () => {
      window.removeEventListener("resize", refreshTravelCache);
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
  }, []);

  return (
    <div
      className={["sidebar-shell", open && "open", dragging && "dragging"].filter(Boolean).join(" ")}
      aria-hidden={open || dragging ? "false" : "true"}
    >
      <aside ref={sidebarRef} className="sidebar" aria-label="Sessions">
        <div className="sidebar-content">
          <div className="side-head">
            <div className="brand">ACP</div>
            <button className="new" type="button" aria-label="New session" onClick={onCreate}>
              <PlusIcon />
            </button>
          </div>
          <div className="search-wrap">
            <label className="search">
              <SearchIcon />
              <input
                value={search}
                placeholder="Search sessions or workspaces"
                aria-label="Search sessions or workspaces"
                onChange={(event) => onSearch(event.currentTarget.value)}
              />
            </label>
          </div>
          <div className="sidebar-scroll">
            <SidebarSection title="Recent sessions" count={sessions.length}>
              {sessions.length > 0 ? (
                sessions.map((session) => (
                  <SessionCard
                    key={session.sessionId}
                    session={session}
                    active={activeSessionId === session.sessionId}
                    onSelect={onSelect}
                  />
                ))
              ) : (
                <div className="empty-sessions">No matching sessions</div>
              )}
            </SidebarSection>
            {workspaceGroups.length > 0 && (
              <SidebarSection title="By workspace" count={workspaceGroups.length} initiallyOpen={false}>
                {workspaceGroups.map((workspace) => (
                  <WorkspaceGroup
                    key={workspace.cwd}
                    cwd={workspace.cwd}
                    sessions={workspace.sessions}
                    activeSessionId={activeSessionId}
                    onSelect={onSelect}
                  />
                ))}
              </SidebarSection>
            )}
          </div>
          <button className="side-foot" type="button" onClick={onOpenConnection}>
            <div className="workspace-icon">
              <LinkIcon />
            </div>
            <div>
              <div className="workspace-name">rla ACP</div>
              <div className="workspace-meta">
                {connection === "ready"
                  ? `${adapterSummary} ready`
                  : connection === "disconnected"
                    ? "Disconnected"
                    : "Connecting…"}
              </div>
            </div>
          </button>
        </div>
      </aside>
    </div>
  );
};
