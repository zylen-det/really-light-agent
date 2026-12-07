import { createMemo, createSignal, For, Show } from "solid-js";
import type { Component } from "solid-js";
import type { TerminalView, ToolCallUpdate } from "../../types/acp";
import { basename, normalizeToolCall } from "./tool-call-view";
import type { EditView, NormalizedKind } from "./tool-call-view";
import { ChevronIcon, EditIcon, FileIcon, SearchIcon, TerminalIcon, WrenchIcon } from "../Icons";
import { Disclosure } from "./Disclosure";

interface ToolActivityProps {
  toolCalls: readonly ToolCallUpdate[];
  terminals: readonly TerminalView[];
  onExpand?: (element: HTMLElement) => void;
  isOpen?: (id: string) => boolean;
  onOpenChange?: (id: string, open: boolean) => void;
  onOpenMobile?: (id: string) => void;
  sheetDetail?: boolean;
}

/** First-level expansions show this many rows; the rest hide behind expand-all. */
const MAX_INLINE_ROWS = 20;
const MAX_DIFF_ROWS = 400;

const disclosureState = (status?: string | null) => {
  if (status === "completed") return "complete" as const;
  if (status === "in_progress" || status === "pending") return "running" as const;
  if (status === "failed" || status === "cancelled") return "failed" as const;
  return undefined;
};

/** Long absolute paths collapse in the middle so both the root and the
 *  filename stay visible; the full path is always in the hover tooltip. */
const shortenMiddle = (path: string, max = 64) => {
  if (path.length <= max) return path;
  const keep = Math.floor((max - 1) / 2);
  return `${path.slice(0, keep)}…${path.slice(path.length - keep)}`;
};

const CodeHead: Component<{ file: string; stat?: string }> = (props) => (
  <div class="code-head">
    <span class="code-file" title={props.file}>{shortenMiddle(props.file)}</span>
    <Show when={props.stat}><span class="code-stat">{props.stat}</span></Show>
  </div>
);

const ExpandAllButton: Component<{ remaining: number; onExpand: () => void }> = (props) => (
  <button class="expand-all" type="button" onClick={props.onExpand}>
    <ChevronIcon />
    <span>Show {props.remaining}+ more lines</span>
  </button>
);

/** Read-file view: filename + line range, numbered content lines. */
const ReadBlock: Component<{ file: string; start: number; lines: string[] }> = (props) => {
  const [showAll, setShowAll] = createSignal(false);
  const visible = () => showAll() ? props.lines : props.lines.slice(0, MAX_INLINE_ROWS);
  const remaining = () => props.lines.length - visible().length;
  const end = () => props.start + props.lines.length - 1;
  const stat = () => props.lines.length > 1 && props.start > 1
    ? `lines ${props.start}–${end()}`
    : `${props.lines.length} lines`;
  return (
    <div class="code code-read">
      <CodeHead file={props.file} stat={stat()} />
      <div class="code-scroll"><div class="code-body">
        <For each={visible()}>
          {(line, index) => (
            <div class="ln"><span class="n">{props.start + index()}</span><span class="c">{line || " "}</span></div>
          )}
        </For>
      </div></div>
      <Show when={remaining() > 0}>
        <ExpandAllButton remaining={remaining()} onExpand={() => setShowAll(true)} />
      </Show>
    </div>
  );
};

type DiffRow = { gap: boolean; cls: string; old: string; next: string; sign: string; text: string };

/** Keep only changed lines ± DIFF_WINDOW context; dropped stretches become gap markers. */
const DIFF_WINDOW = 5;
const windowRows = (rows: DiffRow[]) => {
  const changed = rows.map((row, index) => row.cls !== "" && !row.gap ? index : -1).filter((index) => index >= 0);
  if (changed.length === 0) return rows;
  const keep = new Set<number>();
  for (const center of changed) {
    for (let i = Math.max(0, center - DIFF_WINDOW); i <= Math.min(rows.length - 1, center + DIFF_WINDOW); i += 1) keep.add(i);
  }
  const ordered = [...keep].sort((a, b) => a - b);
  const out: DiffRow[] = [];
  let previous = -2;
  for (const index of ordered) {
    if (index - previous > 1) out.push({ gap: true, cls: "", old: "", next: "", sign: "", text: "" });
    out.push(rows[index]);
    previous = index;
  }
  return out;
};

