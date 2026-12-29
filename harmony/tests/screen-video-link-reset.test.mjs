import assert from 'node:assert/strict';
import { existsSync, readFileSync } from 'node:fs';
import { registerHooks, stripTypeScriptTypes } from 'node:module';
import test from 'node:test';

registerHooks({
  resolve(specifier, context, next) {
    if (context.parentURL?.endsWith('.ts') && specifier.startsWith('.') && !specifier.endsWith('.ts')) {
      return { url: new URL(specifier + '.ts', context.parentURL).href, shortCircuit: true };
    }
    if (context.parentURL?.endsWith('.ets') && specifier.startsWith('.')) {
      const base = new URL(specifier, context.parentURL);
      for (const ext of ['.ets', '.ts']) {
        const candidate = new URL(base.href + ext);
        if (existsSync(candidate)) return { url: candidate.href, shortCircuit: true };
      }
    }
    return next(specifier, context);
  },
  load(url, context, next) {
    if (url.endsWith('.ets') || url.endsWith('.ts')) {
      let src = readFileSync(new URL(url), 'utf8');
      if (url.endsWith('.ets')) {
        src = src.replace(/@(?:ObservedV2|Concurrent)\s*/g, '').replace(/@Trace\s+/g, '');
      }
      return { format: 'module', shortCircuit: true, source: stripTypeScriptTypes(src) };
    }
    return next(url, context);
  }
});

const proto = await import('../entry/src/main/ets/core/ScreenVideoProtocol.ts');
const { ScreenVideoLink } = await import('../entry/src/main/ets/models/ScreenVideoLink.ets');

function createDeferred() {
  let resolve;
  let reject;
  const promise = new Promise((res, rej) => {
    resolve = res;
    reject = rej;
  });
  return { promise, resolve, reject };
}

async function flushMicrotasks(n = 8) {
  for (let i = 0; i < n; i++) await Promise.resolve();
}

class MockTransport {
  sent = [];
  closed = false;
  closeCode = 0;
  closeReason = '';
  onState;
  onBinary;
  async connect(_onMessage, onState, onBinary) {
    this.onState = onState;
    this.onBinary = onBinary;
  }
  sendBinary(buf) {
    if (this.closed) return false;
    this.sent.push(new Uint8Array(buf));
    return true;
  }
  receive(bytes) {
    const copy = new Uint8Array(bytes);
    this.onBinary?.(copy.buffer);
  }
  closeWithCode(code, reason) {
    this.closeCode = code;
    this.closeReason = reason;
    this.closed = true;
    this.onState?.('closed', new Error('server_closed'));
  }
  close() {
    this.closed = true;
  }
  getCloseCode() { return this.closeCode; }
  getCloseReason() { return this.closeReason; }
  decodedSent() {
    const parser = new proto.ScreenVideoParser();
    return this.sent.flatMap((chunk) => parser.push(chunk)).map((m) => proto.decodeScreenVideoMessage(m.type, m.body));
  }
}

function makeDecoder(openDeferred = null) {
  const fed = [];
  let closed = false;
  let opened = false;
  return {
    fed,
    get closed() { return closed; },
    get opened() { return opened; },
    isSupported: () => true,
    openSurface() {
      if (openDeferred) {
        return openDeferred.promise.then((ok) => {
          opened = ok;
          return ok;
        });
      }
      opened = true;
      return true;
    },
    feedFrame(bytes, ptsMs, flags) {
      fed.push({ bytes: new Uint8Array(bytes), ptsMs, flags });
      return true;
    },
    flush() {},
    close() { closed = true; },
    stats() {
      return {
        decodedFrames: fed.length, droppedFrames: 0, lastDecodeMs: 1, avgDecodeMs: 1,
        codec: 'hevc', width: 1280, height: 720, hardware: true, errorCode: ''
      };
    }
  };
}

const sampleBytes = Uint8Array.from([0, 0, 0, 3, 0x26, 0x01, 0xaa]);

