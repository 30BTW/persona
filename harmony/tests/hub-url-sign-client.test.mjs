import assert from 'node:assert/strict';
import test from 'node:test';
import './support/client-model-host.mjs';

const { ClientModel } = await import('../entry/src/main/ets/models/ClientModel.ets');
const { DemoRepository } = await import('../entry/src/main/ets/models/DemoRepository.ets');
const { DEMO_HUB_BASE_URL, URL_SIGN_ENDPOINT, URL_SIGN_FEATURE } = await import('../entry/src/main/ets/core/HubUrlSigner.ts');

test('DemoRepository serves POST /api/v1/auth/url-sign and rejects auth/admin/credentialed URLs', async () => {
  const repo = new DemoRepository();
  assert.equal(repo.features.includes(URL_SIGN_FEATURE), true);

  const signed = await repo.call(URL_SIGN_ENDPOINT, 'POST', {
    urls: ['/api/v1/remote-image?path=demo.png', '/api/v1/machines/demo-mac/file/download?path=README.md']
  });
  assert.equal(Array.isArray(signed.urls), true);
  assert.equal(signed.urls.length, 2);
  assert.match(signed.urls[0], /^\/api\/v1\/remote-image\?path=demo\.png&sig=v1\.demo\d+\.mac0$/);
  assert.match(signed.urls[1], /^\/api\/v1\/machines\/demo-mac\/file\/download\?path=README\.md&sig=v1\.demo\d+\.mac1$/);
  assert.equal(typeof signed.expires_at, 'string');

  await assert.rejects(
    () => repo.call(URL_SIGN_ENDPOINT, 'POST', { urls: ['/api/v1/auth/tokens'] }),
    (err) => err.status === 400
  );
  await assert.rejects(
    () => repo.call(URL_SIGN_ENDPOINT, 'POST', { urls: ['/api/v1/admin/restart'] }),
    (err) => err.status === 400
  );
  await assert.rejects(
    () => repo.call(URL_SIGN_ENDPOINT, 'POST', { urls: ['/api/v1/remote-image?path=a.png&token=leaked'] }),
    (err) => err.status === 400
  );
  await assert.rejects(
    () => repo.call(URL_SIGN_ENDPOINT, 'POST', { urls: ['/api/v1/remote-image?path=a.png&%73ig=v1.a.b'] }),
    (err) => err.status === 400
  );
});

test('ClientModel signs hub URLs via /api/v1/auth/url-sign, caches per owner, and clears cache on clearSignedUrlCache', async () => {
  const model = new ClientModel();
  model.demo = true;
  model.connected = true;
  model.features = [URL_SIGN_FEATURE];
  model.profile.id = 'demo';
  model.profile.manager = 'demo';
  model.profile.baseUrl = DEMO_HUB_BASE_URL;
  const repo = new DemoRepository();
  model.repository = repo;
  model.demoRepository = repo;

  assert.equal(model.resolveHubReaderLink('/file?machine=demo-mac&path=README.md')?.kind, 'machine_file');
  const first = await model.signHubUrl('/api/v1/remote-image?path=shot.png');
  assert.equal(first.kind, 'signed');
  assert.match(first.url, /^http:\/\/127\.0\.0\.1:1\/api\/v1\/remote-image\?path=shot\.png&sig=v1\.demo\d+\.mac0$/);

  const cached = await model.signHubUrl('/api/v1/remote-image?path=shot.png');
  assert.equal(cached.kind, 'signed');
  assert.equal(cached.url, first.url);

  const fresh = await model.signHubUrl('/api/v1/remote-image?path=shot.png', true);
  assert.equal(fresh.kind, 'signed');
  assert.notEqual(fresh.url, first.url);

  model.clearSignedUrlCache();
  const afterClear = await model.signHubUrl('/api/v1/remote-image?path=shot.png');
  assert.equal(afterClear.kind, 'signed');
  assert.notEqual(afterClear.url, fresh.url);
});
