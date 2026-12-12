import { Component, useState, type RefObject } from "react";
import type { UIItem, UIView } from "../../lib/extension-ui";
import type { ControlBarComponent } from "../../lib/extension-wire";
import { applySetAction, type DataModelMap } from "../../lib/view-expr";

function compatibleOverrides(view: UIView, edits: DataModelMap) {
  const model = view.model ?? {};
  const kept = Object.fromEntries(Object.entries(edits).filter(([key, value]) =>
    Object.hasOwn(model, key) && typeof model[key] === typeof value && Array.isArray(model[key]) === Array.isArray(value)));
  for (const section of view.sections) for (const item of section.items) {
    if (item.type !== "control_bar") continue;
    const { bind, options, min, max } = item as ControlBarComponent;
    const value = kept[bind];
    if (Array.isArray(options) && !options.some((option) => option.value === value)
      || typeof value === "number" && (min !== undefined && value < min || max !== undefined && value > max)) delete kept[bind];
  }
  return kept;
}

export function useExtensionModel(view: UIView | null) {
  const [local, setLocal] = useState<{ view: UIView; edits: DataModelMap }>();
  let edits = local?.edits;
  if (local && local.view !== view) {
    edits = view?.model ? compatibleOverrides(view, local.edits) : undefined;
    setLocal(view && edits ? { view, edits } : undefined);
  }
  const model = edits ? { ...view?.model, ...edits } : view?.model;
  const apply = (changes: DataModelMap) => {
    if (!view || !model) return false;
    const next = applySetAction(model, changes);
    if (!next.ok) return false;
    const changed = Object.fromEntries(Object.keys(changes).map((key) => [key, next.model[key]]));
    setLocal((previous) => ({ view, edits: { ...previous?.edits, ...changed } }));
    return true;
  };
  const change = (key: string, value: string | number | boolean) => {
    if (model && Object.hasOwn(model, key)) apply({ [key]: value });
  };
  return { model, change, apply };
}

export const composerKey = (item: UIItem) => JSON.stringify(["composer", item.key, item.name]);

export function refreshedEdits(before: UIView | null, view: UIView, old: Record<string, string>) {
  const values: Record<string, string> = {};
  if (!before) return values;
  const fields = new Map(before.sections.flatMap((section) => section.items).filter((item) => item.name).map((item) => [item.name, item]));
  for (const section of view.sections) for (const item of section.items) {
    if (item.type === "composer") {
      const key = composerKey(item);
      if (Object.hasOwn(old, key)) values[key] = old[key];
    } else if ((item.type === "field" || item.type === "segmented") && item.name && Object.hasOwn(old, item.name)) {
      const prior = fields.get(item.name);
      if (prior?.type === item.type && prior.kind === item.kind && prior.key === item.key) {
        values[item.name] = old[item.name];
      }
    }
  }
  if (view.tabs && before.tabs?.name === view.tabs.name) {
    const tab = old[view.tabs.name] ?? before.tabs.value;
    if (view.tabs.items.some((item) => item.value === tab)) values[view.tabs.name] = tab;
  }
  if (view.filter && before.filter?.name === view.filter.name) {
    const filter = old[view.filter.name] ?? before.filter.value ?? before.filter.choices[0]?.value;
    if (view.filter.choices.some((item) => item.value === filter)) values[view.filter.name] = filter;
  }
  return values;
}

type AnchorProps = { root: RefObject<HTMLElement | null>; view: UIView | null };
type Anchor = { scroller: HTMLElement; key: string; top: number };

export class RefreshAnchor extends Component<AnchorProps, unknown, Anchor | null> {
  getSnapshotBeforeUpdate(previous: AnchorProps): Anchor | null {
    const root = this.props.root.current;
    if (!root || !previous.view || !this.props.view || previous.view === this.props.view) return null;
    let scroller: HTMLElement | null = root;
    while (scroller && !scroller.scrollTop) scroller = scroller.parentElement;
    if (!scroller) return null;
    const bounds = scroller.getBoundingClientRect();
    for (const node of root.querySelectorAll<HTMLElement>("[data-extension-anchor]")) {
      const rect = node.getBoundingClientRect();
      if (rect.bottom > bounds.top && rect.top < bounds.bottom) return { scroller, key: node.dataset.extensionAnchor!, top: rect.top };
    }
    return null;
  }

  componentDidUpdate(_previous: AnchorProps, _state: unknown, anchor: Anchor | null) {
    if (!anchor) return;
    const nodes = this.props.root.current?.querySelectorAll<HTMLElement>("[data-extension-anchor]");
    const node = nodes && [...nodes].find((item) => item.dataset.extensionAnchor === anchor.key);
    if (node) anchor.scroller.scrollTop += node.getBoundingClientRect().top - anchor.top;
  }

  render() { return null; }
}
