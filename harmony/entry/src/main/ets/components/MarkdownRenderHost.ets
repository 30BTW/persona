import { util } from '@kit.ArkTS';
import { webview } from '@kit.ArkWeb';
import { image } from '@kit.ImageKit';
import {
  extractMathAlphaFromWhiteMatte,
  extractRgbaFromWhiteBlackMatte,
  hasMatteForegroundPixels,
  isAllowedMarkdownRenderUrl,
  RENDER_MAX_WIDTH_VP
} from '../core/MarkdownRenderCache';
import type { MarkdownRenderJobSpec } from '../core/MarkdownRenderCache';
import { markdownRenderQueue } from '../platform/MarkdownRenderQueue';
import type { MarkdownRenderOutput } from '../platform/MarkdownRenderQueue';

class MarkdownRenderBridgeHost {
  private readonly onDoneCallback: (payloadJson: string) => void;
  private readonly onErrorCallback: (payloadJson: string) => void;

  constructor(
    onDoneCallback: (payloadJson: string) => void,
    onErrorCallback: (payloadJson: string) => void
  ) {
    this.onDoneCallback = onDoneCallback;
    this.onErrorCallback = onErrorCallback;
  }

  onDone(payloadJson: string): void {
    this.onDoneCallback(payloadJson);
  }

  onError(payloadJson: string): void {
    this.onErrorCallback(payloadJson);
  }
}

interface ActiveRenderCall {
  readonly id: string;
  readonly resolve: (payload: RenderDonePayload) => void;
  readonly reject: (err: Error) => void;
  readonly timer: number;
}

interface RenderDonePayload {
  readonly x: number;
  readonly y: number;
  readonly width: number;
  readonly height: number;
  readonly svgMarkup?: string;
}

interface SettledMatteSnapshot {
  readonly pm: image.PixelMap;
  readonly buf: ArrayBuffer;
  readonly width: number;
  readonly height: number;
  readonly rowStride: number;
  readonly pixelFormat: image.PixelMapFormat;
  readonly isRgba: boolean;
  readonly isBgra: boolean;
  readonly settled: boolean;
}

function clampInt(val: number, min: number, max: number): number {
  return Math.max(min, Math.min(max, Math.round(val)));
}

/**
 * Offscreen sandboxed ArkWeb host rendering KaTeX math and Mermaid diagrams from bundled
 * `resources/rawfile/render/render.html` with strict URL allowlist and snapshot capture.
 */
@ComponentV2
export struct MarkdownRenderHost {
  @Local private webEpoch: number = 0;

  private controller: webview.WebviewController = new webview.WebviewController();
  private pageReady: boolean = false;
  private disposed: boolean = false;
  private jobSeq: number = 0;
  private activeCall: ActiveRenderCall | undefined = undefined;
  private activeSnapshotAbort: ((reason: string) => void) | undefined = undefined;
  private activeDelayAbort: ((reason: string) => void) | undefined = undefined;
  private readonly hostWidthVp: number = 720;
  private readonly hostHeightVp: number = 480;

  private isEpochCurrent(epoch: number, ctrl: webview.WebviewController): boolean {
    return !this.disposed && this.pageReady && this.webEpoch === epoch && this.controller === ctrl;
  }

  private epochAbortReason(): string {
    return this.disposed ? 'host_disposed' : 'web_process_exited';
  }

  private readonly executor = async (spec: MarkdownRenderJobSpec): Promise<MarkdownRenderOutput> => {
    return this.executeSpec(spec);
  };

  private readonly bridgeProxy: MarkdownRenderBridgeHost = new MarkdownRenderBridgeHost(
    (rawJson: string): void => this.handleBridgeDone(rawJson),
    (rawJson: string): void => this.handleBridgeError(rawJson)
  );

  aboutToAppear(): void {
    this.disposed = false;
    try {
      webview.WebviewController.enableWholeWebPageDrawing();
    } catch (_) {}
    markdownRenderQueue.ensureHostDir(this.getUIContext().getHostContext());
  }

  aboutToDisappear(): void {
    this.disposed = true;
    markdownRenderQueue.unregisterExecutor(this.executor);
    this.rejectActiveCall('host_disposed');
    this.pageReady = false;
    try {
      this.controller.stop();
    } catch (_) {}
  }

