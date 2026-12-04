import { useEffect, useId, useRef, useState } from "react";
import { t } from "../../../i18n";
import { errorText, isAbort } from "../../../lib/api";
import { hubHasExt } from "../../../lib/extension-api";
import {
  asksFirst, choiceLabel, clearExtensionSecret, entryID, entryItems, entryKey, fieldLabel, fieldPath, fieldTitle, isEntryList, listItems,
  machineStatus, nodeProgramStatus, pickerChoices, placeholder, removeHandoffRule, same, secretState,
  setExtensionSecret, setExtensionSecretReference, valueAt,
  type ExtensionField, type ExtensionNodeState, type ExtensionSecret, type HandoffRule, type Json, type JsonObject, type PickerLauncher, type SecretUser,
} from "../../../lib/extensions";
import { loadLaunchers } from "../../../lib/launcher-list";
import { composing } from "../../../lib/send-history";
import { useStore } from "../../../lib/store";
import { Button, cx, Dialog, IconButton, toast } from "../../../ui/atoms";
import { Icon } from "../../../ui/icons";
import { SEARCHABLE_SELECT_THRESHOLD, SearchableSelect } from "../../../ui/SearchableSelect";
import { TriageRuleField } from "../../../ui/TriageRuleField";
import { Row, SettingsHint, Switch } from "../SettingsParts";
import type { ExtensionMutation, Typed } from "./extensionDrafts";

const inputClass = "h-8 w-full rounded-control bg-field px-2.5 text-[12.5px] text-ink outline-none placeholder:text-ink-3 focus:shadow-[inset_0_0_0_1px_var(--accent)] disabled:opacity-60";

export interface FieldProps {
  field: ExtensionField;
  path: string[];
  draft: JsonObject;
  typed: Typed;
  errors: Record<string, string>;
  problems: Record<string, string>;
  onEdit: (path: string[], value: Json | undefined) => void;
  onType: (path: string[], text: string, integer: boolean) => void;
  /** Saves one field at once (a machine's switch). */
  onSaveNow: (path: string[], value: Json | undefined) => void;
  /** The extension operates computers: machine rows say how Cua Driver is there. */
  computers: boolean;
  /** The plugin's program on computers: the field that picks them, and how it is on each (their rows say). */
  nodes?: { field: string; states: ExtensionNodeState[] };
  /** The hub's launchers, for a field of format launcher. */
  launchers: FormLaunchers;
  /** Live entry-secret views; no values. */
  secrets?: ExtensionSecret[];
  onSecret?: (secret: ExtensionSecret) => void;
}

interface FormLaunchers {
  list: PickerLauncher[] | null;
  loading: boolean;
}

/** One field of the form, by its type; its title above (or beside a switch), its description and error below. */
export function FieldRow(props: FieldProps) {
  const { field: f, path, draft, errors, problems, onEdit } = props;
  const key = fieldPath(path);
  const err = errors[key] ?? problems[key];
  const title = fieldTitle(f);
  const id = `extension-field-${key}`;
  const below = (
    <>
      {f.description && <p className="mt-1 text-[11.5px] leading-snug text-ink-3">{f.description}</p>}
      {err && (
        <p role="alert" className="mt-1 text-[11.5px] text-red">
          {err}
        </p>
      )}
    </>
  );

  if (f.type === "boolean") return <BooleanField field={f} path={path} draft={draft} onEdit={onEdit} title={title} below={below} />;

  return (
    <div className="px-4 py-2.5" data-field={key}>
      <label htmlFor={id} className="mb-1.5 block text-[12px] font-medium text-ink-2">
        {title}
      </label>
      <Control {...props} id={id} invalid={!!err} />
      {below}
    </div>
  );
}

/** A boolean's switch, beside its title; with x-confirm, turning it on asks the field's sentence first (turning off is not asked). */
function BooleanField({ field: f, path, draft, onEdit, title, below }: Pick<FieldProps, "field" | "path" | "draft" | "onEdit"> & { title: string; below: React.ReactNode }) {
  const [asking, setAsking] = useState(false);
  const v = valueAt(draft, path);
  const on = typeof v === "boolean" ? v : f.default === true;
  return (
    <div className="px-4 py-2.5" data-field={path.join(".")}>
      <div className="flex items-center gap-3">
        <span className="min-w-0 flex-1 text-[13px] text-ink">{title}</span>
        <Switch on={on} onChange={(x) => (asksFirst(f, x) ? setAsking(true) : onEdit(path, x))} label={fieldLabel(f)} />
      </div>
      {below}
      <TurnOnDialog name={asking ? fieldLabel(f) : null} sentence={f.confirm} onCancel={() => setAsking(false)} onConfirm={() => { onEdit(path, true); setAsking(false); }} />
    </div>
  );
}

