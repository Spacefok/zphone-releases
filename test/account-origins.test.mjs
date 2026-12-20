import test from 'node:test';
import assert from 'node:assert/strict';
import {readFile} from 'node:fs/promises';
import {accessEndpoints} from '../shared/account-policy.mjs';

test('Windows and Android ship the same three independent account gateways', async () => {
  const load = async file => JSON.parse(await readFile(new URL(file, import.meta.url), 'utf8'));
  const desktop = await load('../updates.json');
  const android = await load('../android/app/src/main/assets/updates.json');
  assert.deepEqual(desktop.auth, android.auth);
  const endpoints = accessEndpoints(desktop.auth);
  assert.equal(desktop.auth.baseUrl, endpoints[0]);
  assert.deepEqual(endpoints, [
    'https://191-217-226-76.sslip.io:12443',
    'https://83-217-222-47.sslip.io:12443',
    'https://185-198-235-43.sslip.io:12443',
  ]);
});
