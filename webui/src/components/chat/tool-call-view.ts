import type { ToolCallContent, ToolCallUpdate } from "../../types/acp";

/**
 * Normalization layer for tool calls.
 *
 * OpenCode and pi disagree on field names, lifecycle, and where they stash
 * payloads (probe-verified):
 * - path key: opencode `rawInput.filePath` + `locations`, pi `rawInput.path`, no locations
 * - opencode read numbers live in `rawOutput.metadata.display`, pi sends none
 * - opencode edit diff: snippet `{path, oldText, newText}` + authoritative
 *   patch in `rawOutput.metadata.filediff`; pi edit diff: `result.details.patch`
 *   forwarded as `{changes, patch}`, start args `{path, edits}`
 * - opencode completed updates omit kind/locations and overwrite title with a
 *   relative path; pi keeps the tool name as title throughout
 *
 * Everything agent-specific is resolved here. Renderers consume
 * NormalizedTool and stay agent-agnostic.
 */

export type NormalizedKind = "read" | "edit" | "execute" | "search" | "other";

export type DiffLine = { t: " " | "+" | "-"; s: string };
export type DiffHunk = { oldStart: number; newStart: number; lines: DiffLine[] };
export type EditView = { file?: string; hunks: DiffHunk[]; add: number; del: number };

export interface NormalizedTool {
  kind: NormalizedKind;
  /** Display title: the tool name (e.g. Read, Run, Search). */
  title: string;
  /** Display subtitle: the target (e.g. filename, command, query). */
  subtitle: string;
  file?: string;
  read?: { lines: string[]; start: number };
  diff?: EditView;
  changes?: Array<{ operation: string; path?: string }>;
  text?: string;
  locations: Array<{ path?: string; line?: number | null }>;
  terminalId?: string;
  status?: string | null;
  /** Full untruncated command for execute tools (subtitle carries the truncated one). */
  command?: string;
  /** Add/remove counts backing a colored subtitle stat (edit diffs). */
  stat?: { add: number; del: number };
}

type StandardContentItem = { type: "content"; content: { type: string; text?: string } };
/** Demo/mock diff shape (patch-based). */
type StandardDiffItem = {
  type: "diff";
  changes: Array<{ operation: string; path?: string }>;
  patch?: { text: string } | null;
};
/** Real ACP spec diff shape: `{ type: "diff", path, oldText, newText }`. */
type SpecDiffItem = {
  type: "diff";
  path: string;
  oldText?: string | null;
  newText: string;
};

type Location = { path?: string; line?: number | null };

const KIND_TITLES: Record<NormalizedKind, string> = {
  read: "Read",
  edit: "Edit",
  execute: "Run",
  search: "Search",
  other: "Tool call",
};

const COMMAND_KEYS = ["command", "cmd", "commandLine", "script"];
const QUERY_KEYS = ["query", "pattern", "text", "prompt", "q", "keyword"];
const PATH_KEYS = ["path", "filePath", "file", "filename", "absolutePath"];

export const asRecord = (value: unknown): Record<string, unknown> =>
  value !== null && typeof value === "object" && !Array.isArray(value) ? value as Record<string, unknown> : {};

const strField = (record: Record<string, unknown>, keys: string[]) => {
  for (const key of keys) {
    const value = record[key];
    if (typeof value === "string" && value) return value;
  }
  return undefined;
};

const numField = (record: Record<string, unknown>, keys: string[]) => {
  for (const key of keys) {
    const value = record[key];
    if (typeof value === "number" && Number.isFinite(value)) return value;
  }
  return undefined;
};

export const basename = (path: string) => path.split("/").filter(Boolean).at(-1) ?? path;

export const truncate = (value: string, max = 60) =>
  value.length > max ? `${value.slice(0, max - 1)}…` : value;

const oneLine = (value: string) => value.replace(/\s+/g, " ").trim();

const textContent = (item: ToolCallContent) => {
  if (item.type !== "content" || !("content" in item)) return undefined;
  const content = (item as StandardContentItem).content;
  return content.type === "text" && typeof content.text === "string" ? content.text : undefined;
};

const diffContent = (item: ToolCallContent) => item.type === "diff" && "changes" in item ? item as StandardDiffItem : undefined;