/** x-confirm's dialog before something named is turned on: the field's sentence, Cancel and Turn On. Closed while name is null. */
function TurnOnDialog({ name, sentence, onCancel, onConfirm }: { name: string | null; sentence?: string; onCancel: () => void; onConfirm: () => void }) {
  return (
    <Dialog
      open={name !== null}
      onClose={onCancel}
      title={name !== null ? t("settings-extensions.turn_on_title", { name }) : undefined}
      footer={
        <>
          <Button tone="quiet" onClick={onCancel}>{t("common.cancel")}</Button>
          <Button tone="primary" onClick={onConfirm}>{t("settings-extensions.turn_on")}</Button>
        </>
      }
    >
      <p className="text-[13px] leading-relaxed text-ink-2">{sentence}</p>
    </Dialog>
  );
}

function Control({ field: f, path, draft, typed, errors, problems, onEdit, onType, onSaveNow, computers, nodes, launchers, secrets, onSecret, id, invalid }: FieldProps & { id: string; invalid: boolean }) {
  const ring = invalid ? "shadow-[inset_0_0_0_1px_var(--red)]" : "shadow-inset-field";
  const v = valueAt(draft, path);

  if (f.type === "string" && f.name === "triage_rules") return <TriageRuleField id={id} value={typeof v === "string" ? v : ""} placeholder={placeholder(f)} maxLength={f.max_length} invalid={invalid} onChange={(text) => onEdit(path, text || undefined)} />;

  if (isEntryList(f)) {
    return <EntryListControl field={f} path={path} draft={draft} typed={typed} errors={errors} problems={problems} onEdit={onEdit} onType={onType} onSaveNow={onSaveNow} computers={computers} nodes={nodes} launchers={launchers} secrets={secrets} onSecret={onSecret} id={id} ring={ring} />;
  }

  if (f.type === "array" && f.items?.format === "machine") {
    return <MachineSwitches field={f} path={path} draft={draft} onSaveNow={onSaveNow} computers={computers} nodes={nodes?.field === f.name ? nodes.states : undefined} id={id} />;
  }
  if (f.type === "array") return <ListControl field={f} path={path} draft={draft} onEdit={onEdit} id={id} ring={ring} />;
  if (f.type === "string" && (f.format === "machine" || f.format === "launcher") && !f.enum?.length) {
    return <PickerControl field={f} path={path} draft={draft} onEdit={onEdit} launchers={launchers} id={id} ring={ring} />;
  }

  if (f.enum?.length) {
    if (f.enum.length > SEARCHABLE_SELECT_THRESHOLD) {
      return (
        <SearchableSelect
          id={id}
          title={fieldLabel(f)}
          value={v}
          options={f.enum.map((c) => ({
            value: c.value,
            label: choiceLabel(c),
            rawValue: c.value === null || c.value === undefined ? "" : typeof c.value === "string" ? c.value : typeof c.value === "object" ? JSON.stringify(c.value) : String(c.value),
          }))}
          placeholder={placeholder(f)}
          invalid={invalid}
          equals={same}
          onChange={(next) => onEdit(path, next)}
          className="max-w-[320px]"
        />
      );
    }
    const at = f.enum.findIndex((c) => v !== undefined && same(c.value, v));
    return (
      <select id={id} value={at < 0 ? "" : String(at)} onChange={(e) => onEdit(path, e.target.value === "" ? undefined : f.enum![Number(e.target.value)].value)} className={cx(inputClass, ring, "max-w-[320px]")}>
        <option value="">{placeholder(f)}</option>
        {f.enum.map((c, i) => (
          <option key={i} value={String(i)}>
            {choiceLabel(c)}
          </option>
        ))}
      </select>
    );
  }

  if (f.type === "integer" || f.type === "number") {
    const key = fieldPath(path);
    const text = typed[key]?.text ?? (typeof v === "number" ? String(v) : "");
    const range = [f.minimum !== undefined ? t("settings-extensions.min", { value: f.minimum }) : "", f.maximum !== undefined ? t("settings-extensions.max", { value: f.maximum }) : ""].filter(Boolean).join(t("settings-extensions.range_separator"));
    return (
      <div className="flex items-center gap-2">
        <input
          id={id}
          value={text}
          inputMode={f.type === "integer" ? "numeric" : "decimal"}
          onChange={(e) => onType(path, e.target.value, f.type === "integer")}
          placeholder={placeholder(f)}
          spellCheck={false}
          autoComplete="off"
          className={cx(inputClass, ring, "max-w-[200px] font-mono")}
        />
        {range && <span className="text-[11px] whitespace-nowrap text-ink-3">{range}</span>}
      </div>
    );
  }

  return (
    <input
      id={id}
      value={typeof v === "string" ? v : ""}
      onChange={(e) => onEdit(path, e.target.value === "" ? undefined : e.target.value)}
      type={f.format === "email" ? "email" : f.format === "uri" ? "url" : "text"}
      placeholder={placeholder(f)}
      maxLength={f.max_length}
      spellCheck={false}
      autoComplete="off"
      autoCapitalize="off"
      className={cx(inputClass, ring, f.format && "font-mono")}
    />
  );
}

