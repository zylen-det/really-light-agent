import { useState } from "react";
import type { FC } from "react";
import type { CreateElicitationResponse, PendingElicitation } from "../../types/acp";

interface ElicitationCardProps {
  elicitation: PendingElicitation;
  onRespond: (response: CreateElicitationResponse) => void;
}

type FormValue = string | number | boolean | string[];
type EnumOption = { const: string; title: string; description?: string | null };
type FormField = {
  name: string;
  type: "string" | "number" | "integer" | "boolean" | "array";
  title?: string | null;
  description?: string | null;
  default?: FormValue | null;
  enum?: string[] | null;
  oneOf?: EnumOption[] | null;
  format?: string | null;
  minLength?: number | null;
  maxLength?: number | null;
  pattern?: string | null;
  minimum?: number | null;
  maximum?: number | null;
  minItems?: number | null;
  maxItems?: number | null;
  items?: { type?: string; enum?: string[]; anyOf?: EnumOption[] };
};

type FormSchema = { properties?: Record<string, unknown>; required?: string[] | null };

const formSchema = (elicitation: PendingElicitation): FormSchema | undefined => {
  if (elicitation.request.mode !== "form" || !("requestedSchema" in elicitation.request)) return undefined;
  return elicitation.request.requestedSchema as FormSchema;
};

const formFields = (elicitation: PendingElicitation) =>
  Object.entries(formSchema(elicitation)?.properties ?? {})
    .map(([name, schema]) => ({ ...(schema as Omit<FormField, "name">), name }))
    .filter((field): field is FormField =>
      ["string", "number", "integer", "boolean", "array"].includes(field.type),
    );

const enumOptions = (field: FormField): EnumOption[] => {
  if (field.oneOf) return field.oneOf;
  if (field.enum) return field.enum.map((value) => ({ const: value, title: value }));
  if (field.items?.anyOf) return field.items.anyOf;
  if (field.items?.enum) return field.items.enum.map((value) => ({ const: value, title: value }));
  return [];
};

const initialValue = (field: FormField): FormValue => {
  if (field.default !== undefined && field.default !== null) return field.default;
  if (field.type === "boolean") return false;
  if (field.type === "array") return [];
  return enumOptions(field)[0]?.const ?? "";
};

const hasArrayValue = (value: FormValue | undefined, option: string) =>
  Array.isArray(value) && value.includes(option);

const responseLabel = (response: CreateElicitationResponse | undefined) => {
  if (!response) return "";
  if (response.action !== "accept") return response.action;
  const content = "content" in response ? response.content : undefined;
  return content ? Object.values(content).flat().join(", ") : "accepted";
};

