import { useEffect, useMemo, useRef, useState } from "react";
import { t } from "../../../i18n";
import { errorText } from "../../../lib/api";
import { imagePayload, pickAttachment, releaseAttachments, type LocalAttachment } from "../../../lib/attachments";
import { uuid } from "../../../lib/format";
import { navigate } from "../../../lib/router";
import { putTodo, refreshTodos, useStore } from "../../../lib/store";
import {
  cleanRepositoryDraft,
  createTodoWithRepositories,
  repositoryDuplicateLink,
  validRepositoryDraft,
  type CreateRepositoryBindings,
  type RepositoryCatalog,
} from "../../../lib/task-repositories";
import { dayKey, parseDayKey } from "../../../lib/todo-calendar";
import type { ReorganizeDirectionOption } from "../../../lib/todo-reorganize";
import { createTodo } from "../../../lib/todos";
import { Button, Dialog, Spinner, toast } from "../../../ui/atoms";
import { ViewableAttachmentTray } from "../../../ui/ViewableAttachmentTray";
import { NewTodoRepositoryBindings, useRepositoryRequestContext } from "../../../ui/TaskRepositoryBindingsEditor";
import type { CalendarSlot } from "../../../views/TodoCalendar";

import { localParts } from "../date-fields";
import { TODO_IMAGE_LIMIT } from "../image-limits";
import { submitOnModEnter } from "./submit-on-mod-enter";

/** A picture picked for a new to-do and still being made ready to go with it (NewTodoDialog). */
type PreparingImage = { id: string; name: string; file: File };