export function hasLauncherField(fields?: ExtensionField[]): boolean {
  return !!fields?.some((f) => f.format === "launcher" || hasLauncherField(f.fields) || hasLauncherField(f.items?.fields));
}

/** The hub's launchers for the form's launcher pickers, read once while the page is open (GET /launchers asks every
 *  machine): null while they load, or when they could not be read. */
export function useFormLaunchers(on: boolean, page: string | undefined): FormLaunchers {
  const [state, setState] = useState<FormLaunchers>({ list: null, loading: false });
  useEffect(() => {
    if (!on) return;
    let live = true;
    setState({ list: null, loading: true });
    loadLaunchers<PickerLauncher>().then(
      (r) => live && setState({ list: r.launchers, loading: false }),
      () => live && setState({ list: null, loading: false }),
    );
    return () => {
      live = false;
    };
  }, [on, page]);
  return state;
}

/** One of the hub's machines (format machine, of the systems x-os names) or launchers (format launcher) by name, "Not set"
 *  first; a value naming none of them still shows. Launchers that are not in yet, or could not be read, are typed. */
function PickerControl({ field: f, path, draft, onEdit, launchers, id, ring }: Pick<FieldProps, "field" | "path" | "draft" | "onEdit" | "launchers"> & { id: string; ring: string }) {
  const machines = useStore((s) => s.machines);
  const v = valueAt(draft, path);
  const choices = pickerChoices(f, v, machines, launchers.list);
  if (!choices) {
    return (
      <div className="flex items-center gap-2">
        <input
          id={id}
          value={typeof v === "string" ? v : ""}
          onChange={(e) => onEdit(path, e.target.value === "" ? undefined : e.target.value)}
          placeholder={placeholder(f)}
          spellCheck={false}
          autoComplete="off"
          autoCapitalize="off"
          className={cx(inputClass, ring, "max-w-[320px] font-mono")}
        />
        {launchers.loading && <span className="text-[11px] whitespace-nowrap text-ink-3">{t("lib-extensions.launchers_loading")}</span>}
      </div>
    );
  }
  return (
    <select id={id} value={typeof v === "string" ? v : ""} onChange={(e) => onEdit(path, e.target.value === "" ? undefined : e.target.value)} className={cx(inputClass, ring, "max-w-[320px]")}>
      <option value="">{placeholder(f)}</option>
      {choices.map((c) => (
        <option key={c.value} value={c.value}>
          {c.label}
        </option>
      ))}
    </select>
  );
}

/** A list of texts (each removable, more added), or of choices (each one pressed in or out). */
/** A list of the hub's machines (format machine): a switch per machine of the systems the field names, by name and how
 *  it is, in effect at once; a value naming no machine still shows, to be turned off. */
