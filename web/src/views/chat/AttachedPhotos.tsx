// Photos that came with a message as `<attached_images>` paths. A single preview takes its shape from the loaded image.
// The machine's thumbnail falls back to the file itself, and a click opens the full image in the viewer.
import { useCallback, useState } from "react";
import { fileDownloadURL, fileThumbURL } from "../../lib/api";
import { getSession } from "../../lib/store";
import { Icon } from "../../ui/icons";
import { ImageViewer } from "./LazyImageViewer";
import { PhotoGrid } from "./PhotoGrid";
import { t } from "../../i18n";

const THUMB_SIZE = 512;

export interface AttachedPhotosProps {
  paths: string[];
  mid: string;
  sid: string;
  /** An explicit directory skips the default panel's session lookup. */
  cwd?: string;
  /** A panel with its own file resources supplies both resolvers and needs no session lookup. */
  resolveThumbURL?: (path: string, size: number) => string;
  resolveDownloadURL?: (path: string, options: { inline?: boolean }) => string;
}

export function AttachedPhotos({ paths, mid, sid, cwd: controlledCWD, resolveThumbURL, resolveDownloadURL }: AttachedPhotosProps) {
  const [open, setOpen] = useState<number | null>(null);
  // per photo: 0 its thumbnail, 1 the file itself (the machine could not draw a thumbnail), 2 neither
  const [failed, setFailed] = useState<Record<string, number>>({});
  const [shape, setShape] = useState<{ src: string; ratio: number }>();
  const readRatio = useCallback((img: HTMLImageElement) => {
    const { naturalWidth, naturalHeight } = img;
    const src = img.getAttribute("src");
    if (!src || !naturalWidth || !naturalHeight) return;
    const ratio = naturalWidth / naturalHeight;
    setShape((last) => last?.src === src && last.ratio === ratio ? last : { src, ratio });
  }, []);
  const readCachedRatio = useCallback((img: HTMLImageElement | null) => {
    if (img?.complete) readRatio(img);
  }, [readRatio]);

  if (!paths.length) return null;
  const single = paths.length === 1;
  const cwd = controlledCWD ?? (resolveThumbURL && resolveDownloadURL ? undefined : getSession(mid, sid)?.cwd);
  const thumbURL = (path: string) => resolveThumbURL ? resolveThumbURL(path, THUMB_SIZE) : fileThumbURL(mid, path, cwd, THUMB_SIZE);
  const downloadURL = (path: string) => resolveDownloadURL ? resolveDownloadURL(path, { inline: true }) : fileDownloadURL(mid, path, cwd, { inline: true });
  return (
    <div className="flex w-full flex-col" data-attached-photos>
      <PhotoGrid
        pictures={paths.map((path, i) => {
          const tries = failed[path] ?? 0;
          const src = tries === 0 ? thumbURL(path) : tries === 1 ? downloadURL(path) : undefined;
          return {
            key: path,
            title: path,
            label: t("chat-attachedphotos.photo", { n: i + 1 }),
            open: () => setOpen(i),
            ratio: shape && shape.src === src ? shape.ratio : undefined,
            draw: src === undefined ? (
              <span className="flex size-full items-center justify-center text-ink-3">
                <Icon name="image" size={18} />
              </span>
            ) : (
              <img
                key={src}
                ref={single ? readCachedRatio : undefined}
                src={src}
                alt=""
                loading="lazy"
                decoding="async"
                onLoad={single ? (event) => readRatio(event.currentTarget) : undefined}
                onError={() => setFailed((f) => ({ ...f, [path]: (f[path] ?? 0) + 1 }))}
                className={single ? "size-full object-contain" : "size-full object-cover"}
              />
            ),
          };
        })}
      />
      {open !== null && (
        <ImageViewer images={paths.map((path) => ({ id: path, src: downloadURL(path) }))} start={open} onClose={() => setOpen(null)} />
      )}
    </div>
  );
}