/** Edit view: reference-style diff with old/new numbers and +/− gutters. */
const DiffBlock: Component<{ file: string; diff: EditView }> = (props) => {
  const [showAll, setShowAll] = createSignal(false);
  const windowed = createMemo(() => {
    const out: DiffRow[] = [];
    for (const hunk of props.diff.hunks) {
      let old = hunk.oldStart;
      let next = hunk.newStart;
      for (const line of hunk.lines) {
        const isAdd = line.t === "+";
        const isDel = line.t === "-";
        out.push({
          gap: false,
          cls: isAdd ? "add" : isDel ? "del" : "",
          old: isAdd ? "" : String(old++),
          next: isDel ? "" : String(next++),
          sign: line.t === " " ? "" : line.t,
          text: line.s || " ",
        });
      }
    }
    return windowRows(out);
  });
  const capped = () => windowed().slice(0, MAX_DIFF_ROWS);
  const visible = () => showAll() ? capped() : capped().slice(0, MAX_INLINE_ROWS);
  const remaining = () => capped().length - visible().length;
  const stat = () => `+${props.diff.add} −${props.diff.del}`;
  return (
    <div class="code diff">
      <CodeHead file={props.file} stat={stat()} />
      <div class="code-scroll"><div class="code-body">
        <For each={visible()}>
          {(row) => (
            <Show when={row.gap} fallback={
              <div class={["ln", row.cls].filter(Boolean).join(" ")}>
                <span class="n">{row.old}</span>
                <span class="n">{row.next}</span>
                <span class="s">{row.sign}</span>
                <span class="c">{row.text}</span>
              </div>
            }>
              <div class="ln" aria-hidden="true"><span class="n" /><span class="n" /><span class="s" /><span class="c code-more">⋮</span></div>
            </Show>
          )}
        </For>
        <Show when={showAll() && windowed().length > MAX_DIFF_ROWS}>
          <div class="ln"><span class="n" /><span class="n" /><span class="s" /><span class="c code-more">… diff truncated</span></div>
        </Show>
      </div></div>
      <Show when={remaining() > 0}>
        <ExpandAllButton remaining={remaining()} onExpand={() => setShowAll(true)} />
      </Show>
    </div>
  );
};

/** Long plain-text output: first 20 lines inline, the rest behind expand-all. */
const ExpandableDocText: Component<{ text: string; nowrap?: boolean }> = (props) => {
  const [showAll, setShowAll] = createSignal(false);
  const lines = () => {
    const split = props.text.split(/\r?\n/);
    if (split.length > 0 && split[split.length - 1] === "") split.pop();
    return split;
  };
  const visible = () => showAll() ? lines() : lines().slice(0, MAX_INLINE_ROWS);
  const remaining = () => lines().length - visible().length;
  return (
    <>
      <div class={props.nowrap ? "doc-text doc-text-nowrap" : "doc-text"}>{visible().join("\n")}</div>
      <Show when={remaining() > 0}>
        <ExpandAllButton remaining={remaining()} onExpand={() => setShowAll(true)} />
      </Show>
    </>
  );
};

const kindIcon = (kind: NormalizedKind) => {
  if (kind === "read") return <FileIcon />;
  if (kind === "edit") return <EditIcon />;
  if (kind === "execute") return <TerminalIcon />;
  if (kind === "search") return <SearchIcon />;
  return <WrenchIcon />;
};