function MachineSwitches({ field: f, path, draft, onSaveNow, computers, nodes, id }: Pick<FieldProps, "field" | "path" | "draft" | "onSaveNow" | "computers"> & { nodes?: ExtensionNodeState[]; id: string }) {
  const all = useStore((s) => s.machines);
  const items = listItems(draft, path, f);
  const os = f.items?.os ?? [];
  const machines = all.filter((m) => !os.length || os.includes(m.os ?? ""));
  const unknown = items.filter((x) => !all.some((m) => m.id === x));
  // x-confirm: a machine waiting on it before it is turned on (turning one off is not asked).
  const [asking, setAsking] = useState<{ id: string; name: string } | null>(null);
  const save = (mid: string, on: boolean) => {
    const next = items.filter((x) => x !== mid);
    if (on) next.push(mid);
    onSaveNow(path, next.length ? next : undefined);
  };
  const flip = (mid: string, name: string, on: boolean) => (asksFirst(f, on) ? setAsking({ id: mid, name }) : save(mid, on));
  // The field picking where the plugin's program runs: a machine switched on says how the program is there.
  const status = (m: (typeof machines)[number]) =>
    nodes && items.includes(m.id) ? `${m.online ? t("settings-extensions.online") : t("settings-extensions.offline")} · ${nodeProgramStatus(nodes.find((n) => n.machine_id === m.id))}` : machineStatus(m, computers);
  const rows = [...machines.map((m) => ({ id: m.id, name: m.name, status: status(m) })), ...unknown.map((x) => ({ id: x, name: x, status: t("settings-extensions.machine_not_found") }))];
  if (!rows.length) return <p className="text-[12.5px] text-ink-3">{os.join() === "darwin" ? t("settings-extensions.no_mac") : t("settings-extensions.no_machine")}</p>;
  return (
    <div id={id} role="group" className="flex flex-col divide-y divide-line rounded-control shadow-hairline">
      {rows.map((r) => (
        <div key={r.id} className="flex items-center gap-3 px-3 py-2">
          <div className="min-w-0 flex-1">
            <p className="truncate text-[13px] text-ink">{r.name}</p>
            <p className="truncate text-[11.5px] text-ink-3">{r.status}</p>
          </div>
          <Switch on={items.includes(r.id)} onChange={(on) => flip(r.id, r.name, on)} label={r.name} />
        </div>
      ))}
      <TurnOnDialog name={asking?.name ?? null} sentence={f.confirm} onCancel={() => setAsking(null)} onConfirm={() => { if (asking) save(asking.id, true); setAsking(null); }} />
    </div>
  );
}

function entryDisplayTitle(list: ExtensionField, entry: JsonObject, index: number): string {
  const fields = list.items?.fields ?? [];
  for (const preferred of [true, false]) {
    for (const field of fields) {
      if (preferred && field.name !== "name") continue;
      const value = entry[field.name];
      if (typeof value === "string" && value.trim()) return value.trim();
    }
  }
  return t("settings-extensions.entry_untitled", { count: index + 1 });
}

/** A user-managed list of flat entries. IDs and secrets never become editable text fields. */
function EntryListControl(props: FieldProps & { id: string; ring: string }) {
  const { field: f, path, draft, errors, onEdit, secrets, onSecret, id, ring } = props;
  const entries = entryItems(draft, path);
  const [removing, setRemoving] = useState<{ key: string; title: string } | null>(null);
  const store = (next: JsonObject[]) => onEdit(path, next.length || f.required ? next : undefined);
  const max = f.max_items ?? 32;
  const clearsOnRebind = !!f.items?.fields?.some((field) => field.clears_secret);
  return (
    <div id={id} role="group" aria-label={fieldLabel(f)} data-entry-list={f.name} className={cx("flex flex-col gap-2 rounded-control", ring)}>
      {entries.map((entry, index) => {
        const key = entryKey(entry);
        const savedID = entryID(entry);
        const secret = savedID ? secrets?.find((s) => s.name === savedID && s.list === f.name) : undefined;
        const title = entryDisplayTitle(f, entry, index);
        return (
          <section key={key} data-entry-key={key} className="overflow-hidden rounded-control bg-surface shadow-hairline">
            <div className="flex items-center gap-2 border-b border-line px-3 py-2">
              <div className="min-w-0 flex-1">
                <p className="truncate text-meta font-medium text-ink">{title}</p>
                <p className={cx("mt-0.5 text-submeta", secret && !secret.set && secret.required ? "text-orange" : "text-ink-3")}>
                  {secret ? secretState(secret) : t("settings-extensions.entry_save_before_secret")}
                </p>
              </div>
              <Button tone="quiet" icon="key" disabled={!secret || !onSecret} onClick={() => secret && onSecret?.(secret)}>
                {t("settings-extensions.entry_secret")}
              </Button>
              <IconButton icon="x" label={t("settings-extensions.entry_remove", { entry: title })} disabled={!!f.required && entries.length <= (f.min_items ?? 0)} onClick={() => setRemoving({ key, title })} />
            </div>
            {errors[`${f.name}[${index}]._id`] && <p role="alert" className="px-4 pt-2 text-submeta text-red">{errors[`${f.name}[${index}]._id`]}</p>}
            {(f.items?.fields ?? []).map((field) => (
              <FieldRow key={field.name} {...props} field={field} path={[...path, String(index), field.name]} />
            ))}
          </section>
        );
      })}
      <div className="px-1 pt-1">
        <Button tone="secondary" icon="plus" disabled={entries.length >= max} onClick={() => store([...entries, {}])}>
          {t("settings-extensions.entry_add")}
        </Button>
        <p className="mt-2 text-submeta leading-relaxed text-ink-3">
          {t("settings-extensions.entry_editor_hint")}
          {clearsOnRebind ? ` ${t("settings-extensions.entry_rebind_hint")}` : ""}
        </p>
      </div>
      <Dialog
        open={!!removing}
        title={removing ? t("settings-extensions.entry_remove_title", { entry: removing.title }) : undefined}
        onClose={() => setRemoving(null)}
        footer={<><Button tone="quiet" onClick={() => setRemoving(null)}>{t("common.cancel")}</Button><Button tone="danger" onClick={() => {
          if (removing) store(entries.filter((entry) => entryKey(entry) !== removing.key));
          setRemoving(null);
        }}>{t("settings-extensions.entry_remove_confirm")}</Button></>}
      >
        <p className="text-meta leading-relaxed text-ink-2">{t("settings-extensions.entry_remove_body")}</p>
      </Dialog>
    </div>
  );
}

