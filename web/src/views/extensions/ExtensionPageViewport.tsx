import { useCallback, useState, type ReactNode } from "react";
import { t } from "../../i18n";
import type { UIPlace, UIPush } from "../../lib/extension-ui";
import { PAGES_UI } from "../../lib/extension-ui-slots";
import { navigate } from "../../lib/router";
import { cx } from "../../ui/atoms";
import { Empty } from "../../ui/Empty";
import { pageRoute } from "./ExtensionSlots";

type Viewport = {
  onWide: (wide: boolean) => void;
  onFullViewport: (active: boolean) => void;
  openPage: (push: UIPush) => boolean;
  missingView: ReactNode;
};

export function ExtensionPageViewport({ page, extension, ui, findPlace, backToMain, children }: {
  page: string;
  extension: string;
  ui: string;
  findPlace: (extension: string, id: string) => UIPlace | undefined;
  backToMain: (label: string) => ReactNode;
  children: (viewport: Viewport) => ReactNode;
}) {
  // Code, review and canvas views can ask for the wider column.
  const [wideAt, setWideAt] = useState<{ page: string; wide: boolean }>();
  const onWide = useCallback((next: boolean) => setWideAt({ page, wide: next }), [page]);
  const wide = wideAt?.page === page && wideAt.wide;
  // An authorized Web bundle can fill the space below the header.
  const [fullViewportAt, setFullViewportAt] = useState<{ page: string; active: boolean }>();
  const onFullViewport = useCallback((active: boolean) => {
    setFullViewportAt((prev) => {
      if (!active && prev && prev.page !== page) return prev;
      return prev?.page === page && prev.active === active ? prev : { page, active };
    });
  }, [page]);
  const fullViewport = fullViewportAt?.page === page && fullViewportAt.active;
  // Custom bundles and links to a dashboard can use the full page route.
  const openPage = useCallback(function followPush(push: UIPush) {
    if (!push.ui || push.ui === ui) return false;
    const bundle = Boolean(findPlace(extension, push.ui)?.web_bundle);
    if (push.presentation === "sheet" && !bundle) return false;
    if (extension === PAGES_UI ? push.state : !bundle) return false;
    navigate(pageRoute(extension, push.ui, push.state));
    return true;
  }, [extension, ui, findPlace]);
  const missingView = (
    <div role="status">
      <Empty
        icon="extension"
        title={t("extensions-extensionslots.page_unavailable")}
        action={backToMain(t("extensions-extensionslots.back_to_main"))}
      />
    </div>
  );
  return (
    <div
      data-extension-page-viewport={fullViewport ? "full" : undefined}
      className={cx("min-h-0 flex-1", fullViewport ? "flex flex-col overflow-hidden" : "overflow-y-auto")}
    >
      <div
        data-extension-page-container
        data-extension-page-layout={fullViewport ? "full-viewport" : wide ? "wide" : "reading"}
        className={cx(
          "flex flex-col",
          fullViewport
            ? "min-h-0 w-full flex-1"
            : cx("mx-auto px-4 py-6 sm:px-8", wide ? "max-w-[1680px]" : "max-w-[880px]"),
        )}
      >
        {children({ onWide, onFullViewport, openPage, missingView })}
      </div>
    </div>
  );
}