export function NewTodoDialog({
  open,
  manager,
  owner,
  slot,
  todosV2,
  directions = [],
  onClose,
  onCreated,
}: {
  open: boolean;
  manager: string;
  owner: string;
  /** Made on the calendar (#2029): due there, a moment or a whole day; the calendar stays in front once it is saved. */
  slot?: CalendarSlot;
  todosV2?: boolean;
  directions?: readonly ReorganizeDirectionOption[];
  onClose: () => void;
  onCreated: (id: string) => void;
}) {
  const repositoryContext = useRepositoryRequestContext(manager, owner);
  const [repositoryBindings, setRepositoryBindings] = useState<CreateRepositoryBindings>();
  const [repositoryCatalog, setRepositoryCatalog] = useState<RepositoryCatalog>();
  const creating = useRef(false);
  const [title, setTitle] = useState("");
  const [notes, setNotes] = useState("");
  const [v2ItemType, setV2ItemType] = useState<"" | "personal" | "task">("");
  const [v2DirectionId, setV2DirectionId] = useState("");
  const [v2Priority, setV2Priority] = useState("");
  const [busy, setBusy] = useState(false);
  const [failure, setFailure] = useState("");
  const [attachments, setAttachments] = useState<LocalAttachment[]>([]);
  const imagesSupported = useStore((s) => s.features.includes("todo_images"));
  const keptAttachments = useRef<LocalAttachment[]>([]);
  // pictures picked and still being made ready (lib/todo-image.ts, #13797), in the order picked; the tray shows them by
  // name until they are
  const [preparing, setPreparing] = useState<PreparingImage[]>([]);
  const queued = useRef<PreparingImage[]>([]);
  const pumping = useRef(false);
  const operationId = useRef(uuid());
  const operationKey = useRef("");
  const imageInput = useRef<HTMLInputElement>(null);
  const [dueDay, setDueDay] = useState("");
  const [dueTime, setDueTime] = useState("");
  const [allDay, setAllDay] = useState(true);
  const repositoryIdentities = useMemo(() => new Map((repositoryCatalog?.repositories ?? []).map((entry) => [entry.id, entry] as const)), [repositoryCatalog]);
  const cleanBindings = repositoryBindings ? cleanRepositoryDraft(repositoryBindings.repositories) : [];
  const duplicateLinks = repositoryBindings ? repositoryDuplicateLink(cleanBindings, repositoryIdentities) : false;
  const bindingsValid = !repositoryBindings || validRepositoryDraft(cleanBindings, repositoryIdentities);

  useEffect(() => () => {
    queued.current = [];
    releaseAttachments(keptAttachments.current);
  }, []);
  useEffect(() => {
    if (!open) return;
    operationId.current = uuid();
    operationKey.current = "";
    setFailure("");
    queued.current = [];
    setPreparing([]);
    releaseAttachments(keptAttachments.current);
    keptAttachments.current = [];
    setAttachments([]);
  }, [open]);

  useEffect(() => {
    if (open) {
      setTitle("");
      setNotes("");
      setV2ItemType("");
      setV2DirectionId("");
      setV2Priority("");
      if (slot) {
        setDueDay(dayKey(slot.at ?? slot.day));
        setDueTime(slot.at !== undefined ? localParts(slot.at).time : "09:00");
        setAllDay(slot.at === undefined);
      } else {
        setDueDay("");
        setDueTime("");
        setAllDay(true);
      }
    }
  }, [open, slot]);

  const discardImages = () => {
    queued.current = [];
    setPreparing([]);
    releaseAttachments(keptAttachments.current);
    keptAttachments.current = [];
    setAttachments([]);
  };
  const cancel = () => {
    if (creating.current) return;
    discardImages();
    onClose();
  };
  const addImages = (files: FileList | File[]) => {
    if (creating.current) return;
    const picked: PreparingImage[] = [];
    let problem = "";
    for (const file of Array.from(files)) {
      if (keptAttachments.current.length + queued.current.length + picked.length >= TODO_IMAGE_LIMIT) {
        problem = t("todos.images_limit", { max: TODO_IMAGE_LIMIT });
        break;
      }
      if (file.type !== "image/png" && file.type !== "image/jpeg") {
        problem = t("todos.image_type", { name: file.name });
        continue;
      }
      picked.push({ id: uuid(), name: file.name || "image.png", file });
    }
    setFailure(problem);
    if (!picked.length) return;
    queued.current = [...queued.current, ...picked];
    setPreparing(queued.current);
    void prepareQueued();
  };
  /** Makes the queued pictures ready one at a time (a large one is decoded whole, so never several at once). One removed
   *  meanwhile, or picked before the dialog closed, is dropped when it is done; one that cannot be made ready says so
   *  under the others, which stay, as does the draft. */
  const prepareQueued = async () => {
    if (pumping.current) return;
    pumping.current = true;
    try {
      for (let next = queued.current[0]; next; next = queued.current[0]) {
        let done: { file: File } | { error: string };
        try {
          const { prepareTodoImage } = await import("../../../lib/todo-image");
          done = await prepareTodoImage(next.file);
        } catch (error) {
          done = { error: errorText(error) };
        }
        if (queued.current[0] !== next) continue;
        queued.current = queued.current.slice(1);
        setPreparing(queued.current);
        if ("error" in done) {
          const error = done.error;
          setFailure((shown) => (shown ? `${shown}\n${error}` : error));
          continue;
        }
        keptAttachments.current = [...keptAttachments.current, pickAttachment(done.file)];
        setAttachments(keptAttachments.current);
      }
    } finally {
      pumping.current = false;
    }
  };
  const removeImage = (id: string) => {
    if (creating.current) return;
    queued.current = queued.current.filter((image) => image.id !== id);
    setPreparing(queued.current);
    releaseAttachments(keptAttachments.current.filter((image) => image.id === id));
    const next = keptAttachments.current.filter((image) => image.id !== id);
    keptAttachments.current = next;
    setAttachments(next);
    setFailure("");
  };

  /** What the due input says: due on the day, or at the calendar slot's time. */
  const due = (): { due_at?: string; due_date?: string } | undefined => {
    if (!parseDayKey(dueDay)) return undefined;
    if (!slot) return todosV2 ? { due_date: dueDay } : undefined;
    if (allDay || !/^\d{2}:\d{2}$/.test(dueTime)) return { due_date: dueDay };
    const [h, m] = dueTime.split(":").map(Number);
    const at = new Date(parseDayKey(dueDay)!);
    at.setHours(h, m, 0, 0);
    return { due_at: at.toISOString() };
  };

  const v2Plan = () => {
    if (!todosV2) return undefined;
    const plan: { item_type?: "personal" | "task"; direction_id?: string; priority?: string } = {};
    if (v2ItemType) plan.item_type = v2ItemType;
    if (v2DirectionId) plan.direction_id = v2DirectionId;
    if (v2Priority) plan.priority = v2Priority;
    return Object.keys(plan).length > 0 ? plan : undefined;
  };

  const submit = async (e?: React.FormEvent) => {
    e?.preventDefault();
    if (!title.trim() || creating.current || queued.current.length || !bindingsValid || !repositoryContext.isCurrent()) return;
    if (keptAttachments.current.length > 0 && !imagesSupported) {
      setFailure(t("lib-todos.images_unsupported"));
      return;
    }
    const plan = v2Plan();
    const nextOperationKey = JSON.stringify({
      title: title.trim(), notes: notes.trim(), due: due(), plan, repositoryBindings,
      images: keptAttachments.current.map((image) => image.id),
    });
    if (nextOperationKey !== operationKey.current) {
      operationKey.current = nextOperationKey;
      operationId.current = uuid();
    }
    creating.current = true;
    setBusy(true);
    setFailure("");
    try {
      const imagesPayload = keptAttachments.current.length
        ? await Promise.all(keptAttachments.current.map(async (image) => ({
            id: image.id,
            name: image.name,
            ...await imagePayload(image.file),
          })))
        : undefined;
      const creation = imagesPayload || plan
        ? {
            ...(imagesPayload ? { operationId: operationId.current, images: imagesPayload } : {}),
            ...(plan ? { plan } : {}),
          }
        : undefined;
      const duePayload = due();
      const repoDue = plan ? ({ ...(duePayload ?? {}), ...plan } as { due_at?: string; due_date?: string }) : duePayload;
      const todo = repositoryBindings
        ? await createTodoWithRepositories(repositoryContext, title, notes, repoDue, repositoryBindings, repositoryIdentities, creation)
        : await createTodo(title, notes, duePayload, creation);
      if (!repositoryContext.isCurrent()) return;
      putTodo({ ...todo, manager: todo.manager || repositoryContext.manager }, true);
      void refreshTodos().catch(() => {});
      toast(t("todos.created"), "ok");
      discardImages();
      onClose();
      if (slot) return; // the calendar stays, the new one on it
      onCreated(todo.id);
      navigate(`/todos?id=${encodeURIComponent(todo.id)}`);
    } catch (err) {
      if (repositoryContext.isCurrent()) {
        const message = t("todos.create_failed", { error: errorText(err) });
        setFailure(message);
        toast(message, "error");
      }
    } finally {
      creating.current = false;
      setBusy(false);
    }
  };

  return (
    <Dialog open={open} onClose={cancel} title={t("todos.new_todo")}>
      <form onSubmit={submit} onKeyDown={submitOnModEnter} className="flex flex-col gap-3.5">
        <div>
          <label className="mb-1 block text-[12px] font-medium text-ink-2">{t("todos.title_label")}</label>
          <input
            type="text"
            required
            autoFocus
            value={title}
            onChange={(e) => setTitle(e.target.value)}
            placeholder={t("todos.new_title_placeholder")}
            className="w-full rounded-control border border-line bg-canvas px-3 py-1.5 text-[13.5px] text-ink outline-none focus:border-accent"
          />
        </div>

        {todosV2 && (
          <div
            data-testid="todo-new-v2-strip"
            className="flex flex-wrap items-center gap-1.5"
          >
            <select
              aria-label={t("todos.detail_item_type_label")}
              data-testid="todo-new-item-type"
              value={v2ItemType}
              onChange={(e) => setV2ItemType(e.target.value as "" | "personal" | "task")}
              className="h-7.5 rounded-control border border-line bg-inset px-2 text-submeta text-ink outline-none focus:border-accent"
            >
              <option value="">{t("todos.v2_new_type_auto")}</option>
              <option value="personal">{t("todos.item_type_personal")}</option>
              <option value="task">{t("todos.item_type_task")}</option>
            </select>
            {directions.length > 0 && (
              <select
                aria-label={t("todos.detail_change_direction")}
                data-testid="todo-new-direction"
                value={v2DirectionId}
                onChange={(e) => setV2DirectionId(e.target.value)}
                className="h-7.5 max-w-44 rounded-control border border-line bg-inset px-2 text-submeta text-ink outline-none focus:border-accent"
              >
                <option value="">{t("todos.v2_new_direction_none")}</option>
                {directions.map((d) => (
                  <option key={d.id} value={d.id}>{d.label}</option>
                ))}
              </select>
            )}
            {!slot && (
              <input
                type="date"
                aria-label={t("todos.due_label")}
                data-testid="todo-new-due-day"
                value={dueDay}
                onChange={(e) => setDueDay(e.target.value)}
                className="h-7.5 rounded-control border border-line bg-inset px-2 text-submeta text-ink outline-none focus:border-accent"
              />
            )}
            <select
              aria-label={t("todos.priority_label")}
              data-testid="todo-new-priority"
              value={v2Priority}
              onChange={(e) => setV2Priority(e.target.value)}
              className="h-7.5 rounded-control border border-line bg-inset px-2 text-submeta text-ink outline-none focus:border-accent"
            >
              <option value="">{t("todos.priority_normal")}</option>
              <option value="high">{t("todos.priority_option_high")}</option>
              <option value="low">{t("todos.priority_low")}</option>
            </select>
          </div>
        )}

        {slot && (
          <div data-testid="todo-new-due">
            <label className="mb-1 block text-[12px] font-medium text-ink-2">{t("todos.due_label")}</label>
            <div className="flex flex-wrap items-center gap-2">
              <input
                type="date"
                data-testid="todo-new-due-day"
                value={dueDay}
                onChange={(e) => setDueDay(e.target.value)}
                className="rounded-control border border-line bg-canvas px-2.5 py-1.5 text-[13px] text-ink outline-none focus:border-accent"
              />
              {!allDay && (
                <input
                  type="time"
                  data-testid="todo-new-due-time"
                  value={dueTime}
                  onChange={(e) => setDueTime(e.target.value)}
                  className="rounded-control border border-line bg-canvas px-2.5 py-1.5 text-[13px] text-ink outline-none focus:border-accent"
                />
              )}
              <label className="flex cursor-pointer items-center gap-1.5 text-[12.5px] text-ink-2">
                <input type="checkbox" data-testid="todo-new-all-day" checked={allDay} onChange={(e) => setAllDay(e.target.checked)} className="accent-accent" />
                {t("todos.calendar_all_day")}
              </label>
            </div>
          </div>
        )}

        <div>
          <label className="mb-1 block text-[12px] font-medium text-ink-2">{t("todos.notes_optional")}</label>
          <textarea
            rows={3}
            value={notes}
            onChange={(e) => setNotes(e.target.value)}
            placeholder={t("todos.new_notes_placeholder")}
            className="w-full resize-y rounded-control border border-line bg-canvas px-3 py-1.5 text-[13px] text-ink outline-none focus:border-accent"
          />
        </div>

        {imagesSupported && (
        <div>
          <input
            ref={imageInput}
            type="file"
            accept="image/jpeg,image/png"
            multiple
            hidden
            disabled={busy}
            aria-label={t("todos.add_images")}
            onChange={(e) => {
              if (e.currentTarget.files) addImages(e.currentTarget.files);
              e.currentTarget.value = "";
            }}
          />
          <Button tone="quiet" icon="plus" className="touch-hit whitespace-nowrap" disabled={busy || attachments.length + preparing.length >= TODO_IMAGE_LIMIT} onClick={() => imageInput.current?.click()}>
            {t("todos.add_images")}
          </Button>
          <p className="mt-1 text-submeta text-ink-3">{t("todos.images_hint", { max: TODO_IMAGE_LIMIT })}</p>
          {attachments.length + preparing.length > 0 && (
            <div className="mt-2">
              <ViewableAttachmentTray attachments={[...attachments, ...preparing]} onRemove={busy ? undefined : removeImage} />
              {preparing.length > 0 && (
                <p role="status" data-testid="todo-images-preparing" className="mt-1.5 flex items-center gap-1.5 text-submeta text-ink-3">
                  <Spinner />
                  {t("todos.images_preparing", { count: preparing.length })}
                </p>
              )}
            </div>
          )}
        </div>
        )}

        <NewTodoRepositoryBindings context={repositoryContext} value={repositoryBindings} onChange={setRepositoryBindings} pending={busy} onCatalog={setRepositoryCatalog} />
        {!bindingsValid && <p role="alert" className="text-submeta text-red">{t(duplicateLinks ? "task-repositories.duplicate_link" : "task-repositories.draft_invalid")}</p>}
        {failure && <p role="alert" className="whitespace-pre-line text-meta text-red">{failure}</p>}

        <div className="mt-2 flex justify-end gap-2">
          <Button tone="secondary" disabled={busy} onClick={cancel}>
            {t("common.cancel")}
          </Button>
          <Button tone="accent" type="submit" disabled={!title.trim() || busy || preparing.length > 0 || !bindingsValid} busy={busy}>
            {busy && attachments.length > 0 ? t("todos.images_uploading") : t("todos.create")}
          </Button>
        </div>
      </form>
    </Dialog>
  );
}
