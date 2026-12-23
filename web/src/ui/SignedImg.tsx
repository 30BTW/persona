// Drop-in <img> that resolves hub `/api/v1/...` URLs to short-lived single-resource signed URLs.
// Non-hub URLs (data:, blob:, https:, static assets) render immediately on the first frame without touching hooks.
// While signing a hub URL, omitting `src` with empty `alt` sends no network request and preserves layout/attributes.
import { forwardRef, useCallback, useRef, type ComponentPropsWithoutRef } from "react";
import { isHubApiURL, useSignedURL } from "../lib/url-sign-reads";

type SignedImgProps = ComponentPropsWithoutRef<"img"> & {
  /** A sign that failed is a failed load: the `<img>` fires its own `error` event, so the caller's onError runs as for a
   *  picture that did not come (#39424). Off by default: an onError that tries again at once would sign in a loop. */
  errorOnSignFailure?: boolean;
};

const SignedHubImg = forwardRef<HTMLImageElement, SignedImgProps & { src: string }>(
  function SignedHubImg({ src, alt, errorOnSignFailure, ...rest }, ref) {
    const own = useRef<HTMLImageElement | null>(null);
    const signed = useSignedURL(src, errorOnSignFailure ? () => own.current?.dispatchEvent(new Event("error")) : undefined);
    const setRef = useCallback((img: HTMLImageElement | null) => {
      own.current = img;
      if (typeof ref === "function") ref(img);
      else if (ref) ref.current = img;
    }, [ref]);
    return <img ref={setRef} src={signed} alt={signed ? alt : ""} {...rest} />;
  },
);

export const SignedImg = forwardRef<HTMLImageElement, SignedImgProps>(function SignedImg(
  { src, errorOnSignFailure, ...rest },
  ref,
) {
  if (!src || !isHubApiURL(src)) return <img ref={ref} src={src} {...rest} />;
  return <SignedHubImg ref={ref} src={src} errorOnSignFailure={errorOnSignFailure} {...rest} />;
});
