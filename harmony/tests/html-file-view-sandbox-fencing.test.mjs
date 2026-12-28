import test from 'node:test';
import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import { stripTypeScriptTypes } from 'node:module';
import {
  encodeHtmlUtf8Base64,
  isAllowedSandboxSubresourceUrl,
  isSandboxInitialLoadUrl
} from '../entry/src/main/ets/core/AssistantHTMLCard.ts';
import { wrapIsolatedHTMLFile } from '../entry/src/main/ets/core/HTMLFileResources.ts';

function deferred() {
  let resolve;
  let reject;
  const promise = new Promise((res, rej) => {
    resolve = res;
    reject = rej;
  });
  return { promise, resolve, reject };
}

function tick() {
  return new Promise((resolve) => setTimeout(resolve, 0));
}

function makeRng(seed) {
  let s = seed >>> 0;
  return () => {
    s = (Math.imul(1664525, s) + 1013904223) >>> 0;
    return s / 0x100000000;
  };
}

const viewPath = new URL('../entry/src/main/ets/components/HTMLFileView.ets', import.meta.url);

function createHarness() {
  const source = readFileSync(viewPath, 'utf8');
  const start = source.indexOf('export struct HTMLFileView');
  const end = source.indexOf('\n  build() {');
  assert.ok(start >= 0 && end > start, 'Failed to extract HTMLFileView logic');
  const body = source
    .slice(start, end)
    .replace('export struct HTMLFileView', 'class View')
    .replace(/@(?:Require|Param|Local|Event|Computed)\s+/g, '')
    .replace(/@Monitor\([^)]*\)\s*/g, '');

  const controllers = [];
  const loads = [];
  const inlineRequests = [];
  const openedLinks = [];
  let controllerId = 0;

  class FakeWebviewController {
    constructor() {
      this.id = ++controllerId;
      this.stopped = 0;
      this.loadedDocs = [];
      controllers.push(this);
    }
    stop() {
      this.stopped++;
    }
    loadData(data, mime, encoding) {
      const decoded = Buffer.from(data, 'base64').toString('utf8');
      this.loadedDocs.push({ decoded, mime, encoding });
      loads.push({ controllerId: this.id, decoded });
    }
  }

  class FakeWebResourceResponse {
    setResponseCode(c) { this.code = c; }
    setReasonMessage(m) { this.reason = m; }
    setResponseData(d) { this.data = d; }
    setResponseEncoding(e) { this.encoding = e; }
    setResponseMimeType(t) { this.mime = t; }
    setResponseIsReady(r) { this.ready = r; }
  }

  const inlineHTMLFileResources = (html, dir, _fetcher) => {
    const d = deferred();
    inlineRequests.push({ html, dir, deferred: d });
    return d.promise;
  };

  const nativeEnvironment = { dark: false, isCompactSlab: false };
  const tr = (k) => k;
  const webview = { WebviewController: FakeWebviewController };

  const View = new Function(
    'webview',
    'WebResourceResponse',
    'encodeHtmlUtf8Base64',
    'isAllowedSandboxSubresourceUrl',
    'isSandboxInitialLoadUrl',
    'inlineHTMLFileResources',
    'wrapIsolatedHTMLFile',
    'nativeEnvironment',
    'tr',
    stripTypeScriptTypes(body + '\n}', { mode: 'transform' }) + '\nreturn View;'
  )(
    webview,
    FakeWebResourceResponse,
    encodeHtmlUtf8Base64,
    isAllowedSandboxSubresourceUrl,
    isSandboxInitialLoadUrl,
    inlineHTMLFileResources,
    wrapIsolatedHTMLFile,
    nativeEnvironment,
    tr
  );

  const view = new View();
  view.html = '<p>file A</p>';
  view.dir = '/work/a';
  view.fetchResource = async () => undefined;
  view.onOpenLink = (url) => openedLinks.push(url);

  // Mirror build()'s toggle / attach / pageEnd handlers if methods exist or via fields
  const attachWeb = (gen = view.webGeneration) => {
    if (typeof view.handleControllerAttached === 'function') {
      view.handleControllerAttached(gen);
    } else {
      view.attached = true;
      view.loadDocument();
    }
  };
  const pageEnd = (url, gen = view.webGeneration) => {
    if (typeof view.handlePageEnd === 'function') {
      view.handlePageEnd(gen, url);
    } else {
      const lower = (url || '').trim().toLowerCase();
      if (!lower || lower === 'about:blank') return;
      if (view.docPending) {
        view.docPending = false;
        view.allowBlankLoad = false;
      }
    }
  };
  const extractButtonOnClick = (buttonId) => {
    const idIdx = source.indexOf(`.id('${buttonId}')`);
    assert.ok(idIdx > 0, `Missing button ${buttonId} in HTMLFileView.ets`);
    const marker = '.onClick((): void => {';
    const clickIdx = source.lastIndexOf(marker, idIdx);
    const closeIdx = source.lastIndexOf('})', idIdx);
    assert.ok(clickIdx > 0 && closeIdx > clickIdx, `Missing onClick handler for ${buttonId}`);
    const body = source.slice(clickIdx + marker.length, closeIdx);
    return new Function(body);
  };
  const scriptsOnClick = extractButtonOnClick('file.html.scripts');
  const networkOnClick = extractButtonOnClick('file.html.network');
  const toggleScripts = () => scriptsOnClick.call(view);
  const toggleNetwork = () => networkOnClick.call(view);

  return {
    view,
    nativeEnvironment,
    controllers,
    loads,
    inlineRequests,
    openedLinks,
    attachWeb,
    pageEnd,
    toggleScripts,
    toggleNetwork
  };
}