  private rejectActiveCall(reason: string): void {
    const call = this.activeCall;
    if (call) {
      this.activeCall = undefined;
      clearTimeout(call.timer);
      call.reject(new Error(reason));
    }
    const snapAbort = this.activeSnapshotAbort;
    if (snapAbort) {
      this.activeSnapshotAbort = undefined;
      snapAbort(reason);
    }
    const delayAbort = this.activeDelayAbort;
    if (delayAbort) {
      this.activeDelayAbort = undefined;
      delayAbort(reason);
    }
  }

  private handleBridgeDone(rawJson: string): void {
    const call = this.activeCall;
    if (!call) return;
    try {
      const parsed = JSON.parse(rawJson) as Record<string, Object>;
      if (parsed['id'] !== call.id) return;
      const rect = parsed['rect'];
      if (!Array.isArray(rect) || rect.length < 4) {
        this.rejectActiveCall('render_invalid_rect');
        return;
      }
      const x = Number(rect[0]);
      const y = Number(rect[1]);
      const width = Number(rect[2]);
      const height = Number(rect[3]);
      if (!Number.isFinite(x) || !Number.isFinite(y) || !Number.isFinite(width) || !Number.isFinite(height) ||
        width <= 0 || height <= 0) {
        this.rejectActiveCall('render_empty_box');
        return;
      }
      const svgRaw = parsed['svg'];
      const svgMarkup = typeof svgRaw === 'string' && svgRaw.length > 0 ? svgRaw : undefined;
      this.activeCall = undefined;
      clearTimeout(call.timer);
      call.resolve({ x, y, width, height, svgMarkup });
    } catch (_) {
      this.rejectActiveCall('render_parse_failed');
    }
  }

  private handleBridgeError(rawJson: string): void {
    const call = this.activeCall;
    if (!call) return;
    let message = 'render_failed';
    try {
      const parsed = JSON.parse(rawJson) as Record<string, Object>;
      if (parsed['id'] !== call.id) return;
      if (typeof parsed['error'] === 'string' && (parsed['error'] as string).trim()) {
        message = (parsed['error'] as string).trim();
      }
    } catch (_) {}
    this.rejectActiveCall(message);
  }

  private runRenderScript(
    spec: MarkdownRenderJobSpec,
    callId: string,
    epoch: number,
    ctrl: webview.WebviewController
  ): Promise<RenderDonePayload> {
    if (!this.isEpochCurrent(epoch, ctrl)) {
      return Promise.reject(new Error(this.disposed ? 'host_disposed' : 'renderer_not_ready'));
    }
    return new Promise<RenderDonePayload>((resolve: (res: RenderDonePayload) => void, reject: (err: Error) => void) => {
      this.rejectActiveCall('superseded');
      const timer = setTimeout(() => {
        if (this.activeCall?.id === callId) {
          this.rejectActiveCall('render_timeout');
        }
      }, 8000);
      this.activeCall = { id: callId, resolve, reject, timer };

      const idLit = JSON.stringify(callId);
      const srcLit = JSON.stringify(spec.source);
      const ptsLit = String(Math.max(8, Math.min(72, spec.points)));
      let script = '';
      if (spec.kind === 'mermaid') {
        const darkLit = spec.dark ? 'true' : 'false';
        script = `(async function(){try{document.documentElement.style.background='white';document.body.style.background='white';var r=await window.renderMermaid(${srcLit},${darkLit},${ptsLit});var el=document.querySelector('#out svg');var svg=el?el.outerHTML:'';window.__personaRender.onDone(JSON.stringify({id:${idLit},rect:r,svg:svg}));}catch(e){window.__personaRender.onError(JSON.stringify({id:${idLit},error:String(e&&e.message||e)}));}})();`;
      } else {
        const displayLit = spec.kind === 'displayMath' ? 'true' : 'false';
        script = `(async function(){try{document.documentElement.style.background='white';document.body.style.background='white';var r=await window.renderMath(${srcLit},${displayLit},${ptsLit});window.__personaRender.onDone(JSON.stringify({id:${idLit},rect:r}));}catch(e){window.__personaRender.onError(JSON.stringify({id:${idLit},error:String(e&&e.message||e)}));}})();`;
      }
      try {
        ctrl.runJavaScript(script, (err) => {
          if (err && this.activeCall?.id === callId) {
            this.rejectActiveCall(err.message ? 'js_eval_failed:' + err.message : 'js_eval_failed');
          }
        });
      } catch (_) {
        this.rejectActiveCall('js_eval_failed');
      }
    });
  }

