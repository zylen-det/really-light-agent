import type { FC } from "react";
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
} from "lucide-react";
import type { LucideIcon } from "lucide-react";

const wrap =
  (Icon: LucideIcon, className?: string): FC =>
  () => (
    <Icon
      className={className}
      size={24}
      stroke="var(--color-current)"
      strokeWidth={2}
      aria-hidden="true"
    />
  );

export const MenuIcon = wrap(Menu);
export const MoreIcon = wrap(Ellipsis);
export const PlusIcon = wrap(Plus);
export const SearchIcon = wrap(Search);
export const CheckIcon = wrap(Check);
export const ChevronIcon = wrap(ChevronDown, "chev");
export const ErrorIcon = wrap(CircleAlert);
export const FileIcon = wrap(File);
export const TerminalIcon = wrap(Terminal);
export const StopIcon = wrap(Square);
export const SendIcon = wrap(ArrowUp, "arrow");
export const DownIcon = wrap(ArrowDown);
export const ShieldIcon = wrap(ShieldCheck);
export const EditIcon = wrap(Pencil);
export const LinesIcon = wrap(List);
export const ResumeIcon = wrap(History);
export const LinkIcon = wrap(Link);
export const ModelIcon = wrap(Bot);
export const WrenchIcon = wrap(Wrench);
export const TrashIcon = wrap(Trash2);
