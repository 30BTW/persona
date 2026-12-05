import { fileDownloadURL, fileThumbURL } from "../../lib/api";
import { fileName } from "../../lib/files";
import { ImageViewer } from "./LazyImageViewer";

/** A machine image opened from a chat file card or path link. */
export function FileImagePreview({ mid, cwd, path, name = fileName(path), resolveDownloadURL, onClose, onOpenFile }: {
  mid: string;
  cwd?: string;
  path: string;
  name?: string;
  resolveDownloadURL?: (path: string, options: { inline?: boolean }) => string;
  onClose: () => void;
  onOpenFile: () => void;
}) {
  const inline = { inline: true };
  const src = resolveDownloadURL ? resolveDownloadURL(path, inline) : fileDownloadURL(mid, path, cwd, inline);
  const previewFallback = !resolveDownloadURL && /\.(heic|heif|tiff?)$/i.test(path) ? fileThumbURL(mid, path, cwd, 1024) : undefined;
  return (
    <ImageViewer
      images={[{ id: path, src, name, label: name, previewFallback }]}
      start={0}
      onClose={onClose}
      openInFiles={onOpenFile}
    />
  );
}
