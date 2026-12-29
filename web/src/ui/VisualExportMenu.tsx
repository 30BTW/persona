// Context menu for visual cards and SVG diagrams (UI v14 `persona-view` cards, `CardDisplayModal`, `MermaidBlock`, `MermaidViewer`).
// Provides "Copy image" and "Download PNG" at the right-click point without letting the event bubble to `MessageActions`.
import { useCallback, useEffect, useRef, useState } from "react";
import { t } from "../i18n";
import { Menu, type MenuItem } from "./atoms";
import { copyElementAsPng, downloadElementAsPng, shouldDeferImageContextMenu, type CapturePngOptions } from "./visual-export";

export interface VisualExportMenuState {
  point: { x: number; y: number } | null;
  copied: boolean;
  copying: boolean;
  handleCopyImage: () => void;
  handleDownloadPng: () => void;
  onContextMenu: (event: React.MouseEvent<HTMLElement>) => void;
  close: () => void;
}

export function useVisualExport({
  getElement,
  fileStem,
  options,
  enabled = true,
  stopPropagationOnDefer = false,
}: {
  getElement: () => HTMLElement | null;
  fileStem?: string;
  options?: CapturePngOptions;
  enabled?: boolean;
  /** Keep deferred right-clicks (e.g. Shift+right-click or text selection inside a portal) from bubbling to MessageActions. */
  stopPropagationOnDefer?: boolean;
}): VisualExportMenuState {
  const [point, setPoint] = useState<{ x: number; y: number } | null>(null);
  const [copied, setCopied] = useState(false);
  const [copying, setCopying] = useState(false);
  const copiedTimer = useRef<number | null>(null);
  const copyingRef = useRef(false);

  useEffect(() => () => {
    if (copiedTimer.current !== null) window.clearTimeout(copiedTimer.current);
  }, []);

  const handleCopyImage = useCallback(() => {
    if (copyingRef.current) return;
    copyingRef.current = true;
    setCopying(true);
    void copyElementAsPng(getElement(), options).then((res) => {
      if (res.ok) {
        setCopied(true);
        if (copiedTimer.current !== null) window.clearTimeout(copiedTimer.current);
        copiedTimer.current = window.setTimeout(() => setCopied(false), 1500);
      }
    }).finally(() => {
      copyingRef.current = false;
      setCopying(false);
    });
  }, [getElement, options]);

  const handleDownloadPng = useCallback(() => {
    if (copyingRef.current) return;
    copyingRef.current = true;
    setCopying(true);
    void downloadElementAsPng(getElement(), fileStem, options).finally(() => {
      copyingRef.current = false;
      setCopying(false);
    });
  }, [getElement, fileStem, options]);

  const onContextMenu = useCallback((event: React.MouseEvent<HTMLElement>) => {
    if (!enabled) return;
    if (shouldDeferImageContextMenu(event, event.currentTarget)) {
      if (stopPropagationOnDefer) event.stopPropagation();
      return;
    }
    event.preventDefault();
    event.stopPropagation();
    setPoint({ x: event.clientX, y: event.clientY });
  }, [enabled, stopPropagationOnDefer]);

  const close = useCallback(() => setPoint(null), []);

  return { point, copied, copying, handleCopyImage, handleDownloadPng, onContextMenu, close };
}

export function VisualExportMenu({
  point,
  onClose,
  onCopyImage,
  onDownloadPng,
  container,
}: {
  point: { x: number; y: number } | null;
  onClose: () => void;
  onCopyImage: () => void;
  onDownloadPng: () => void;
  container?: Element | null;
}) {
  if (!point) return null;
  const items: MenuItem[] = [
    {
      key: "copy-image",
      label: t("chat-exportimage.copy_image"),
      icon: "image",
      onSelect: onCopyImage,
    },
    {
      key: "download-png",
      label: t("chat-exportimage.download"),
      icon: "download",
      onSelect: onDownloadPng,
    },
  ];
  return <Menu items={items} anchor={null} point={point} onClose={onClose} width={180} container={container} />;
}
