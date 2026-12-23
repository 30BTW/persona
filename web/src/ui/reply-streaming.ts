// Apart from the reply's blocks (ReplyBlocks.tsx), which are not on the first screen: file links read it there (PathLinks.tsx).
import { createContext } from "react";

/** The reply around this is still being written: its quotes do not fold yet (they would fold and open as the words came),
 *  and its written links ask nothing yet. Markdown provides it. */
export const ReplyStreaming = createContext(false);
