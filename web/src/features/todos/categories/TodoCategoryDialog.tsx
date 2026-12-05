import { useId, useRef, useState } from "react";
import { t } from "../../../i18n";
import { ApiError, credentialOwner, errorText } from "../../../lib/api";
import { refreshTodos } from "../../../lib/store";
import { Button, cx, Dialog, IconButton, Switch } from "../../../ui/atoms";
import { DisclosureSection } from "../../../ui/DisclosureSection";
import {
  CATEGORY_ORIGINS, CATEGORY_RULE_KINDS, MAX_CATEGORY_RULES, MAX_TODO_CATEGORIES, readTodoCategories, writeTodoCategories,
  type TodoCategoryDraft, type TodoCategoryRule, type TodoCategoryRuleKind, type TodoCategorySettings,
} from "./todo-categories";

type DraftRow = { key: number; category: TodoCategoryDraft };

const CATEGORY_FIELD = "h-8 min-w-0 rounded-control bg-field px-2.5 text-meta text-ink shadow-inset-field outline-none placeholder:text-ink-3 focus:shadow-[inset_0_0_0_1px_var(--accent)] disabled:opacity-60";

function starterCategories(): TodoCategoryDraft[] {
  return ["review", "follow_up", "reading"].map((starter) => ({
    name: t(`todo-categories.starter_${starter}`),
    rules: [t(`todo-categories.starter_${starter}_keyword`),
      ...(starter === "review" ? [t("todo-categories.starter_review_keyword_alt")] : []),
    ].map((value) => ({ kind: "keyword", value })),
  }));
}

export function TodoCategoryDialog({ settings, manager, owner, onClose, onSave }: {
  settings: TodoCategorySettings;
  manager: string | undefined;
  owner: string;
  onClose: () => void;
  onSave: (value: TodoCategorySettings) => void;
}) {
  const key = useRef(settings.categories.length);
  const makeRow = (category: TodoCategoryDraft) => ({ key: ++key.current, category });
  const [rows, setRows] = useState<DraftRow[]>(() => settings.categories.map((category, index) => ({ key: index + 1, category })));
  const [revision, setRevision] = useState(settings.revision);
  const [enabled, setEnabled] = useState(settings.enabled);
  const [useAI, setUseAI] = useState(Boolean(settings.use_ai));
  const [removing, setRemoving] = useState<number>();
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<unknown>();
  const aiHelp = useId();
  const categories = rows.map(({ category }) => category);
  const names = categories.map((category) => category.name.trim().toLowerCase());
  const valid = names.every(Boolean) && new Set(names).size === names.length &&
    categories.every((category) => (category.rules ?? []).every((rule) => rule.value.trim()));
  const currentOwner = () => owner === credentialOwner();
  const replace = (id: number, category: TodoCategoryDraft) => {
    setRows((current) => current.map((row) => row.key === id ? { key: id, category } : row));
  };
  const move = (from: number, to: number) => {
    setRows((current) => {
      const ordered = current.slice();
      [ordered[from], ordered[to]] = [ordered[to], ordered[from]];
      return ordered;
    });
  };
  const save = async () => {
    if (!valid || busy) return;
    setBusy(true);
    setError(undefined);
    try {
      const saved = await writeTodoCategories({ revision, enabled, use_ai: useAI, categories }, manager, currentOwner);
      if (!currentOwner()) return;
      onSave(saved);
      void refreshTodos({ coalesce: true, invalidate: true });
      onClose();
    } catch (cause) {
      setError(cause);
    } finally {
      setBusy(false);
    }
  };
  const reload = async () => {
    setBusy(true);
    try {
      const latest = await readTodoCategories(manager, new AbortController().signal, currentOwner);
      if (!latest || !currentOwner()) return;
      setRevision(latest.revision);
      setRows(latest.categories.map(makeRow));
      setEnabled(latest.enabled);
      setUseAI(Boolean(latest.use_ai));
      setError(undefined);
      onSave(latest);
    } catch (cause) {
      setError(cause);
    } finally {
      setBusy(false);
    }
  };
  const close = () => { if (!busy) onClose(); };

  return (
    <Dialog open onClose={close} title={t("todo-categories.manage")} width={520} footer={(
      <div className="flex justify-end gap-2">
        <Button onClick={close} disabled={busy}>{t("todo-categories.cancel")}</Button>
        <Button tone="accent" onClick={() => void save()} busy={busy} disabled={!valid || removing !== undefined}>
          {t("todo-categories.save")}
        </Button>
      </div>
    )}>
      <div className="flex flex-col gap-4" data-testid="todo-category-settings">
        <div className="flex flex-wrap items-center gap-2">
          <Button icon="plus" onClick={() => setRows([...rows, makeRow({ name: "" })])} disabled={busy || rows.length >= MAX_TODO_CATEGORIES}>
            {t("todo-categories.add")}
          </Button>
          {rows.length === 0 && <Button onClick={() => setRows(starterCategories().map(makeRow))} disabled={busy}>
            {t("todo-categories.starters")}
          </Button>}
        </div>
        {rows.length > 0 && (
          <ul className="flex flex-col gap-2">
            {rows.map(({ key: id, category }, index) => (
              <li className="rounded-card bg-inset p-2.5" key={id}>
                <div className="flex items-center gap-1">
                  <input
                    aria-label={t("todo-categories.name_for", { number: index + 1 })}
                    placeholder={t("todo-categories.name")}
                    className={cx(CATEGORY_FIELD, "flex-1")}
                    value={category.name}
                    maxLength={48}
                    disabled={busy}
                    onChange={(event) => replace(id, { ...category, name: event.target.value })}
                  />
                  <IconButton icon="arrowUp" label={t("todo-categories.move_up", { name: category.name })} disabled={busy || index === 0} onClick={() => move(index, index - 1)} />
                  <IconButton icon="arrowDown" label={t("todo-categories.move_down", { name: category.name })} disabled={busy || index === rows.length - 1} onClick={() => move(index, index + 1)} />
                  <IconButton icon="x" label={t("todo-categories.remove_name", { name: category.name })} disabled={busy} onClick={() => {
                    if (category.id) setRemoving(id);
                    else setRows(rows.filter((row) => row.key !== id));
                  }} />
                </div>
                {removing === id ? (
                  <div className="mt-2 flex flex-col gap-2" role="group" aria-label={t("todo-categories.remove_name", { name: category.name })}>
                    <p className="text-meta text-ink-2">{t("todo-categories.remove_help")}</p>
                    <div className="flex flex-wrap gap-2">
                      <Button size="sm" onClick={() => setRemoving(undefined)}>{t("todo-categories.cancel")}</Button>
                      <Button size="sm" tone="danger" onClick={() => {
                        setRows(rows.filter((row) => row.key !== id));
                        setRemoving(undefined);
                      }}>{t("todo-categories.remove")}</Button>
                    </div>
                  </div>
                ) : <CategoryRules category={category} disabled={busy} onChange={(next) => replace(id, next)} />}
              </li>
            ))}
          </ul>
        )}
        <div className="flex flex-col gap-3 border-t border-line pt-3">
          <div className="flex items-center justify-between gap-3 text-meta text-ink">
            <span>{t("todo-categories.automatic")}</span>
            <Switch label={t("todo-categories.automatic")} on={enabled} onChange={setEnabled} disabled={busy} />
          </div>
          {enabled && (
            <div className="flex items-center justify-between gap-3 text-meta text-ink">
              <div className="min-w-0">
                <div>{t("todo-categories.ai")}</div>
                <p id={aiHelp} className="text-submeta text-ink-3">{t("todo-categories.ai_help")}</p>
              </div>
              <Switch label={t("todo-categories.ai")} on={useAI} onChange={setUseAI} disabled={busy} describedBy={aiHelp} />
            </div>
          )}
        </div>
        {error != null && (
          <div className="flex flex-col items-start gap-1.5">
            <p role="alert" className="text-meta text-red">{errorText(error)}</p>
            {error instanceof ApiError && error.status === 409 && <Button size="sm" onClick={() => void reload()} disabled={busy}>
              {t("todo-categories.reload")}
            </Button>}
          </div>
        )}
      </div>
    </Dialog>
  );
}

