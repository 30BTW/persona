import { createContext } from "react";
import type { Components } from "react-markdown";
import type { PluggableList } from "unified";

export const MarkdownFileLinks = createContext<((ref: string) => void) | null>(null);

/** Bilingual text and render options for the Markdown whose text matches `source`. */
export const MarkdownOverride = createContext<{ source: string; text: string; rehype: PluggableList; components: Components; key: string } | null>(null);
