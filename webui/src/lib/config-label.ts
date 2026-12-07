import type { SessionConfigOption } from "../types/acp";

export function permissionLabel(value: string, fallback: string): string {
  if (value.toLowerCase() === "ask") return "ask";
  if (value.toLowerCase() === "yolo") return "yolo";
  return fallback;
}

export function configSummary(options: readonly SessionConfigOption[]): string {
  const label = (id: string) => {
    const option = options.find((item) => item.configId === id || item.category === id);
    if (!option || option.type !== "select" || !("currentValue" in option) || typeof option.currentValue !== "string" || !("options" in option) || !Array.isArray(option.options)) return undefined;
    const values = option.options.flatMap((entry) => "options" in entry ? entry.options : [entry]);
    const name = values.find((value) => value.value === option.currentValue)?.name ?? option.currentValue;
    return id === "permission" ? permissionLabel(option.currentValue, name) : name;
  };
  return [label("model"), label("reasoning"), label("permission")].filter(Boolean).join(" · ") || "Configuration";
}