function CategoryRules({ category, disabled, onChange }: {
  category: TodoCategoryDraft;
  disabled: boolean;
  onChange: (category: TodoCategoryDraft) => void;
}) {
  const rules = category.rules ?? [];
  const setRule = (index: number, rule: TodoCategoryRule) => onChange({ ...category, rules: rules.map((old, at) => at === index ? rule : old) });
  return (
    <DisclosureSection className="mt-1.5 text-meta text-ink-2" headerClassName="touch-hit flex w-full min-w-0 items-center gap-1.5 rounded-control px-1 py-1.5"
      bodyClassName="flex flex-col gap-2.5 pt-2" header={t("todo-categories.rules")}>
        <label className="flex flex-col gap-1">
          <span>{t("todo-categories.hint")}</span>
          <input className={cx(CATEGORY_FIELD, "w-full")} value={category.hint ?? ""} maxLength={240} disabled={disabled}
            onChange={(event) => onChange({ ...category, hint: event.target.value })} />
        </label>
        <div className="flex items-center justify-between gap-2">
          <span>{t("todo-categories.pause")}</span>
          <Switch label={t("todo-categories.pause")} on={!!category.paused} onChange={(paused) => onChange({ ...category, paused })} disabled={disabled} />
        </div>
        {rules.map((rule, index) => (
          <div key={index} className="flex items-center gap-1.5">
            <select aria-label={t("todo-categories.rule_type", { number: index + 1 })} className={CATEGORY_FIELD} value={rule.kind} disabled={disabled}
              onChange={(event) => {
                const kind = event.target.value as TodoCategoryRuleKind;
                setRule(index, { kind, value: kind === "source" ? "manual" : "" });
              }}>
              {CATEGORY_RULE_KINDS.map((kind) => <option key={kind} value={kind}>{t(`todo-categories.kind_${kind}`)}</option>)}
            </select>
            {rule.kind === "source" ? (
              <select aria-label={t("todo-categories.rule_value", { number: index + 1 })} className={cx(CATEGORY_FIELD, "flex-1")} value={rule.value} disabled={disabled}
                onChange={(event) => setRule(index, { ...rule, value: event.target.value })}>
                {CATEGORY_ORIGINS.map((origin) => <option key={origin} value={origin}>{t(`todo-categories.origin_${origin}`)}</option>)}
              </select>
            ) : (
              <input aria-label={t("todo-categories.rule_value", { number: index + 1 })}
                placeholder={t(`todo-categories.example_${rule.kind}`)} className={cx(CATEGORY_FIELD, "flex-1")} value={rule.value} maxLength={200} disabled={disabled}
                onChange={(event) => setRule(index, { ...rule, value: event.target.value })} />
            )}
            <IconButton icon="x" label={t("todo-categories.remove_rule", { number: index + 1 })} disabled={disabled}
              onClick={() => onChange({ ...category, rules: rules.filter((_, at) => at !== index) })} />
          </div>
        ))}
        <Button className="self-start" size="sm" icon="plus" onClick={() => onChange({ ...category, rules: [...rules, { kind: "keyword", value: "" }] })}
          disabled={disabled || rules.length >= MAX_CATEGORY_RULES}>{t("todo-categories.add_rule")}</Button>
    </DisclosureSection>
  );
}