  private setRenderBackground(
    bgColor: string,
    callId: string,
    epoch: number,
    ctrl: webview.WebviewController
  ): Promise<void> {
    if (!this.isEpochCurrent(epoch, ctrl)) {
      return Promise.reject(new Error(this.disposed ? 'host_disposed' : 'renderer_not_ready'));
    }
    return new Promise<void>((resolve: () => void, reject: (err: Error) => void) => {
      this.rejectActiveCall('superseded');
      const timer = setTimeout(() => {
        if (this.activeCall?.id === callId) {
          this.rejectActiveCall('render_timeout');
        }
      }, 4000);
      this.activeCall = {
        id: callId,
        resolve: (_res: RenderDonePayload): void => resolve(),
        reject,
        timer
      };

      const idLit = JSON.stringify(callId);
      const bgLit = JSON.stringify(bgColor);
      const script = `(function(){try{document.documentElement.style.background=${bgLit};document.body.style.background=${bgLit};var sent=false;var send=function(){if(sent)return;sent=true;window.__personaRender.onDone(JSON.stringify({id:${idLit},rect:[0,0,1,1]}));};setTimeout(send,200);requestAnimationFrame(function(){requestAnimationFrame(send);});}catch(e){window.__personaRender.onError(JSON.stringify({id:${idLit},error:String(e&&e.message||e)}));}})();`;
      try {
        ctrl.runJavaScript(script, (err) => {
          if (err && this.activeCall?.id === callId) {
            this.rejectActiveCall(err.message ? 'js_eval_failed:' + err.message : 'js_eval_failed');
          }
        });
      } catch (_) {
        this.rejectActiveCall('js_eval_failed');
      }
    });
  }

  private releasePixelMapQuietly(pm: image.PixelMap | undefined): void {
    if (!pm) return;
    try {
      Promise.resolve(pm.release()).catch(() => {});
    } catch (_) {}
  }

  private captureSnapshot(
    snapshotId: string,
    snapW: number,
    snapH: number,
    epoch: number,
    ctrl: webview.WebviewController
  ): Promise<image.PixelMap> {
    if (!this.isEpochCurrent(epoch, ctrl)) {
      return Promise.reject(new Error(this.epochAbortReason()));
    }
    return new Promise<image.PixelMap>((resolve: (pm: image.PixelMap) => void, reject: (err: Error) => void) => {
      let settled = false;
      let timer: number = -1;
      const abort = (reason: string): void => {
        if (settled) return;
        settled = true;
        if (timer !== -1) {
          clearTimeout(timer);
          timer = -1;
        }
        if (this.activeSnapshotAbort === abort) {
          this.activeSnapshotAbort = undefined;
        }
        reject(new Error(reason));
      };
      if (this.activeSnapshotAbort) {
        const prev = this.activeSnapshotAbort;
        this.activeSnapshotAbort = undefined;
        prev('superseded');
      }
      this.activeSnapshotAbort = abort;
      timer = setTimeout(() => {
        abort('render_timeout');
      }, 8000);
      try {
        ctrl.webPageSnapshot(
          { id: snapshotId, size: { width: snapW, height: snapH } },
          (err, result) => {
            if (settled) {
              this.releasePixelMapQuietly(result?.imagePixelMap);
              return;
            }
            if (!this.isEpochCurrent(epoch, ctrl)) {
              this.releasePixelMapQuietly(result?.imagePixelMap);
              abort(this.epochAbortReason());
              return;
            }
            if (err || !result?.status || !result?.imagePixelMap) {
              this.releasePixelMapQuietly(result?.imagePixelMap);
              abort(err?.message ? 'snapshot_failed:' + err.message : 'snapshot_failed');
              return;
            }
            settled = true;
            if (timer !== -1) {
              clearTimeout(timer);
              timer = -1;
            }
            if (this.activeSnapshotAbort === abort) {
              this.activeSnapshotAbort = undefined;
            }
            resolve(result.imagePixelMap);
          }
        );
      } catch (_) {
        abort('snapshot_failed');
      }
    });
  }

