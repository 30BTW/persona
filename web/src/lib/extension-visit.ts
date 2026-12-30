import { createContext } from "react";
import { ApiError, isEdgeAuthError, isNetworkFailure } from "./api";

export function accessLost(error: unknown) {
  return isNetworkFailure(error) || isEdgeAuthError(error) ||
    (error instanceof ApiError && [401, 403, 404].includes(error.status));
}

export const ExtensionVisit = createContext<{
  installation: number;
  sensitive: boolean;
  revoke: () => void;
} | undefined>(undefined);
