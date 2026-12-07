const pad = (value: number) => String(value).padStart(2, "0");

/** Formats session activity using the same labels as the TUI resume dialog. */
export function relativeTime(value: string | Date | null | undefined, now = new Date()) {
  if (!value) return "Unknown time";
  const time = value instanceof Date ? value : new Date(value);
  if (Number.isNaN(time.getTime())) return "Unknown time";

  let elapsed = now.getTime() - time.getTime();
  if (elapsed < 0) elapsed = 0;
  if (elapsed < 60_000) return "Just now";

  if (elapsed < 3_600_000) {
    const minutes = Math.floor(elapsed / 60_000);
    return `${minutes} minute${minutes === 1 ? "" : "s"} ago`;
  }

  const sameDay = time.getFullYear() === now.getFullYear()
    && time.getMonth() === now.getMonth()
    && time.getDate() === now.getDate();
  if (elapsed < 86_400_000 && sameDay) {
    const hours = Math.floor(elapsed / 3_600_000);
    return `${hours} hour${hours === 1 ? "" : "s"} ago`;
  }

  const yesterday = new Date(now);
  yesterday.setDate(yesterday.getDate() - 1);
  if (time.getFullYear() === yesterday.getFullYear()
    && time.getMonth() === yesterday.getMonth()
    && time.getDate() === yesterday.getDate()) {
    return `Yesterday ${pad(time.getHours())}:${pad(time.getMinutes())}`;
  }

  return `${time.getFullYear()}-${pad(time.getMonth() + 1)}-${pad(time.getDate())} ${pad(time.getHours())}:${pad(time.getMinutes())}`;
}