  private delayMs(ms: number, epoch: number, ctrl: webview.WebviewController): Promise<void> {
    if (!this.isEpochCurrent(epoch, ctrl)) {
      return Promise.reject(new Error(this.epochAbortReason()));
    }
    return new Promise<void>((resolve: () => void, reject: (err: Error) => void) => {
      let settled = false;
      let timer: number = -1;
      const abort = (reason: string): void => {
        if (settled) return;
        settled = true;
        if (timer !== -1) {
          clearTimeout(timer);
          timer = -1;
        }
        if (this.activeDelayAbort === abort) {
          this.activeDelayAbort = undefined;
        }
        reject(new Error(reason));
      };
      if (this.activeDelayAbort) {
        const prev = this.activeDelayAbort;
        this.activeDelayAbort = undefined;
        prev('superseded');
      }
      this.activeDelayAbort = abort;
      timer = setTimeout(() => {
        if (settled) return;
        settled = true;
        timer = -1;
        if (this.activeDelayAbort === abort) {
          this.activeDelayAbort = undefined;
        }
        if (!this.isEpochCurrent(epoch, ctrl)) {
          reject(new Error(this.epochAbortReason()));
          return;
        }
        resolve();
      }, ms);
    });
  }

  private readCornerMatches(pm: image.PixelMap, pxW: number, pxH: number, expectedBg: 'white' | 'black'): boolean {
    if (pxW <= 4 || pxH <= 4) return true;
    try {
      const buf = new ArrayBuffer(4);
      pm.readPixelsSync({
        pixels: buf,
        offset: 0,
        stride: 4,
        region: { x: 2, y: 2, size: { width: 1, height: 1 } }
      });
      const px = new Uint8Array(buf);
      if (expectedBg === 'white') {
        return px[0] >= 245 && px[1] >= 245 && px[2] >= 245;
      }
      return px[0] <= 12 && px[1] <= 12 && px[2] <= 12;
    } catch (_) {
      return true;
    }
  }

  private async captureSettledMatteSnapshot(
    snapshotId: string,
    snapW: number,
    snapH: number,
    done: RenderDonePayload,
    clampedW: number,
    clampedH: number,
    expectedBg: 'white' | 'black',
    requireForeground: boolean,
    epoch: number,
    ctrl: webview.WebviewController
  ): Promise<SettledMatteSnapshot> {
    const maxAttempts = 8;
    for (let attempt = 0; attempt < maxAttempts; attempt++) {
      if (!this.isEpochCurrent(epoch, ctrl)) throw new Error(this.epochAbortReason());
      const pm = await this.captureSnapshot(snapshotId + '-' + String(attempt), snapW, snapH, epoch, ctrl);
      let transferred = false;
      try {
        if (!this.isEpochCurrent(epoch, ctrl)) throw new Error(this.epochAbortReason());
        const rawInfo = await pm.getImageInfo();
        if (!this.isEpochCurrent(epoch, ctrl)) throw new Error(this.epochAbortReason());
        const pxW = Math.max(1, rawInfo.size.width);
        const pxH = Math.max(1, rawInfo.size.height);
        const cornerOk = this.readCornerMatches(pm, pxW, pxH, expectedBg);
        const scaleX = pxW / snapW;
        const scaleY = pxH / snapH;
        const cropX = clampInt(done.x * scaleX, 0, Math.max(0, pxW - 1));
        const cropY = clampInt(done.y * scaleY, 0, Math.max(0, pxH - 1));
        const cropW = clampInt(clampedW * scaleX, 1, Math.max(1, pxW - cropX));
        const cropH = clampInt(clampedH * scaleY, 1, Math.max(1, pxH - cropY));
        await pm.crop({ x: cropX, y: cropY, size: { width: cropW, height: cropH } });
        if (!this.isEpochCurrent(epoch, ctrl)) throw new Error(this.epochAbortReason());

        const info = await pm.getImageInfo();
        if (!this.isEpochCurrent(epoch, ctrl)) throw new Error(this.epochAbortReason());
        const width = info.size.width;
        const height = info.size.height;
        const rowStride = pm.getBytesNumberPerRow();
        const totalBytes = pm.getPixelBytesNumber();
        const isRgba = info.pixelFormat === image.PixelMapFormat.RGBA_8888;
        const isBgra = info.pixelFormat === image.PixelMapFormat.BGRA_8888;
        if ((!isRgba && !isBgra) || width <= 0 || height <= 0 || rowStride < width * 4 || totalBytes < rowStride * height) {
          transferred = true;
          return {
            pm,
            buf: new ArrayBuffer(0),
            width,
            height,
            rowStride,
            pixelFormat: info.pixelFormat,
            isRgba,
            isBgra,
            settled: false
          };
        }
        const buf = new ArrayBuffer(totalBytes);
        await pm.readAllPixelsToBuffer(buf);
        if (!this.isEpochCurrent(epoch, ctrl)) throw new Error(this.epochAbortReason());
        const fgOk = !requireForeground || hasMatteForegroundPixels(new Uint8Array(buf), width, height, rowStride, isBgra);
        const settled = cornerOk && fgOk;
        if (settled || attempt === maxAttempts - 1) {
          transferred = true;
          return {
            pm,
            buf,
            width,
            height,
            rowStride,
            pixelFormat: info.pixelFormat,
            isRgba,
            isBgra,
            settled
          };
        }
      } finally {
        if (!transferred) {
          try { await pm.release(); } catch (_) {}
        }
      }
      if (!this.isEpochCurrent(epoch, ctrl)) throw new Error(this.epochAbortReason());
      await this.delayMs(120, epoch, ctrl);
    }
    throw new Error('snapshot_failed');
  }