test('ScreenVideoLink resets retry timer, backoff, and fallback when switching displays via want()', async () => {
  const streams = [];
  const link = new ScreenVideoLink(() => makeDecoder(), 10000, 10000, 60000, 300000, 60000);
  try {
    link.setSurfaceId('surf-1');
    link.rfb({
      machineId: 'mac-1',
      pairToken: '00112233445566778899aabbccddeeff',
      createTransport: () => {
        const t = new MockTransport();
        streams.push(t);
        return t;
      }
    });
    link.want({ displayId: 1, codecs: ['hevc'] });
    await flushMicrotasks();
    assert.equal(streams.length, 1);

    // Display 1 fails with retryable 4429 (arms a 60s retryTimer and sets fallback='busy').
    streams[0].closeWithCode(4429, 'busy');
    await flushMicrotasks();
    assert.equal(link.fallback, 'busy');
    assert.ok(link.retryAtMs > 0);

    // Switching to Display 2 must cancel the 60s retryTimer, clear fallback, and open immediately.
    link.want({ displayId: 2, codecs: ['hevc'] });
    await flushMicrotasks();
    assert.equal(link.fallback, 'none', 'switching displays must clear stale fallback from Display 1');
    assert.equal(link.retryAtMs, 0, 'switching displays must cancel Display 1 retry timer');
    assert.equal(streams.length, 2, 'switching displays must open stream for Display 2 immediately');
  } finally {
    link.close();
  }
});

