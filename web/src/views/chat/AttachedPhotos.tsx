// Photos that came with a message as `<attached_images>` paths. A single preview takes its shape from the loaded image.
// The machine's thumbnail falls back to the file itself and a failed load tries again (ChatPicture.tsx); a click opens
// the full image in the viewer, also from the placeholder of a photo that did not come.
import { useState } from "react";
import { fileDownloadURL, fileThumbURL } from "../../lib/api";
import { parseAttachedImageOriginals, dedupeAttachedPhotoPaths } from "../../lib/original-image-notes";
import { getSession } from "../../lib/store";
import type { Item } from "../../lib/types";
import { imageAspectRatio, useIntrinsicImageSize } from "../../ui/use-intrinsic-image-size";
import { ChatPicture } from "./ChatPicture";
import { ImageViewer } from "./LazyImageViewer";
import { PhotoGrid } from "./PhotoGrid";
import { t } from "../../i18n";

const THUMB_SIZE = 512;

export interface AttachedPhotosProps {
  paths: string[];
  /** Optional preserved full-resolution original paths indexed by photo position (viewer prefers these, falling back to `paths[i]`). */
  originals?: Record<number, string>;
  /** Optional raw user items of the bubble: extracts `original[N]:<path>` metadata and deduplicates paths already rendered as inline images. */
  raw?: readonly Item[];
  mid: string;
  sid: string;
  /** An explicit directory skips the default panel's session lookup. */
  cwd?: string;
  /** A panel with its own file resources supplies both resolvers and needs no session lookup. */
  resolveThumbURL?: (path: string, size: number) => string;
  resolveDownloadURL?: (path: string, options: { inline?: boolean }) => string;
}

function fileNameFromPath(path: string): string | undefined {
  const base = path.split(/[\\/]/).pop()?.trim();
  return base || undefined;
}

export function AttachedPhotos({ paths, originals, raw, mid, sid, cwd: controlledCWD, resolveThumbURL, resolveDownloadURL }: AttachedPhotosProps) {
  const [open, setOpen] = useState<number | null>(null);
  const resolvedOriginals = originals ?? (raw ? parseAttachedImageOriginals(raw) : undefined);
  const visiblePaths = raw ? dedupeAttachedPhotoPaths(paths, raw, resolvedOriginals) : paths;
  const single = visiblePaths.length === 1;
  const cwd = controlledCWD ?? (resolveThumbURL && resolveDownloadURL ? undefined : getSession(mid, sid)?.cwd);
  const thumbURL = (path: string) => resolveThumbURL ? resolveThumbURL(path, THUMB_SIZE) : fileThumbURL(mid, path, cwd, THUMB_SIZE);
  const downloadURL = (path: string) => resolveDownloadURL ? resolveDownloadURL(path, { inline: true }) : fileDownloadURL(mid, path, cwd, { inline: true });
  // a lone photo's shape, from whichever of its sources loaded (both are the same picture)
  const { size, imageProps } = useIntrinsicImageSize(single ? thumbURL(visiblePaths[0]) : undefined);
  if (!visiblePaths.length) return null;
  const viewerImages = visiblePaths.map((path, i) => {
    const originalPath = resolvedOriginals?.[i]?.trim();
    const modelSrc = downloadURL(path);
    if (originalPath && originalPath !== path) {
      return {
        id: path,
        src: downloadURL(originalPath),
        fallbackSrc: modelSrc,
        name: fileNameFromPath(originalPath),
        fallbackName: fileNameFromPath(path),
      };
    }
    return { id: path, src: modelSrc };
  });
  return (
    <div className="flex w-full flex-col" data-attached-photos>
      <PhotoGrid
        pictures={visiblePaths.map((path, i) => ({
          key: path,
          title: path,
          label: t("chat-attachedphotos.photo", { n: i + 1 }),
          open: () => setOpen(i),
          ratio: imageAspectRatio(size),
          draw: (
            <ChatPicture
              kind="attached"
              mid={resolveThumbURL && resolveDownloadURL ? undefined : mid}
              sources={[{ url: thumbURL(path), stage: "thumb" }, { url: downloadURL(path), stage: "original" }]}
              imgRef={single ? imageProps.ref : undefined}
              onLoad={single ? imageProps.onLoad : undefined}
              alt=""
              loading="lazy"
              decoding="async"
              className={single ? "size-full object-contain" : "size-full object-cover"}
            />
          ),
        }))}
      />
      {open !== null && (
        <ImageViewer images={viewerImages} start={open} onClose={() => setOpen(null)} />
      )}
    </div>
  );
}