function ListControl({ field: f, path, draft, onEdit, id, ring }: Pick<FieldProps, "field" | "path" | "draft" | "onEdit"> & { id: string; ring: string }) {
  const [adding, setAdding] = useState("");
  const items = listItems(draft, path, f);
  const store = (list: string[]) => onEdit(path, list.length ? list : undefined);
  const choices = f.items?.enum;

  if (choices?.length) {
    return (
      <div id={id} role="group" className="flex flex-wrap gap-1.5">
        {choices.map((c) => {
          const value = typeof c.value === "string" ? c.value : String(c.value);
          const on = items.includes(value);
          return (
            <button
              key={value}
              type="button"
              aria-pressed={on}
              onClick={() => store(on ? items.filter((x) => x !== value) : [...items, value])}
              className={cx(
                "flex h-7 items-center gap-1.5 whitespace-nowrap rounded-full px-2.5 text-[12px] transition-[background-color,box-shadow,color] duration-150",
                on ? "bg-accent-tint font-medium text-accent-ink shadow-[inset_0_0_0_1px_var(--accent)]" : "text-ink-2 shadow-hairline hover:bg-hover",
              )}
            >
              {on && <Icon name="check" size={12} stroke={2.2} />}
              {choiceLabel(c)}
            </button>
          );
        })}
      </div>
    );
  }

  const add = () => {
    const v = adding.trim();
    if (!v) return;
    store([...items, v]);
    setAdding("");
  };
  return (
    <div className="flex flex-col gap-1.5">
      {items.length > 0 && (
        <ul className="flex flex-wrap gap-1.5">
          {items.map((item, i) => (
            <li key={`${i}-${item}`} className="flex h-7 items-center gap-1 rounded-full bg-inset pr-1 pl-2.5 text-[12px] text-ink shadow-hairline">
              <span className="max-w-[240px] truncate">{item}</span>
              <IconButton icon="x" label={t("settings-extensions.remove_item", { item })} size={20} iconSize={11} onClick={() => store(items.filter((_, j) => j !== i))} />
            </li>
          ))}
        </ul>
      )}
      <div className="flex max-w-[360px] items-center gap-1.5">
        <input
          id={id}
          value={adding}
          onChange={(e) => setAdding(e.target.value)}
          onKeyDown={(e) => {
            if (composing(e.nativeEvent)) return;
            if (e.key === "Enter") {
              e.preventDefault();
              add();
            }
          }}
          placeholder={t("settings-extensions.add_placeholder")}
          spellCheck={false}
          autoComplete="off"
          className={cx(inputClass, ring)}
        />
        <Button tone="secondary" icon="plus" onClick={add} disabled={!adding.trim()}>
          {t("settings-extensions.add")}
        </Button>
      </div>
    </div>
  );
}