test('ScreenVideoLink clears stale fallback and resets backoff when switching machines via rfb()', async () => {
  const streams = [];
  const link = new ScreenVideoLink(() => makeDecoder(), 10000, 10000, 1000, 32000, 60000);
  try {
    link.setSurfaceId('surf-1');
    link.want({ displayId: 1, codecs: ['hevc'] });
    link.rfb({
      machineId: 'mac-a',
      pairToken: 'aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa',
      createTransport: (path) => {
        const t = new MockTransport();
        t.path = path;
        streams.push(t);
        return t;
      }
    });
    await flushMicrotasks();
    assert.equal(streams.length, 1);

    // Escalate backoff on Machine A with two retryable failures (1000ms -> 2000ms), then non-retryable 4503.
    streams[0].closeWithCode(4429, 'busy');
    await flushMicrotasks();
    assert.equal(link.fallback, 'busy');

    // Switch to Machine B: stale fallback from Machine A must clear and backoff must reset to initial 1000ms.
    link.rfb({
      machineId: 'mac-b',
      pairToken: 'bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb',
      createTransport: (path) => {
        const t = new MockTransport();
        t.path = path;
        streams.push(t);
        return t;
      }
    });
    await flushMicrotasks();
    assert.equal(link.fallback, 'none', 'switching machines must clear Machine A fallback');
    assert.equal(streams.length, 2);
    assert.match(streams[1].path, /\/machines\/mac-b\//);

    const beforeFail = Date.now();
    streams[1].closeWithCode(4429, 'busy');
    await flushMicrotasks();
    const delay = link.retryAtMs - beforeFail;
    assert.ok(delay < 1500, `Machine B should start at initial 1000ms backoff, not escalated backoff (got ${delay}ms)`);
  } finally {
    link.close();
  }
});

test('ScreenVideoLink requests keyframe and skips orphaned P-frames after pending queue overflow or surface swap', async () => {
  const open1 = createDeferred();
  const decoders = [];
  const streams = [];
  const link = new ScreenVideoLink(() => {
    const d = makeDecoder(decoders.length === 0 ? open1 : null);
    decoders.push(d);
    return d;
  }, 10000, 10000, 1000, 4000, 60000);

  try {
    link.setSurfaceId('surf-1');
    link.rfb({
      machineId: 'mac-1',
      pairToken: '00112233445566778899aabbccddeeff',
      createTransport: () => {
        const t = new MockTransport();
        streams.push(t);
        return t;
      }
    });
    link.want({ displayId: 1, codecs: ['hevc'] });
    await flushMicrotasks();

    streams[0].receive(proto.encodeHelloMessage({ version: 1, codec: 'hevc', display: 1, width: 1280, height: 720 }));
    streams[0].receive(proto.encodeFormatMessage({ parameterSets: [Uint8Array.from([0x40, 0x01])] }));

    // Send 1 keyframe + 35 P-frames while surface open is still pending (exceeds 30-frame buffer).
    streams[0].receive(proto.encodeFrameMessage({ number: 1, captureMicros: 1000, flags: proto.SCREEN_VIDEO_FRAME_FLAG_KEYFRAME, sample: sampleBytes }));
    for (let i = 2; i <= 36; i++) {
      streams[0].receive(proto.encodeFrameMessage({ number: i, captureMicros: i * 1000, flags: 0, sample: sampleBytes }));
    }

    // Surface finally opens after frames 31..36 were dropped.
    open1.resolve(true);
    await flushMicrotasks();

    const sentAfterOpen = streams[0].decodedSent();
    assert.ok(
      sentAfterOpen.some((m) => m.kind === 'keyframe'),
      'overflowed pending queue must request a fresh keyframe once surface opens'
    );
    assert.equal(
      decoders[0].fed.length,
      0,
      'overflowed incomplete GOP prefix must not be decoded across a dropped P-frame gap'
    );

    // An orphaned P-frame #37 arrives before the requested keyframe -> must be skipped!
    streams[0].receive(proto.encodeFrameMessage({ number: 37, captureMicros: 37000, flags: 0, sample: sampleBytes }));
    assert.equal(decoders[0].fed.length, 0, 'orphaned P-frame before fresh keyframe must be skipped');

    // Fresh keyframe #38 arrives -> decodes cleanly with keyframe flag!
    streams[0].receive(proto.encodeFrameMessage({ number: 38, captureMicros: 38000, flags: proto.SCREEN_VIDEO_FRAME_FLAG_KEYFRAME, sample: sampleBytes }));
    assert.equal(decoders[0].fed.length, 1);
    assert.notEqual(decoders[0].fed[0].flags & proto.SCREEN_VIDEO_DECODER_FLAG_KEYFRAME, 0);

    // Swap surface mid-stream -> new decoder must also ignore P-frames until keyframe arrives.
    link.setSurfaceId('surf-2');
    await flushMicrotasks();
    assert.equal(decoders.length, 2);
    streams[0].receive(proto.encodeFrameMessage({ number: 39, captureMicros: 39000, flags: 0, sample: sampleBytes }));
    assert.equal(decoders[1].fed.length, 0, 'fresh decoder after surface swap must skip P-frame before keyframe');
    streams[0].receive(proto.encodeFrameMessage({ number: 40, captureMicros: 40000, flags: proto.SCREEN_VIDEO_FRAME_FLAG_KEYFRAME, sample: sampleBytes }));
    assert.equal(decoders[1].fed.length, 1);
  } finally {
    link.close();
  }
});

test('seeded interleaving property: display/machine/surface switches and async opens never feed orphaned P-frames or block on stale backoff', async () => {
  function mulberry32(seed) {
    let a = seed >>> 0;
    return () => {
      a = (a + 0x6D2B79F5) >>> 0;
      let t = Math.imul(a ^ (a >>> 15), 1 | a);
      t = (t + Math.imul(t ^ (t >>> 7), 61 | t)) ^ t;
      return ((t ^ (t >>> 14)) >>> 0) / 4294967296;
    };
  }

  for (let seed = 1; seed <= 40; seed++) {
    const rng = mulberry32(seed * 8191);
    const pendingOpens = [];
    const decoders = [];
    let currentTransport = null;
    let frameNum = 1;
    let displayId = 1;
    let machineIdx = 1;
    let surfIdx = 1;

    const link = new ScreenVideoLink(() => {
      const def = createDeferred();
      const d = makeDecoder(def);
      decoders.push(d);
      pendingOpens.push({ def, d });
      return d;
    }, 60000, 60000, 50000, 300000, 60000);

    try {
      link.setSurfaceId('surf-1');
      link.rfb({
        machineId: 'mac-1',
        pairToken: '00000000000000000000000000000001',
        createTransport: () => {
          currentTransport = new MockTransport();
          return currentTransport;
        }
      });
      link.want({ displayId: 1, codecs: ['hevc'] });
      await flushMicrotasks(4);

      for (let step = 0; step < 30; step++) {
        const r = rng();
        if (r < 0.16) {
          displayId = displayId === 1 ? 2 : 1;
          link.want({ displayId, codecs: ['hevc'] });
          await flushMicrotasks(3);
          assert.equal(link.fallback, 'none', `seed=${seed} step=${step}: display switch retained stale fallback`);
          assert.equal(link.retryAtMs, 0, `seed=${seed} step=${step}: display switch retained stale retryTimer`);
        } else if (r < 0.30) {
          machineIdx++;
          const hexToken = String(machineIdx).padStart(32, '0');
          link.rfb({
            machineId: `mac-${machineIdx}`,
            pairToken: hexToken,
            createTransport: () => {
              currentTransport = new MockTransport();
              return currentTransport;
            }
          });
          await flushMicrotasks(3);
          assert.equal(link.fallback, 'none', `seed=${seed} step=${step}: machine switch retained stale fallback`);
        } else if (r < 0.42) {
          surfIdx++;
          link.setSurfaceId(`surf-${surfIdx}`);
          await flushMicrotasks(3);
        } else if (r < 0.56 && currentTransport && !currentTransport.closed) {
          currentTransport.receive(proto.encodeHelloMessage({ version: 1, codec: 'hevc', display: displayId, width: 1280, height: 720 }));
          currentTransport.receive(proto.encodeFormatMessage({ parameterSets: [Uint8Array.from([0x40, 0x01])] }));
        } else if (r < 0.78 && currentTransport && !currentTransport.closed) {
          const burst = rng() < 0.35 ? 34 : 3;
          const startKey = rng() < 0.6;
          for (let k = 0; k < burst; k++) {
            const flags = k === 0 && startKey ? proto.SCREEN_VIDEO_FRAME_FLAG_KEYFRAME : 0;
            currentTransport.receive(proto.encodeFrameMessage({
              number: frameNum++,
              captureMicros: frameNum * 1000,
              flags,
              sample: sampleBytes
            }));
          }
        } else if (r < 0.88 && currentTransport && !currentTransport.closed) {
          currentTransport.closeWithCode(4429, 'busy');
          await flushMicrotasks(3);
        } else if (pendingOpens.length > 0) {
          const idx = Math.floor(rng() * pendingOpens.length);
          const item = pendingOpens.splice(idx, 1)[0];
          item.def.resolve(true);
          await flushMicrotasks(4);
        }

        // Invariant: EVERY decoder that ever received frames must have received a keyframe as its FIRST frame!
        for (const d of decoders) {
          if (d.fed.length > 0) {
            assert.notEqual(
              d.fed[0].flags & proto.SCREEN_VIDEO_DECODER_FLAG_KEYFRAME,
              0,
              `seed=${seed} step=${step}: decoder received P-frame before any keyframe`
            );
          }
        }
      }

      while (pendingOpens.length > 0) {
        pendingOpens.pop().def.resolve(true);
        await flushMicrotasks(3);
      }
    } finally {
      link.close();
    }

    // After close(), all opened decoders must be closed.
    for (const d of decoders) {
      if (d.opened) {
        assert.equal(d.closed, true, `seed=${seed}: opened decoder leaked without close()`);
      }
    }
  }
});