test('HTMLFileView resets scriptsEnabled and networkEnabled to isolated defaults when switching HTML files', async () => {
  const { view, inlineRequests, attachWeb, toggleScripts, toggleNetwork, loads } = createHarness();
  view.aboutToAppear();
  assert.equal(inlineRequests.length, 1);
  inlineRequests[0].deferred.resolve({ html: '<p>trusted A</p>', loaded: 0, missing: 0 });
  await tick();
  attachWeb(view.webGeneration);
  assert.equal(loads.length, 1);

  // User explicitly enables scripts & network for trusted file A
  toggleScripts();
  toggleNetwork();
  assert.equal(view.scriptsEnabled, true);
  assert.equal(view.networkEnabled, true);

  // User opens untrusted file B -> scripts and network MUST reset to false immediately!
  view.html = '<script>steal()</script><img src="https://evil.invalid/track">';
  view.dir = '/work/untrusted';
  view.sourceChanged();
  assert.equal(view.scriptsEnabled, false, 'switching HTML file must reset scriptsEnabled to false');
  assert.equal(view.networkEnabled, false, 'switching HTML file must reset networkEnabled to false');

  assert.equal(inlineRequests.length, 2);
  inlineRequests[1].deferred.resolve({ html: view.html, loaded: 0, missing: 0 });
  await tick();
  attachWeb(view.webGeneration);
  const lastLoaded = loads.at(-1).decoded;
  assert.match(lastLoaded, /script-src 'none'/, 'newly opened file B must render with scripts blocked by CSP');
  assert.match(lastLoaded, /connect-src 'none'/, 'newly opened file B must render with network blocked by CSP');
});

test('HTMLFileView does not call loadData on a dying controller before new Web attaches and allocates fresh WebviewController per generation', async () => {
  const { view, nativeEnvironment, controllers, loads, inlineRequests, attachWeb } = createHarness();
  view.aboutToAppear();
  inlineRequests[0].deferred.resolve({ html: '<p>A</p>', loaded: 0, missing: 0 });
  await tick();
  const gen1 = view.webGeneration;
  const ctrl1 = view.controller;
  attachWeb(gen1);
  assert.equal(loads.length, 1);
  assert.equal(loads[0].controllerId, ctrl1.id);

  // Dark mode toggles -> ForEach tears down old Web and creates a new Web generation.
  // Old controller must be stopped and MUST NOT receive a synchronous loadData() before the new Web attaches!
  nativeEnvironment.dark = true;
  view.themeChanged();
  assert.equal(view.webGeneration > gen1, true);
  assert.notEqual(view.controller, ctrl1, 'recreated Web generation must get a fresh WebviewController');
  assert.ok(ctrl1.stopped >= 1, 'disposed controller must be stopped before swap');
  assert.equal(loads.length, 1, 'must NOT call loadData() on dying controller before new Web attaches');

  // Late attach from dying gen1 must be ignored
  attachWeb(gen1);
  assert.equal(loads.length, 1, 'stale generation onControllerAttached must be ignored');

  // New generation attaches and loads cleanly on the new controller
  attachWeb(view.webGeneration);
  assert.equal(loads.length, 2);
  assert.equal(loads[1].controllerId, view.controller.id);
  assert.ok(controllers.length >= 2);
});