  private async executeSpec(spec: MarkdownRenderJobSpec): Promise<MarkdownRenderOutput> {
    const epoch = this.webEpoch;
    const ctrl = this.controller;
    if (!this.isEpochCurrent(epoch, ctrl)) {
      throw new Error(this.disposed ? 'host_disposed' : 'renderer_not_ready');
    }
    const callId = 'job-' + String(++this.jobSeq);
    const done = await this.runRenderScript(spec, callId, epoch, ctrl);
    if (!this.isEpochCurrent(epoch, ctrl)) throw new Error(this.epochAbortReason());
    const clampedW = Math.min(RENDER_MAX_WIDTH_VP, Math.max(1, done.width));
    const clampedH = Math.min(4096, Math.max(1, done.height));
    const snapW = clampInt(done.x + clampedW + 32, 128, 2400);
    const snapH = clampInt(done.y + clampedH + 32, 64, 4200);

    let whiteSnap: SettledMatteSnapshot | undefined = undefined;
    let blackSnap: SettledMatteSnapshot | undefined = undefined;
    let outPm: image.PixelMap | undefined = undefined;
    try {
      whiteSnap = await this.captureSettledMatteSnapshot(
        callId, snapW, snapH, done, clampedW, clampedH, 'white', true, epoch, ctrl
      );
      if (!this.isEpochCurrent(epoch, ctrl)) throw new Error(this.epochAbortReason());
      let rgba: Uint8Array | undefined = undefined;
      if (whiteSnap.isRgba || whiteSnap.isBgra) {
        if (spec.kind === 'mermaid') {
          await this.setRenderBackground('black', callId + '-bg', epoch, ctrl);
          if (!this.isEpochCurrent(epoch, ctrl)) throw new Error(this.epochAbortReason());
          blackSnap = await this.captureSettledMatteSnapshot(
            callId + '-blk', snapW, snapH, done, clampedW, clampedH, 'black', false, epoch, ctrl
          );
          if (!this.isEpochCurrent(epoch, ctrl)) throw new Error(this.epochAbortReason());
          if (
            whiteSnap.settled &&
            blackSnap.settled &&
            blackSnap.width === whiteSnap.width &&
            blackSnap.height === whiteSnap.height &&
            blackSnap.pixelFormat === whiteSnap.pixelFormat &&
            blackSnap.rowStride === whiteSnap.rowStride &&
            blackSnap.buf.byteLength === whiteSnap.buf.byteLength &&
            whiteSnap.buf.byteLength > 0
          ) {
            rgba = extractRgbaFromWhiteBlackMatte(
              new Uint8Array(whiteSnap.buf),
              new Uint8Array(blackSnap.buf),
              whiteSnap.width,
              whiteSnap.height,
              whiteSnap.rowStride,
              whiteSnap.isBgra
            );
          }
        } else if (whiteSnap.buf.byteLength > 0) {
          rgba = extractMathAlphaFromWhiteMatte(
            new Uint8Array(whiteSnap.buf),
            whiteSnap.width,
            whiteSnap.height,
            whiteSnap.rowStride,
            whiteSnap.isBgra
          );
        }
      }
      if (rgba && rgba.byteLength > 0) {
        outPm = await image.createPixelMapFromPixels(rgba.buffer as ArrayBuffer, {
          size: { width: whiteSnap.width, height: whiteSnap.height },
          srcPixelFormat: image.PixelMapFormat.RGBA_8888,
          pixelFormat: image.PixelMapFormat.RGBA_8888,
          alphaType: image.AlphaType.PREMUL,
          editable: false
        });
        if (!this.isEpochCurrent(epoch, ctrl)) throw new Error(this.epochAbortReason());
      }

      const targetPm = outPm ?? whiteSnap.pm;
      const packer = image.createImagePacker();
      let pngBytes: ArrayBuffer;
      try {
        pngBytes = await packer.packToData(targetPm, { format: 'image/png', quality: 100 });
      } finally {
        try { await packer.release(); } catch (_) {}
      }
      if (!this.isEpochCurrent(epoch, ctrl)) throw new Error(this.epochAbortReason());
      return {
        key: spec.key,
        kind: spec.kind,
        widthVp: clampedW,
        heightVp: clampedH,
        pngBytes,
        svgMarkup: done.svgMarkup
      };
    } finally {
      try { await outPm?.release(); } catch (_) {}
      try { await blackSnap?.pm.release(); } catch (_) {}
      try { await whiteSnap?.pm.release(); } catch (_) {}
      if (this.isEpochCurrent(epoch, ctrl)) {
        try {
          ctrl.runJavaScript('window.clearOut && window.clearOut();').catch(() => {});
        } catch (_) {}
      }
    }
  }