export const ElicitationCard: FC<ElicitationCardProps> = ({ elicitation, onRespond }) => {
  const fields = formFields(elicitation);
  const [values, setValues] = useState<Record<string, FormValue>>(() =>
    Object.fromEntries(fields.map((field) => [field.name, initialValue(field)])),
  );
  const [touched, setTouched] = useState<Set<string>>(() => new Set());
  const required = new Set(formSchema(elicitation)?.required ?? []);

  const setValue = (name: string, value: FormValue) => {
    setTouched((current) => new Set(current).add(name));
    setValues((current) => ({ ...current, [name]: value }));
  };

  const isIncluded = (field: FormField) =>
    required.has(field.name) || field.default != null || touched.has(field.name);

  const fieldIsValid = (field: FormField) => {
    const value = values[field.name];
    if (!isIncluded(field)) return true;
    if (field.type === "string") {
      if (typeof value !== "string") return false;
      if (field.minLength != null && value.length < field.minLength) return false;
      if (field.maxLength != null && value.length > field.maxLength) return false;
      if (field.pattern && !new RegExp(field.pattern).test(value)) return false;
      if (field.format === "email" && !/^[^\s@]+@[^\s@]+\.[^\s@]+$/.test(value)) return false;
      if (field.format === "uri") {
        try {
          new URL(value);
        } catch {
          return false;
        }
      }
      if (field.format === "date" && !/^\d{4}-\d{2}-\d{2}$/.test(value)) return false;
      if (
        field.format === "date-time" &&
        (!/^\d{4}-\d{2}-\d{2}T.*(?:Z|[+-]\d{2}:\d{2})$/.test(value) || Number.isNaN(Date.parse(value)))
      ) {
        return false;
      }
      return !required.has(field.name) || value.length > 0;
    }
    if (field.type === "number" || field.type === "integer") {
      if (typeof value !== "number" || !Number.isFinite(value)) return false;
      if (field.type === "integer" && !Number.isInteger(value)) return false;
      if (field.minimum != null && value < field.minimum) return false;
      return field.maximum == null || value <= field.maximum;
    }
    if (field.type === "boolean") return typeof value === "boolean";
    if (!Array.isArray(value)) return false;
    if (field.minItems != null && value.length < field.minItems) return false;
    return field.maxItems == null || value.length <= field.maxItems;
  };

  const canAccept = fields.every(fieldIsValid);
  const acceptedContent = () =>
    Object.fromEntries(fields.filter(isIncluded).map((field) => [field.name, values[field.name]]));
  const accept = () => onRespond({ action: "accept", content: acceptedContent() });

  const toggleArrayValue = (field: FormField, option: string) => {
    const current = values[field.name];
    const selected = Array.isArray(current) ? current : [];
    setValue(
      field.name,
      selected.includes(option) ? selected.filter((v) => v !== option) : [...selected, option],
    );
  };

  return (
    <div className={["elicit", elicitation.response && "done"].filter(Boolean).join(" ")}>
      <div className="elicit-title">{elicitation.request.message}</div>
      <div className="elicit-desc">Agent requested structured input through elicitation/create.</div>
      {!elicitation.response ? (
        <>
          {fields.map((field) => {
            const options = enumOptions(field);
            return (
              <div key={field.name} className="elicit-field">
                <div className="elicit-desc">
                  {field.title ?? field.name}
                  {required.has(field.name) ? " · required" : ""}
                </div>
                {field.description && <div className="elicit-desc">{field.description}</div>}
                {field.type === "string" && options.length > 0 ? (
                  <div className="choice-row">
                    {options.map((option) => (
                      <button
                        key={option.const}
                        className={["choice", values[field.name] === option.const && "selected"]
                          .filter(Boolean)
                          .join(" ")}
                        type="button"
                        onClick={() => setValue(field.name, option.const)}
                        title={option.description ?? undefined}
                      >
                        {option.title}
                      </button>
                    ))}
                  </div>
                ) : field.type === "string" ? (
                  <input
                    className="elicit-input"
                    type={
                      field.format === "email"
                        ? "email"
                        : field.format === "date"
                          ? "date"
                          : field.format === "uri"
                            ? "url"
                            : "text"
                    }
                    value={String(values[field.name] ?? "")}
                    minLength={field.minLength ?? undefined}
                    maxLength={field.maxLength ?? undefined}
                    pattern={field.pattern ?? undefined}
                    onChange={(event) => setValue(field.name, event.currentTarget.value)}
                  />
                ) : field.type === "number" || field.type === "integer" ? (
                  <input
                    className="elicit-input"
                    type="number"
                    value={String(values[field.name] ?? "")}
                    min={field.minimum ?? undefined}
                    max={field.maximum ?? undefined}
                    step={field.type === "integer" ? 1 : "any"}
                    onChange={(event) =>
                      setValue(
                        field.name,
                        event.currentTarget.value === "" ? "" : Number(event.currentTarget.value),
                      )
                    }
                  />
                ) : field.type === "boolean" ? (
                  <button
                    className={["choice", values[field.name] === true && "selected"]
                      .filter(Boolean)
                      .join(" ")}
                    type="button"
                    onClick={() => setValue(field.name, values[field.name] !== true)}
                  >
                    {values[field.name] === true ? "Enabled" : "Disabled"}
                  </button>
                ) : field.type === "array" ? (
                  <div className="choice-row">
                    {options.map((option) => (
                      <button
                        key={option.const}
                        className={[
                          "choice",
                          hasArrayValue(values[field.name], option.const) && "selected",
                        ]
                          .filter(Boolean)
                          .join(" ")}
                        type="button"
                        onClick={() => toggleArrayValue(field, option.const)}
                        title={option.description ?? undefined}
                      >
                        {option.title}
                      </button>
                    ))}
                  </div>
                ) : null}
              </div>
            );
          })}
          <button className="elicit-submit" type="button" disabled={!canAccept} onClick={accept}>
            Continue
          </button>
          <div className="choice-row">
            <button className="choice" type="button" onClick={() => onRespond({ action: "decline" })}>
              Decline
            </button>
            <button className="choice" type="button" onClick={() => onRespond({ action: "cancel" })}>
              Cancel
            </button>
          </div>
        </>
      ) : (
        <div className="elicit-result">
          {responseLabel(elicitation.response)} · elicitation resolved
        </div>
      )}
    </div>
  );
};
