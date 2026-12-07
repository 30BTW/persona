import { BASE } from "./base";

const views = ["work", "monitoring", "files", "html", "storage", "diagnostics", "procs", "services", "toolchain", "network", "management", "config"] as const;
export type MachineSubview = typeof views[number];
export interface MachineLocation {
  subview?: MachineSubview;
  path?: string;
  range?: string;
  mode?: "reclaim";
}

/** Shared by web history and persona://open. Only carry query keys owned by the selected view. */
export function machineLocation(parts: string[], search: string): MachineLocation | null {
  const segment = parts[2];
  if ((parts.length === 3 && segment === "cleanup") ||
      (parts.length === 4 && segment === "storage" && parts[3] === "cleanup")) {
    return { subview: "storage", mode: "reclaim" };
  }
  const subview = (segment === "fs" ? "files" : segment) as MachineSubview | undefined;
  if (parts.length > 3 || (subview && !views.includes(subview))) return null;
  const query = new URLSearchParams(search);
  const range = query.get("range");
  const path = query.get("path") || query.get("dir");
  return {
    ...(subview && { subview }),
    ...((subview === "files" || subview === "html") && path && { path }),
    ...((!subview || subview === "monitoring") && range && { range }),
    ...(subview === "storage" && query.get("mode") === "reclaim" && { mode: "reclaim" }),
  };
}

export function machinePath(mid: string, { subview, range, mode, path }: MachineLocation): string {
  const fileQuery = (subview === "files" || subview === "html") && path ? "?path=" + encodeURIComponent(path) : "";
  return `/machines/${encodeURIComponent(mid)}${subview ? "/" + subview : ""}${range ? "?range=" + encodeURIComponent(range) : mode ? "?mode=reclaim" : fileQuery}`;
}

export function isHtmlFilePath(path: string): boolean {
  return /\.html?$/i.test(path);
}

/** The browser destination for a machine's HTML report, including the hub's subpath. */
export function htmlFileViewPath(mid: string, path: string): string {
  return BASE + machinePath(mid, { subview: "html", path });
}
