import { useMemo, useState } from "react";
import type { FC } from "react";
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

const MAX_INLINE_ROWS = 20;
const MAX_DIFF_ROWS = 400;

const disclosureState = (status?: string | null) => {
  if (status === "completed") return "complete" as const;
  if (status === "in_progress" || status === "pending") return "running" as const;
  if (status === "failed" || status === "cancelled") return "failed" as const;
  return undefined;
};

const shortenMiddle = (path: string, max = 64) => {
  if (path.length <= max) return path;
  const keep = Math.floor((max - 1) / 2);
  return `${path.slice(0, keep)}…${path.slice(path.length - keep)}`;
};

const CodeHead: FC<{ file: string; stat?: string }> = ({ file, stat }) => (
  <div className="code-head">
    <span className="code-file" title={file}>
      {shortenMiddle(file)}
    </span>
    {stat && <span className="code-stat">{stat}</span>}
  </div>
);

const ExpandAllButton: FC<{ remaining: number; onExpand: () => void }> = ({
  remaining,
  onExpand,
}) => (
  <button className="expand-all" type="button" onClick={onExpand}>
    <ChevronIcon />
    <span>Show {remaining}+ more lines</span>
  </button>
);

const ReadBlock: FC<{ file: string; start: number; lines: string[] }> = ({ file, start, lines }) => {
  const [showAll, setShowAll] = useState(false);
  const visible = showAll ? lines : lines.slice(0, MAX_INLINE_ROWS);
  const remaining = lines.length - visible.length;
  const end = start + lines.length - 1;
  const stat =
    lines.length > 1 && start > 1 ? `lines ${start}–${end}` : `${lines.length} lines`;

  return (
    <div className="code code-read">
      <CodeHead file={file} stat={stat} />
      <div className="code-scroll">
        <div className="code-body">
          {visible.map((line, index) => (
            <div key={index} className="ln">
              <span className="n">{start + index}</span>
              <span className="c">{line || " "}</span>
            </div>
          ))}
        </div>
      </div>
      {remaining > 0 && <ExpandAllButton remaining={remaining} onExpand={() => setShowAll(true)} />}
    </div>
  );
};

type DiffRow = { gap: boolean; cls: string; old: string; next: string; sign: string; text: string };