/** Sets one secret: typed in hidden, saved to the hub, never shown again; one that is set can be cleared. */
export function SecretDialog({ extension, secret, onClose, mutate }: { extension: string; secret: ExtensionSecret; onClose: () => void; mutate: ExtensionMutation }) {
  // a provider's reference in place of the value (docs/extensions/secret-providers.md), where the hub takes one
  const references = useStore((s) => hubHasExt(s.features, "secret_references"));
  const [byRef, setByRef] = useState(!!secret.reference);
  const [value, setValue] = useState(secret.reference?.reference ?? "");
  // shown while typing, to check what was pasted (a token cut short is a common mistake); a saved one is never shown
  const [shown, setShown] = useState(false);
  const [busy, setBusy] = useState<"" | "save" | "clear">("");
  const [error, setError] = useState("");
  const [confirm, setConfirm] = useState(false);
  const input = useRef<HTMLInputElement>(null);
  const errorId = useId();
  // The field is disabled while the hub answers; a refused value stays typed in it, with the focus back to change it.
  useEffect(() => {
    if (!busy && error) input.current?.focus();
  }, [busy, error]);
  const run = async (kind: "save" | "clear") => {
    const v = value.trim();
    if (kind === "save" && !v) return;
    setBusy(kind);
    setError("");
    try {
      await mutate("secret", (client) => kind === "clear" ? clearExtensionSecret(extension, secret.name, client)
        : byRef ? setExtensionSecretReference(extension, secret.name, v, client) : setExtensionSecret(extension, secret.name, v, client));
      // A saved value leaves the page.
      setValue("");
      toast(t(kind === "clear" ? "settings-extensions.secret_cleared" : byRef ? "settings-extensions.secret_reference_saved" : "settings-extensions.secret_saved", { title: secret.title }), "ok");
      onClose();
    } catch (e) {
      if (!isAbort(e)) setError(errorText(e));
    } finally {
      setBusy("");
    }
  };
  return (
    <Dialog
      open
      onClose={() => !busy && onClose()}
      width={440}
      title={secret.title}
      footer={
        <>
          {secret.set && (
            <span className="mr-auto">
              {confirm ? (
                <Button tone="danger" busy={busy === "clear"} disabled={!!busy} onClick={() => void run("clear")}>
                  {t("settings-extensions.confirm_clear")}
                </Button>
              ) : (
                <Button tone="quiet" icon="trash" disabled={!!busy} onClick={() => setConfirm(true)} className="text-red enabled:hover:text-red">
                  {t("settings-extensions.clear")}
                </Button>
              )}
            </span>
          )}
          <Button tone="quiet" onClick={onClose} disabled={!!busy}>
            {t("common.cancel")}
          </Button>
          <Button tone="primary" busy={busy === "save"} disabled={!value.trim() || !!busy} onClick={() => void run("save")}>
            {t("common.save")}
          </Button>
        </>
      }
    >
      <form
        className="flex flex-col gap-2"
        onSubmit={(e) => {
          e.preventDefault();
          void run("save");
        }}
      >
        <div className="flex items-center gap-2 text-[12px] text-ink-3">
          <Icon name="lock" size={13} className="shrink-0" />
          {secretState(secret)}
        </div>
        {references && (
          <div className="flex items-center justify-between gap-2 text-[13px] text-ink-2">
            <span>{t("settings-extensions.use_reference")}</span>
            <Switch
              label={t("settings-extensions.use_reference")}
              on={byRef}
              disabled={!!busy}
              onChange={(on) => {
                setByRef(on);
                setValue(on ? (secret.reference?.reference ?? "") : "");
                setError("");
              }}
            />
          </div>
        )}
        <div className="flex items-center gap-1.5">
          <input
            ref={input}
            type={byRef || shown ? "text" : "password"}
            value={value}
            onChange={(e) => (setValue(e.target.value), setError(""))}
            autoFocus
            autoComplete={byRef ? "off" : "new-password"}
            spellCheck={false}
            placeholder={byRef ? t("settings-extensions.reference_placeholder") : secret.set ? t("settings-extensions.secret_replace_placeholder") : t("settings-extensions.secret_placeholder")}
            aria-label={secret.title}
            aria-invalid={!!error || undefined}
            aria-describedby={error ? errorId : undefined}
            disabled={!!busy}
            className={cx(inputClass, "h-9 min-w-0 flex-1 font-mono shadow-inset-field")}
          />
          {!byRef && (
            <IconButton
              icon={shown ? "eyeOff" : "eye"}
              label={shown ? t("settings-extensions.secret_hide") : t("settings-extensions.secret_show")}
              onClick={() => setShown((x) => !x)}
              disabled={!!busy}
            />
          )}
        </div>
        {error && (
          <p id={errorId} role="alert" className="rounded-[8px] bg-red-tint px-2.5 py-1.5 text-[12px] break-words text-red select-text">
            {t("settings-extensions.not_saved", { error })}
          </p>
        )}
        <p className="text-[11.5px] leading-relaxed text-ink-3">{byRef ? t("settings-extensions.reference_hint") : secret.description || t("settings-extensions.secret_hint")}</p>
        <button type="submit" hidden />
      </form>
    </Dialog>
  );
}