export const ToolActivity: Component<ToolActivityProps> = (props) => (
  <div class="stack">
    <For each={props.toolCalls}>
      {(toolCall) => {
        const tool = createMemo(() => normalizeToolCall(toolCall));
        const terminal = () => tool().terminalId
          ? props.terminals.find((candidate) => candidate.terminalId === tool().terminalId)
          : undefined;
        const isWorking = () => tool().status === "in_progress" || tool().status === "pending";
        const meta = () => {
          const normalized = tool();
          if (normalized.stat && normalized.file) {
            return (
              <>
                <span>{basename(normalized.file)}</span>
                <span aria-hidden="true">·</span>
                <span class="stat-add">+{normalized.stat.add}</span>
                <span class="stat-del">−{normalized.stat.del}</span>
              </>
            );
          }
          return normalized.subtitle;
        };
        return (
          <Disclosure
            title={tool().title}
            meta={meta()}
            icon={kindIcon(tool().kind)}
            state={disclosureState(toolCall.status)}
            initiallyOpen={props.sheetDetail || (props.isOpen?.(toolCall.toolCallId) ?? false)}
            onOpenChange={(open) => props.onOpenChange?.(toolCall.toolCallId, open)}
            onActivate={props.onOpenMobile && window.matchMedia("(max-width: 700px)").matches ? () => props.onOpenMobile?.(toolCall.toolCallId) : undefined}
            onExpand={props.onExpand}
          >
            {/* read: numbered file window */}
            <Show when={tool().kind === "read" && tool().read}>
              {(read) => <ReadBlock file={tool().file ?? "file"} start={read().start} lines={read().lines} />}
            </Show>

            {/* edit (or any tool carrying a diff): diff viewer */}
            <Show when={tool().diff}>
              {(diff) => <DiffBlock file={diff().file ?? tool().file ?? "patch"} diff={diff()} />}
            </Show>

            {/* edit with changes list but no parseable patch */}
            <Show when={!tool().diff && tool().changes}>
              {(changes) => (
                <div class="code code-fallback">
                  <CodeHead file={tool().file ?? "edit"} />
                  <div class="code-scroll"><div class="results">
                    <For each={changes()}>
                      {(change) => <div class="result"><span class="result-text">{`${change.operation} ${change.path ?? ""}`.trim()}</span></div>}
                    </For>
                  </div></div>
                </div>
              )}
            </Show>

            {/* edit still running with nothing yet */}
            <Show when={tool().kind === "edit" && !tool().diff && !tool().changes && isWorking()}>
              <div class="code code-fallback"><div class="doc-text doc-dim">Applying edit…</div></div>
            </Show>

            {/* edit with plain-text output but no diff: never render empty */}
            <Show when={tool().kind === "edit" && !tool().diff && !tool().changes && tool().text}>
              {(content) => (
                <div class="code code-fallback">
                  <CodeHead file={tool().file ?? "edit"} />
                  <div class="code-scroll"><ExpandableDocText text={content()} /></div>
                </div>
              )}
            </Show>

            {/* full command: subtitle truncates, the expanded area never does.
                Skipped when the terminal body already shows the same command. */}
            <Show when={tool().kind === "execute" && tool().command && terminal()?.command !== tool().command}>
              <div class="code code-fallback">
                <div class="doc-text"><span class="term-dim">$ </span>{tool().command}</div>
              </div>
            </Show>

            {/* terminal output (live streams stay fully visible) */}
            <Show when={terminal()} keyed>
              {(current) => (
                <div class="terminal">
                  <div class="term-head"><div class="term-title">terminal · {current.terminalId}</div></div>
                  <div class="term-body">
                    <Show when={current.command}><><span class="term-dim">$ </span>{current.command}{"\n"}</></Show>
                    {current.output}
                    <Show when={current.exitCode !== undefined}>{`\nexit ${current.exitCode}`}</Show>
                    <Show when={current.signal}>{`\n${current.signal}`}</Show>
                    <Show when={toolCall.status === "in_progress"}><span class="term-cursor" /></Show>
                  </div>
                </div>
              )}
            </Show>

            {/* generic text / locations for search & other tools */}
            <Show when={!tool().diff && !(tool().kind === "read" && tool().read) && !(tool().kind === "edit") && (tool().locations.length > 0 || tool().text)}>
              <div class="code code-fallback">
                <CodeHead file={tool().title} />
                <div class="code-scroll">
                  <Show when={tool().locations.length > 0}>
                    <div class="results">
                      <For each={tool().locations}>
                        {(location) => (
                          <div class="result">
                            <span class="result-loc">{location.path ?? ""}{location.line != null ? `:${location.line}` : ""}</span>
                          </div>
                        )}
                      </For>
                    </div>
                  </Show>
                  <Show when={tool().text} keyed>
                    {(content) => <ExpandableDocText text={content} nowrap={tool().kind === "execute"} />}
                  </Show>
                </div>
              </div>
            </Show>
          </Disclosure>
        );
      }}
    </For>
  </div>
);