const DIFF_WINDOW = 5;
const windowRows = (rows: DiffRow[]) => {
  const changed = rows
    .map((row, index) => (row.cls !== "" && !row.gap ? index : -1))
    .filter((index) => index >= 0);
  if (changed.length === 0) return rows;
  const keep = new Set<number>();
  for (const center of changed) {
    for (
      let i = Math.max(0, center - DIFF_WINDOW);
      i <= Math.min(rows.length - 1, center + DIFF_WINDOW);
      i += 1
    ) {
      keep.add(i);
    }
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

const DiffBlock: FC<{ file: string; diff: EditView }> = ({ file, diff }) => {
  const [showAll, setShowAll] = useState(false);
  const windowed = useMemo(() => {
    const out: DiffRow[] = [];
    for (const hunk of diff.hunks) {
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
  }, [diff]);

  const capped = windowed.slice(0, MAX_DIFF_ROWS);
  const visible = showAll ? capped : capped.slice(0, MAX_INLINE_ROWS);
  const remaining = capped.length - visible.length;
  const stat = `+${diff.add} −${diff.del}`;

  return (
    <div className="code diff">
      <CodeHead file={file} stat={stat} />
      <div className="code-scroll">
        <div className="code-body">
          {visible.map((row, index) =>
            row.gap ? (
              <div key={`gap-${index}`} className="ln" aria-hidden="true">
                <span className="n" />
                <span className="n" />
                <span className="s" />
                <span className="c code-more">⋮</span>
              </div>
            ) : (
              <div key={index} className={["ln", row.cls].filter(Boolean).join(" ")}>
                <span className="n">{row.old}</span>
                <span className="n">{row.next}</span>
                <span className="s">{row.sign}</span>
                <span className="c">{row.text}</span>
              </div>
            ),
          )}
          {showAll && windowed.length > MAX_DIFF_ROWS && (
            <div className="ln">
              <span className="n" />
              <span className="n" />
              <span className="s" />
              <span className="c code-more">… diff truncated</span>
            </div>
          )}
        </div>
      </div>
      {remaining > 0 && <ExpandAllButton remaining={remaining} onExpand={() => setShowAll(true)} />}
    </div>
  );
};

const ExpandableDocText: FC<{ text: string; nowrap?: boolean }> = ({ text, nowrap }) => {
  const [showAll, setShowAll] = useState(false);
  const lines = useMemo(() => {
    const split = text.split(/\r?\n/);
    if (split.length > 0 && split[split.length - 1] === "") split.pop();
    return split;
  }, [text]);

  const visible = showAll ? lines : lines.slice(0, MAX_INLINE_ROWS);
  const remaining = lines.length - visible.length;

  return (
    <>
      <div className={nowrap ? "doc-text doc-text-nowrap" : "doc-text"}>{visible.join("\n")}</div>
      {remaining > 0 && <ExpandAllButton remaining={remaining} onExpand={() => setShowAll(true)} />}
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

const ToolActivityItem: FC<{
  toolCall: ToolCallUpdate;
  terminals: readonly TerminalView[];
  onExpand?: (element: HTMLElement) => void;
  isOpen?: (id: string) => boolean;
  onOpenChange?: (id: string, open: boolean) => void;
  onOpenMobile?: (id: string) => void;
  sheetDetail?: boolean;
}> = ({ toolCall, terminals, onExpand, isOpen, onOpenChange, onOpenMobile, sheetDetail }) => {
  const tool = useMemo(() => normalizeToolCall(toolCall), [toolCall]);
  const terminal = tool.terminalId
    ? terminals.find((candidate) => candidate.terminalId === tool.terminalId)
    : undefined;
  const isWorking = tool.status === "in_progress" || tool.status === "pending";
  const meta =
    tool.stat && tool.file ? (
      <>
        <span>{basename(tool.file)}</span>
        <span aria-hidden="true">·</span>
        <span className="stat-add">+{tool.stat.add}</span>
        <span className="stat-del">−{tool.stat.del}</span>
      </>
    ) : (
      tool.subtitle
    );

  return (
    <Disclosure
      title={tool.title}
      meta={meta}
      icon={kindIcon(tool.kind)}
      state={disclosureState(toolCall.status)}
      initiallyOpen={sheetDetail || (isOpen?.(toolCall.toolCallId) ?? false)}
      onOpenChange={(open) => onOpenChange?.(toolCall.toolCallId, open)}
      onActivate={
        onOpenMobile && window.matchMedia("(max-width: 700px)").matches
          ? () => onOpenMobile(toolCall.toolCallId)
          : undefined
      }
      onExpand={onExpand}
    >
      {tool.kind === "read" && tool.read && (
        <ReadBlock file={tool.file ?? "file"} start={tool.read.start} lines={tool.read.lines} />
      )}

      {tool.diff && <DiffBlock file={tool.diff.file ?? tool.file ?? "patch"} diff={tool.diff} />}

      {!tool.diff && tool.changes && (
        <div className="code code-fallback">
          <CodeHead file={tool.file ?? "edit"} />
          <div className="code-scroll">
            <div className="results">
              {tool.changes.map((change, index) => (
                <div key={index} className="result">
                  <span className="result-text">{`${change.operation} ${change.path ?? ""}`.trim()}</span>
                </div>
              ))}
            </div>
          </div>
        </div>
      )}

      {tool.kind === "edit" && !tool.diff && !tool.changes && isWorking && (
        <div className="code code-fallback">
          <div className="doc-text doc-dim">Applying edit…</div>
        </div>
      )}

      {tool.kind === "edit" && !tool.diff && !tool.changes && tool.text && (
        <div className="code code-fallback">
          <CodeHead file={tool.file ?? "edit"} />
          <div className="code-scroll">
            <ExpandableDocText text={tool.text} />
          </div>
        </div>
      )}

      {tool.kind === "execute" && tool.command && terminal?.command !== tool.command && (
        <div className="code code-fallback">
          <div className="doc-text">
            <span className="term-dim">$ </span>
            {tool.command}
          </div>
        </div>
      )}

      {terminal && (
        <div className="terminal">
          <div className="term-head">
            <div className="term-title">terminal · {terminal.terminalId}</div>
          </div>
          <div className="term-body">
            {terminal.command && (
              <>
                <span className="term-dim">$ </span>
                {terminal.command}
                {"\n"}
              </>
            )}
            {terminal.output}
            {terminal.exitCode !== undefined && `\nexit ${terminal.exitCode}`}
            {terminal.signal && `\n${terminal.signal}`}
            {toolCall.status === "in_progress" && <span className="term-cursor" />}
          </div>
        </div>
      )}

      {!tool.diff &&
        !(tool.kind === "read" && tool.read) &&
        tool.kind !== "edit" &&
        (tool.locations.length > 0 || tool.text) && (
          <div className="code code-fallback">
            <CodeHead file={tool.title} />
            <div className="code-scroll">
              {tool.locations.length > 0 && (
                <div className="results">
                  {tool.locations.map((location, index) => (
                    <div key={index} className="result">
                      <span className="result-loc">
                        {location.path ?? ""}
                        {location.line != null ? `:${location.line}` : ""}
                      </span>
                    </div>
                  ))}
                </div>
              )}
              {tool.text && (
                <ExpandableDocText text={tool.text} nowrap={tool.kind === "execute"} />
              )}
            </div>
          </div>
        )}
    </Disclosure>
  );
};

export const ToolActivity: FC<ToolActivityProps> = ({
  toolCalls,
  terminals,
  onExpand,
  isOpen,
  onOpenChange,
  onOpenMobile,
  sheetDetail,
}) => (
  <div className="stack">
    {toolCalls.map((toolCall) => (
      <ToolActivityItem
        key={toolCall.toolCallId}
        toolCall={toolCall}
        terminals={terminals}
        onExpand={onExpand}
        isOpen={isOpen}
        onOpenChange={onOpenChange}
        onOpenMobile={onOpenMobile}
        sheetDetail={sheetDetail}
      />
    ))}
  </div>
);