/**
 * A secret provider's page (docs/extensions/secret-providers.md): the settings that hold its references, each the
 * user's standing approval, and the Always rules of hand-offs to Agents, each removable (the next hand-off asks again).
 */
export function SecretProviderGroups({ extension, users, rules, editable, mutate }: {
  extension: string;
  users?: SecretUser[];
  rules?: HandoffRule[];
  editable: boolean;
  mutate: ExtensionMutation;
}) {
  const machines = useStore((s) => s.machines);
  const [removing, setRemoving] = useState<HandoffRule | null>(null);
  const [busy, setBusy] = useState(false);
  const machineName = (id: string) => machines.find((m) => m.id === id)?.name || id;
  const remove = async (rule: HandoffRule) => {
    setBusy(true);
    try {
      await mutate("secret", (client) => removeHandoffRule(extension, rule.id, client));
      toast(t("settings-extensions.rule_removed"), "ok");
      setRemoving(null);
    } catch (e) {
      if (!isAbort(e)) toast(errorText(e), "error");
    } finally {
      setBusy(false);
    }
  };
  const userLabel = (u: SecretUser) =>
    u.kind === "launcher"
      ? u.machine
        ? t("settings-extensions.user_launcher_machine", { name: u.launcher_name || u.launcher || "", machine: machineName(u.machine) })
        : t("settings-extensions.user_launcher", { name: u.launcher_name || u.launcher || "" })
      : `${u.extension_name || u.extension || ""} › ${u.secret_title || u.secret || ""}${u.entry_title ? ` (${u.entry_title})` : ""}`;
  const usersRows = users?.map((u, i) => (
    <Row key={`${u.kind}/${u.extension ?? u.launcher}/${u.secret ?? u.machine ?? ""}/${i}`} label={userLabel(u)} hint={u.entry_title ? `${u.entry_title} · ${u.reference}` : u.reference} wrapHint={!!u.entry_title} />
  ));
  const rulesRows = rules?.map((r) => (
    <Row key={r.id} label={t("settings-extensions.rule_label", { launcher: r.launcher, machine: machineName(r.machine) })} hint={r.reference}>
      {editable && (
        <Button tone="quiet" disabled={busy} onClick={() => setRemoving(r)}>
          {t("settings-extensions.rule_remove")}
        </Button>
      )}
    </Row>
  ));
  const dialog = removing && (
    <Dialog
      open
      title={t("settings-extensions.rule_remove_title")}
      onClose={() => !busy && setRemoving(null)}
      footer={
        <>
          <Button tone="quiet" disabled={busy} onClick={() => setRemoving(null)}>
            {t("common.cancel")}
          </Button>
          <Button tone="danger" busy={busy} onClick={() => void remove(removing)}>
            {t("settings-extensions.rule_remove")}
          </Button>
        </>
      }
    >
      <p className="text-ink-2">{t("settings-extensions.rule_remove_body", { launcher: removing.launcher, machine: machineName(removing.machine) })}</p>
    </Dialog>
  );
  return (
    <div className="divide-y divide-line">
      {!!users?.length && (
        <div data-secret-users className="divide-y divide-line">
          {usersRows}
          <SettingsHint>{t("settings-extensions.users_footer")}</SettingsHint>
        </div>
      )}
      {!!rules?.length && (
        <div data-handoff-rules className="divide-y divide-line">
          {rulesRows}
          <SettingsHint>{t("settings-extensions.rules_footer")}</SettingsHint>
        </div>
      )}
      {dialog}
    </div>
  );
}