test('HTMLFileView fences pre-mount and post-unmount monitors, attach callbacks, and link clicks', async () => {
  const { view, inlineRequests, loads, openedLinks, attachWeb } = createHarness();

  // Pre-mount @Monitor('html', 'dir') must not launch async resource inlining
  view.sourceChanged();
  assert.equal(inlineRequests.length, 0, 'pre-mount sourceChanged must not start inlineHTMLFileResources');

  view.aboutToAppear();
  assert.equal(inlineRequests.length, 1);
  view.aboutToDisappear();

  // Resolving in-flight inlining after unmount must not commit or load
  inlineRequests[0].deferred.resolve({ html: '<p>late</p>', loaded: 0, missing: 0 });
  await tick();
  assert.equal(view.inlined, undefined, 'inlined result after unmount must be discarded');
  attachWeb(view.webGeneration);
  assert.equal(loads.length, 0, 'late onControllerAttached after unmount must not call loadData');

  // Post-unmount monitor must not trigger new inline fetch
  view.html = '<p>other</p>';
  view.sourceChanged();
  assert.equal(inlineRequests.length, 1, 'post-unmount sourceChanged must not start fetch');

  // Post-unmount link intercept must never call onOpenLink
  view.handleLoadIntercept('https://example.com', true, true);
  assert.deepEqual(openedLinks, [], 'unmounted HTMLFileView must not invoke onOpenLink');
});

test('seeded interleaving: 50 seeds of file switches, script/network toggles, theme flips, attaches, and unmount preserve sandbox isolation and controller fencing', async () => {
  for (let seed = 1; seed <= 50; seed++) {
    const rng = makeRng(seed);
    const {
      view,
      nativeEnvironment,
      loads,
      inlineRequests,
      openedLinks,
      attachWeb,
      pageEnd,
      toggleScripts,
      toggleNetwork
    } = createHarness();

    let mounted = false;
    let fileIdx = 0;

    if (rng() < 0.3) {
      view.sourceChanged(); // occasional pre-mount monitor firing
      assert.equal(inlineRequests.length, 0, `seed=${seed}: pre-mount fetch leaked`);
    }
    view.aboutToAppear();
    mounted = true;

    for (let step = 0; step < 30; step++) {
      const r = rng();
      if (r < 0.22) {
        fileIdx++;
        view.html = `<p>file-${fileIdx}</p>`;
        view.dir = `/work/d${fileIdx}`;
        view.sourceChanged();
        assert.equal(view.scriptsEnabled, false, `seed=${seed}: scriptsEnabled leaked across file switch`);
        assert.equal(view.networkEnabled, false, `seed=${seed}: networkEnabled leaked across file switch`);
      } else if (r < 0.34 && mounted) {
        toggleScripts();
      } else if (r < 0.44 && mounted) {
        toggleNetwork();
      } else if (r < 0.54) {
        nativeEnvironment.dark = !nativeEnvironment.dark;
        view.themeChanged();
      } else if (r < 0.68) {
        const gen = rng() < 0.7 ? view.webGeneration : Math.max(0, view.webGeneration - 1);
        attachWeb(gen);
        if (rng() < 0.5) pageEnd('data:text/html;base64,abc', gen);
      } else if (r < 0.88 && inlineRequests.length > 0) {
        const req = inlineRequests.splice(Math.floor(rng() * inlineRequests.length), 1)[0];
        if (rng() < 0.8) req.deferred.resolve({ html: req.html, loaded: 1, missing: 0 });
        else req.deferred.reject(new Error('fs_err'));
      } else if (r >= 0.94 && mounted) {
        mounted = false;
        view.aboutToDisappear();
      }
      await tick();
    }

    if (mounted) {
      mounted = false;
      view.aboutToDisappear();
    }
    const loadsAfterUnmount = loads.length;
    const linksAfterUnmount = openedLinks.length;
    while (inlineRequests.length > 0) {
      inlineRequests.shift().deferred.resolve({ html: '<p>drain</p>', loaded: 0, missing: 0 });
    }
    await tick();
    attachWeb(view.webGeneration);
    view.handleLoadIntercept('https://evil.example', true, true);
    assert.equal(loads.length, loadsAfterUnmount, `seed=${seed}: loadData fired after unmount`);
    assert.equal(openedLinks.length, linksAfterUnmount, `seed=${seed}: onOpenLink fired after unmount`);
  }
});
