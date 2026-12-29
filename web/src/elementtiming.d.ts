import "react";

declare module "react" {
  interface HTMLAttributes<T> {
    /** W3C Element Timing identifier observed by Sentry's elementTimingIntegration. */
    elementtiming?: string;
  }
}
