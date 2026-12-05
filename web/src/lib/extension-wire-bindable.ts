import type { UIAction } from "./extension-ui";
import type { Action, ExprCall } from "./extension-wire";

/** Web draws UI v13. The server strips bindings when fitting a view for it. */
export function literalString<T extends string>(value: T | ExprCall | undefined): T | undefined {
  return typeof value === "string" ? value : undefined;
}

/** Keep the wire action's shape for native callback matching, omitting any bound values. */
export function literalAction({ values, ...action }: Action): UIAction {
  if (values === undefined) return action;
  return {
    ...action,
    values: Object.fromEntries(Object.entries(values).filter((entry): entry is [string, string] =>
      literalString(entry[1]) !== undefined)),
  };
}