const specDiffContent = (item: ToolCallContent) =>
  item.type === "diff" && "newText" in item && typeof (item as SpecDiffItem).newText === "string"
    ? item as SpecDiffItem
    : undefined;

const terminalReference = (item: ToolCallContent) => item.type === "terminal" && "terminalId" in item ? String(item.terminalId) : undefined;

const splitLines = (text: string) => {
  const lines = text.split(/\r?\n/);
  if (lines.length > 0 && lines[lines.length - 1] === "") lines.pop();
  return lines;
};

const HUNK_HEAD = /^@@ -(\d+)(?:,\d+)? \+(\d+)(?:,\d+)? @@/;

/** Parse a unified diff patch into hunks with old/new line numbers. */
export const parsePatch = (patch: string): Omit<EditView, "file"> & { file?: string } => {
  const hunks: DiffHunk[] = [];
  let current: DiffHunk | undefined;
  let file: string | undefined;
  let add = 0;
  let del = 0;
  const ensureHunk = () => {
    if (!current) {
      current = { oldStart: 1, newStart: 1, lines: [] };
      hunks.push(current);
    }
    return current;
  };
  for (const rawLine of patch.split(/\r?\n/)) {
    if (rawLine.startsWith("diff --git") || rawLine.startsWith("index ") || rawLine.startsWith("*** ")) continue;
    if (rawLine.startsWith("--- ")) {
      file ??= rawLine.slice(4).trim().replace(/^a\//, "");
      continue;
    }
    if (rawLine.startsWith("+++ ")) {
      file = rawLine.slice(4).trim().replace(/^b\//, "");
      continue;
    }
    const head = HUNK_HEAD.exec(rawLine);
    if (head) {
      current = { oldStart: Number(head[1]), newStart: Number(head[2]), lines: [] };
      hunks.push(current);
      continue;
    }
    if (rawLine.startsWith("\\ ")) continue;
    const marker = rawLine[0];
    if (marker === "+" || marker === "-" || marker === " ") {
      ensureHunk().lines.push({ t: marker, s: rawLine.slice(1) });
      if (marker === "+") add += 1;
      if (marker === "-") del += 1;
    }
  }
  return { file, hunks, add, del };
};

const DIFF_CONTEXT = 5;

/**
 * Line-diff oldText/newText into a single focused hunk: common prefix/suffix
 * collapse to DIFF_CONTEXT lines so large files stay readable. O(n).
 */
export const diffTexts = (oldText: string | null | undefined, newText: string): Omit<EditView, "file"> => {
  const oldLines = oldText ? splitLines(oldText) : [];
  const newLines = splitLines(newText);
  let prefix = 0;
  while (prefix < oldLines.length && prefix < newLines.length && oldLines[prefix] === newLines[prefix]) prefix += 1;
  let suffix = 0;
  while (
    suffix < oldLines.length - prefix &&
    suffix < newLines.length - prefix &&
    oldLines[oldLines.length - 1 - suffix] === newLines[newLines.length - 1 - suffix]
  ) suffix += 1;
  const ctxBefore = Math.min(DIFF_CONTEXT, prefix);
  const ctxAfter = Math.min(DIFF_CONTEXT, suffix);
  const lines: DiffLine[] = [];
  for (let i = prefix - ctxBefore; i < prefix; i += 1) lines.push({ t: " ", s: oldLines[i] });
  for (let i = prefix; i < oldLines.length - suffix; i += 1) lines.push({ t: "-", s: oldLines[i] });
  for (let i = prefix; i < newLines.length - suffix; i += 1) lines.push({ t: "+", s: newLines[i] });
  for (let i = newLines.length - suffix; i < newLines.length - suffix + ctxAfter; i += 1) lines.push({ t: " ", s: newLines[i] });
  const hunkStart = Math.max(1, prefix - ctxBefore + 1);
  return {
    hunks: [{ oldStart: hunkStart, newStart: hunkStart, lines }],
    add: Math.max(0, newLines.length - suffix - prefix),
    del: Math.max(0, oldLines.length - suffix - prefix),
  };
};

/** OpenCode tucks the authoritative unified diff here on completed edits. */
const filediffPatch = (toolCall: ToolCallUpdate): EditView | undefined => {
  const metadata = asRecord(asRecord(toolCall.rawOutput).metadata);
  const filediff = asRecord(metadata.filediff);
  const patch = typeof filediff.patch === "string" && filediff.patch.trim() ? filediff.patch : undefined;
  if (!patch) return undefined;
  const parsed = parsePatch(patch);
  if (parsed.hunks.length === 0) return undefined;
  return {
    file: parsed.file ?? (typeof filediff.file === "string" ? filediff.file : undefined),
    hunks: parsed.hunks,
    add: parsed.add,
    del: parsed.del,
  };
};

/** Priority: filediff.patch (exact numbers) → spec → patch shape → rawInput edits. */
const resolveDiff = (toolCall: ToolCallUpdate): EditView | undefined => {
  const fromFilediff = filediffPatch(toolCall);
  if (fromFilediff) return fromFilediff;
  const spec = toolCall.content?.map(specDiffContent).find(Boolean);
  if (spec) return { file: spec.path, ...diffTexts(spec.oldText, spec.newText) };
  const rawEdits = asRecord(toolCall.rawInput).edits;
  if (Array.isArray(rawEdits) && rawEdits.length > 0) {
    const hunks: DiffHunk[] = [];
    let add = 0;
    let del = 0;
    for (const entry of rawEdits) {
      const edit = asRecord(entry);
      const oldText = typeof edit.oldText === "string" ? edit.oldText : typeof edit.oldString === "string" ? edit.oldString : undefined;
      const newText = typeof edit.newText === "string" ? edit.newText : typeof edit.newString === "string" ? edit.newString : undefined;
      if (oldText === undefined || newText === undefined) continue;
      const partial = diffTexts(oldText, newText);
      hunks.push(...partial.hunks);
      add += partial.add;
      del += partial.del;
    }
    if (hunks.length > 0) return { hunks, add, del };
  }
  const item = toolCall.content?.map(diffContent).find(Boolean);
  const patch = item?.patch?.text;
  if (patch) {
    const parsed = parsePatch(patch);
    if (parsed.hunks.length > 0) {
      return {
        file: parsed.file ?? item?.changes.map((change) => change.path).find(Boolean),
        hunks: parsed.hunks,
        add: parsed.add,
        del: parsed.del,
      };
    }
  }
  return undefined;
};

const resolveFile = (toolCall: ToolCallUpdate) => {
  const fromLocations = toolCall.locations?.map((location) => (location as Location).path).find(Boolean);
  if (fromLocations) return fromLocations;
  return strField(asRecord(toolCall.rawInput), PATH_KEYS);
};

/** 1-based start line of a read window, if the backend told us. */
const resolveStartLine = (toolCall: ToolCallUpdate) => {
  const fromLocations = toolCall.locations?.map((location) => (location as Location).line).find((line) => typeof line === "number");
  if (typeof fromLocations === "number") return Math.max(1, Math.floor(fromLocations));
  const input = asRecord(toolCall.rawInput);
  const direct = numField(input, ["line", "startLine", "start", "lineNumber"]);
  if (direct !== undefined) return Math.max(1, Math.floor(direct));
  const offset = numField(input, ["offset"]);
  if (offset !== undefined) return Math.max(1, Math.floor(offset) + 1);
  // OpenCode reports the read window here on completed reads.
  const display = asRecord(asRecord(asRecord(toolCall.rawOutput).metadata).display);
  const lineStart = numField(display, ["lineStart"]);
  if (lineStart !== undefined) return Math.max(1, Math.floor(lineStart));
  return undefined;
};

const normalizeKind = (raw?: string | null): NormalizedKind =>
  raw === "read" || raw === "edit" || raw === "execute" || raw === "search" ? raw : "other";

/**
 * OpenCode omits kind on completed updates, so infer it from payload signals
 * when the backend didn't say. Conservative on purpose: unknown stays other.
 */
const inferKind = (toolCall: ToolCallUpdate): NormalizedKind => {
  const direct = normalizeKind(toolCall.kind);
  if (direct !== "other") return direct;
  const input = asRecord(toolCall.rawInput);
  if (typeof input.command === "string" || typeof input.cmd === "string") return "execute";
  if (typeof input.query === "string" || typeof input.pattern === "string") return "search";
  const metadata = asRecord(asRecord(toolCall.rawOutput).metadata);
  if (asRecord(metadata.filediff).patch) return "edit";
  const items = toolCall.content ?? [];
  if (items.some((item) => specDiffContent(item) ?? diffContent(item))) return "edit";
  const edits = input.edits;
  if (Array.isArray(edits) && edits.length > 0) return "edit";
  if (typeof input.oldString === "string" || typeof input.oldText === "string") return "edit";
  const hasText = items.some((item) => textContent(item));
  const display = asRecord(metadata.display);
  if (hasText && (display.lineStart !== undefined || resolveFile(toolCall))) return "read";
  return "other";
};

/** Bare backend tool names render as-is; `bash` runs show as Run for consistency. */
const humanizeToolName = (name: string) => {
  if (name === "bash") return "Run";
  return name.charAt(0).toUpperCase() + name.slice(1);
};

/** A backend title is only a tool name when it's a bare token (opencode
 *  overwrites title with a relative path on completion; mocks use sentences). */
const bareToolName = (title: string | undefined) =>
  title && !title.includes("/") && !title.includes("\\") && !title.includes(" ") && title.length <= 24
    ? title
    : undefined;

export const normalizeToolCall = (toolCall: ToolCallUpdate): NormalizedTool => {
  const kind = inferKind(toolCall);
  const rawTitle = typeof toolCall.title === "string" ? toolCall.title : undefined;
  const bare = bareToolName(rawTitle);
  const title = bare ? humanizeToolName(bare) : KIND_TITLES[kind];
  const file = resolveFile(toolCall);
  const base = file ? basename(file) : undefined;
  const input = asRecord(toolCall.rawInput);
  const text = toolCall.content?.map(textContent).find((entry) => entry !== undefined && entry !== "");
  const locations = (toolCall.locations ?? []).map((location) => {
    const record = location as Location;
    return { path: record.path, line: record.line };
  });
  const terminalId = toolCall.content?.map(terminalReference).find(Boolean);
  const command = strField(input, COMMAND_KEYS);
  const query = strField(input, QUERY_KEYS);
  // Descriptive backend titles (mock sentences) are a good subtitle fallback.
  const titleFallback = rawTitle && rawTitle !== title ? rawTitle : undefined;

  const diff = kind === "edit" || kind === "other" ? resolveDiff(toolCall) : undefined;

  let subtitle: string;
  if (kind === "read") {
    const lines = text ? splitLines(text) : undefined;
    const start = resolveStartLine(toolCall) ?? 1;
    if (base && lines) {
      subtitle = lines.length > 1 && start > 1
        ? `${base} · lines ${start}–${start + lines.length - 1}`
        : `${base} · ${lines.length} lines`;
    } else {
      subtitle = base ?? title;
    }
  } else if (kind === "edit") {
    if (base && diff) subtitle = `${base} · +${diff.add} −${diff.del}`;
    else subtitle = base ?? titleFallback ?? title;
  } else if (kind === "execute") {
    subtitle = command ? truncate(oneLine(command)) : base ?? titleFallback ?? kind;
  } else if (kind === "search") {
    if (query) subtitle = truncate(oneLine(query));
    else if (locations.length > 0) {
      subtitle = locations.length === 1 && locations[0].path ? basename(locations[0].path!) : `${locations.length} locations`;
    } else subtitle = base ?? titleFallback ?? title;
  } else {
    if (base && diff) subtitle = `${base} · +${diff.add} −${diff.del}`;
    else subtitle = base ?? query ?? titleFallback ?? kind;
  }

  const start = resolveStartLine(toolCall) ?? 1;
  return {
    kind,
    title,
    subtitle,
    file,
    read: kind === "read" && text ? { lines: splitLines(text), start } : undefined,
    diff,
    changes: toolCall.content?.map(diffContent).find(Boolean)?.changes,
    text,
    locations,
    terminalId,
    status: toolCall.status,
    command,
    stat: diff && file ? { add: diff.add, del: diff.del } : undefined,
  };
};
