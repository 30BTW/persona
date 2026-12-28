// Extension sections on the Meetings page (placement `meetings_section`, docs/extensions/extensions.md "UI slots"):
// renders live declarative views contributed by installed extensions (such as ongoing meetings and calls). Empty views
// and unsupported answers stay visually hidden without unmounting ExtensionUI so `ui.invalidate` and `refresh_after`
// bring new ongoing meetings onto the page automatically and hide them again once they end.
import { Suspense, useCallback, useEffect, useRef, useState, useSyncExternalStore } from "react";
import { t } from "../../../i18n";
import { credentialOwner, onCredentialChange, subscribeCredentialOwner } from "../../../lib/api";
import { useExtensionSlot } from "../../../lib/extension-slots";
import type { UIView } from "../../../lib/extension-ui";
import type { UIPlace } from "../../../lib/extension-ui-slots";
import { evalBindableBoolean } from "../../../lib/view-expr";
import { cx } from "../../../ui/atoms";
import { Icon } from "../../../ui/icons";
import { ExtensionUI, nameBesideTitle } from "../../../views/extensions/ExtensionSlots";

const subscribeAuthOwner = (listener: () => void) =>
  typeof window !== "undefined" && typeof window.addEventListener === "function"
    ? subscribeCredentialOwner(listener)
    : onCredentialChange(listener);

/** True when a rendered declarative view has at least one visible section with visible items or section chrome. */
export function hasVisibleViewContent(view: UIView | null | undefined): boolean {
  if (!view || !Array.isArray(view.sections) || view.sections.length === 0) return false;
  const model = view.model ?? {};
  return view.sections.some((section) => {
    if (!evalBindableBoolean(section.visible, model, true)) return false;
    const hasVisibleItems = (section.items ?? []).some((item) => evalBindableBoolean(item.visible, model, true));
    return hasVisibleItems || Boolean(section.footer || section.link || section.more);
  });
}

export function MeetingsExtensionSections() {
  const owner = useSyncExternalStore(subscribeAuthOwner, credentialOwner, credentialOwner);
  const sections = useExtensionSlot("meetings_section");
  const [visibility, setVisibility] = useState<{ owner: string; byKey: Record<string, boolean> }>(() => ({
    owner,
    byKey: {},
  }));
  const activeOwnerRef = useRef(owner);
  activeOwnerRef.current = owner;

  useEffect(() => {
    setVisibility((prev) => (prev.owner === owner ? prev : { owner, byKey: {} }));
  }, [owner]);

  const setSectionVisible = useCallback((expectedOwner: string, key: string, visible: boolean) => {
    if (activeOwnerRef.current !== expectedOwner || credentialOwner() !== expectedOwner) return;
    setVisibility((prev) => {
      const base = prev.owner === expectedOwner ? prev.byKey : {};
      if (prev.owner === expectedOwner && base[key] === visible) return prev;
      return { owner: expectedOwner, byKey: { ...base, [key]: visible } };
    });
  }, []);

  if (!sections.length) return null;
  const visibleByKey = visibility.owner === owner ? visibility.byKey : {};
  const anyVisible = sections.some((place) => Boolean(visibleByKey[`${place.extension}/${place.id}`]));

  return (
    <div
      role={anyVisible ? "region" : undefined}
      aria-label={anyVisible ? t("recording.meetings_extension_sections") : undefined}
      aria-hidden={!anyVisible || undefined}
      data-testid="meetings-extension-sections"
      data-visible={anyVisible ? "true" : "false"}
      className={cx("flex flex-col gap-4", !anyVisible && "hidden")}
    >
      {sections.map((place) => {
        const key = `${place.extension}/${place.id}`;
        return (
          <MeetingsSection
            key={`${owner}\u0000${key}`}
            owner={owner}
            place={place}
            sectionKey={key}
            visible={Boolean(visibleByKey[key])}
            onVisibilityChange={setSectionVisible}
          />
        );
      })}
    </div>
  );
}

function MeetingsSection({
  owner,
  place,
  sectionKey,
  visible,
  onVisibilityChange,
}: {
  owner: string;
  place: UIPlace;
  sectionKey: string;
  visible: boolean;
  onVisibilityChange: (expectedOwner: string, key: string, visible: boolean) => void;
}) {
  const [gone, setGone] = useState(false);
  const [drawnTitle, setDrawnTitle] = useState<string>();
  const mountedRef = useRef(true);

  useEffect(() => {
    mountedRef.current = true;
    return () => {
      mountedRef.current = false;
    };
  }, []);

  const handleView = useCallback(
    (view: UIView) => {
      if (!mountedRef.current || credentialOwner() !== owner) return;
      setDrawnTitle(view.title?.trim() || undefined);
      onVisibilityChange(owner, sectionKey, hasVisibleViewContent(view));
    },
    [onVisibilityChange, owner, sectionKey],
  );
  const handleHidden = useCallback(() => {
    if (!mountedRef.current || credentialOwner() !== owner) return;
    onVisibilityChange(owner, sectionKey, false);
  }, [onVisibilityChange, owner, sectionKey]);
  const handleMissing = useCallback(() => {
    if (!mountedRef.current || credentialOwner() !== owner) return;
    onVisibilityChange(owner, sectionKey, false);
    setGone(true);
  }, [onVisibilityChange, owner, sectionKey]);

  if (gone) return null;

  const heading = drawnTitle || place.title;
  const name = nameBesideTitle(place.extension_name, heading);

  return (
    <section
      data-extension-section={sectionKey}
      data-visible={visible ? "true" : "false"}
      aria-hidden={!visible || undefined}
      className={cx("flex flex-col gap-1.5", !visible && "hidden")}
    >
      {visible && (
        <div className="flex min-w-0 items-center gap-2 px-1">
          <h2 className="min-w-0 flex-1 truncate text-label font-semibold text-ink-3">{heading}</h2>
          {name && (
            <span data-extension-name className="flex min-w-0 max-w-[45%] shrink-0 items-center gap-1 text-submeta text-ink-3">
              <Icon name="extension" size={11} className="shrink-0" />
              <span className="truncate">{name}</span>
            </span>
          )}
        </div>
      )}
      <Suspense fallback={null}>
        <ExtensionUI
          extension={place.extension}
          ui={place.id}
          bare
          history={false}
          title={place.title}
          pages="open"
          onView={handleView}
          onUnsupported={handleHidden}
          onFailed={handleHidden}
          onMissing={handleMissing}
        />
      </Suspense>
    </section>
  );
}
