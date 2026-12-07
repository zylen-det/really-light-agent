import { For } from "solid-js";
import type { Component } from "solid-js";
import { Dynamic } from "@solidjs/web";
import {
  ArrowDown,
  ArrowUp,
  Bot,
  Check,
  ChevronDown,
  CircleAlert,
  Ellipsis,
  File,
  History,
  Link,
  List,
  Menu,
  Pencil,
  Plus,
  Search,
  ShieldCheck,
  Square,
  Terminal,
  Trash2,
  Wrench,
} from "lucide";

type LucideNode = readonly [
  tag: string,
  attributes: Record<string, string | number | undefined>,
];
type LucideIconData = readonly LucideNode[];

interface LucideIconProps {
  icon: LucideIconData;
  class?: string;
}

const LucideIcon: Component<LucideIconProps> = (props) => (
  <svg
    class={props.class}
    xmlns="http://www.w3.org/2000/svg"
    width="24"
    height="24"
    viewBox="0 0 24 24"
    fill="none"
    stroke="var(--color-current)"
    stroke-width="2"
    stroke-linecap="round"
    stroke-linejoin="round"
    aria-hidden="true"
  >
    <For each={props.icon}>
      {(node) => <Dynamic component={node[0] as "path"} {...node[1]} />}
    </For>
  </svg>
);

const icon =
  (data: LucideIconData, className?: string): Component =>
  () => <LucideIcon icon={data} class={className} />;

export const MenuIcon = icon(Menu);
export const MoreIcon = icon(Ellipsis);
export const PlusIcon = icon(Plus);
export const SearchIcon = icon(Search);
export const CheckIcon = icon(Check);
export const ChevronIcon = icon(ChevronDown, "chev");
export const ErrorIcon = icon(CircleAlert);
export const FileIcon = icon(File);
export const TerminalIcon = icon(Terminal);
export const StopIcon = icon(Square);
export const SendIcon = icon(ArrowUp, "arrow");
export const DownIcon = icon(ArrowDown);
export const ShieldIcon = icon(ShieldCheck);
export const EditIcon = icon(Pencil);
export const LinesIcon = icon(List);
export const ResumeIcon = icon(History);
export const LinkIcon = icon(Link);
export const ModelIcon = icon(Bot);
export const WrenchIcon = icon(Wrench);
export const TrashIcon = icon(Trash2);