  private handleInterceptRequest(reqUrl: string): WebResourceResponse {
    if (isAllowedMarkdownRenderUrl(reqUrl)) {
      const pass: WebResourceResponse | null = null;
      return pass!;
    }
    const blocked = new WebResourceResponse();
    blocked.setResponseCode(403);
    blocked.setReasonMessage('Forbidden');
    blocked.setResponseData('');
    blocked.setResponseEncoding('utf-8');
    blocked.setResponseMimeType('text/plain');
    blocked.setResponseIsReady(true);
    return blocked;
  }

  build() {
    Column() {
      ForEach([this.webEpoch], (gen: number) => {
        Web({ src: $rawfile('render/render.html'), controller: this.controller, incognitoMode: false })
          .javaScriptAccess(true)
          .fileAccess(false)
          .domStorageAccess(false)
          .databaseAccess(false)
          .geolocationAccess(false)
          .onlineImageAccess(false)
          .blockNetwork(true)
          .multiWindowAccess(false)
          .allowWindowOpenMethod(false)
          .cacheMode(CacheMode.None)
          .backgroundColor(Color.Transparent)
          .javaScriptProxy({
            object: this.bridgeProxy,
            name: '__personaRender',
            methodList: ['onDone', 'onError'],
            controller: this.controller
          })
          .onLoadIntercept((event): boolean => {
            const reqUrl = event?.data?.getRequestUrl() || '';
            return !isAllowedMarkdownRenderUrl(reqUrl);
          })
          .onInterceptRequest((event): WebResourceResponse => {
            const reqUrl = event?.request?.getRequestUrl() || '';
            return this.handleInterceptRequest(reqUrl);
          })
          .onPageEnd((): void => {
            if (this.disposed) return;
            this.pageReady = true;
            markdownRenderQueue.registerExecutor(this.executor);
          })
          .onAlert((event): boolean => {
            event.result.handleCancel();
            return true;
          })
          .onConfirm((event): boolean => {
            event.result.handleCancel();
            return true;
          })
          .onPrompt((event): boolean => {
            event.result.handleCancel();
            return true;
          })
          .onPermissionRequest((event): void => {
            event.request.deny();
          })
          .onRenderExited((): void => {
            this.pageReady = false;
            markdownRenderQueue.unregisterExecutor(this.executor);
            this.rejectActiveCall('web_process_exited');
            if (this.disposed) return;
            this.controller = new webview.WebviewController();
            this.webEpoch++;
          })
          .width(this.hostWidthVp)
          .height(this.hostHeightVp)
          .id('markdown.render.host.web.' + String(gen))
      }, (gen: number) => String(gen))
    }
    .width(this.hostWidthVp)
    .height(this.hostHeightVp)
    .position({ x: -4096, y: -4096 })
    .hitTestBehavior(HitTestMode.None)
    .accessibilityLevel('no')
    .id('markdown.render.host')
  }
}
