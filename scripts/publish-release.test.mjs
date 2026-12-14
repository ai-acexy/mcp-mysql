import assert from 'node:assert/strict';
import { spawnSync } from 'node:child_process';
import { createHash } from 'node:crypto';
import { readFileSync } from 'node:fs';
import test from 'node:test';
import { inspect, publish, readArchives } from './publish-release.mjs';

const manifest = JSON.parse(readFileSync('npm/package.json', 'utf8'));
const version = '1.10.0';
const ids = [...Object.keys(manifest.optionalDependencies).sort(), manifest.name];
const files = new Map();
const sums = ids.map(id => {
  const file = './dist/' + id.slice(1).replace('/', '-') + '-' + version + '.tgz';
  const bytes = Buffer.from(id);
  files.set(file, bytes);
  return createHash('sha256').update(bytes).digest('hex') + '  ' + file;
});
files.set('npm/package.json', JSON.stringify({
  name: manifest.name, version, optionalDependencies: Object.fromEntries(ids.slice(0, -1).map(id => [id, version]))
}));
files.set('dist/SHA256SUMS', sums.join('\n') + '\n');
const read = file => files.get(file);
const archives = readArchives('v' + version, read);

test('the command refuses an unprotected tag before invoking npm', () => {
  const result = spawnSync(process.execPath, ['scripts/publish-release.mjs'], {
    encoding: 'utf8',
    env: {
      GITHUB_REPOSITORY: 'ai-acexy/mcp-mysql', GITHUB_EVENT_NAME: 'push',
      GITHUB_REF_TYPE: 'tag', GITHUB_REF_PROTECTED: 'false'
    }
  });
  assert.equal(result.status, 1);
  assert.match(result.stderr, /false.*true/s);
});

test('requires the tag, six ordered checksums and matching bytes', () => {
  assert.deepEqual(archives.map(a => a.id), ids);
  assert.throws(() => readArchives('v1.1.0', read));
  for (const bad of [sums.slice(1), sums.toReversed()]) {
    assert.throws(() => readArchives('v' + version, file => file === 'dist/SHA256SUMS' ? bad.join('\n') : read(file)));
  }
  assert.throws(() => readArchives('v' + version, file => file.endsWith('.tgz') ? Buffer.from('changed') : read(file)));
});

test('checks latest, integrity and downloaded bytes before accepting an existing release', async () => {
  const pkg = archives[0];
  const dist = { integrity: pkg.integrity, tarball: 'https://registry.npmjs.org/test.tgz' };
  const meta = { name: pkg.id, 'dist-tags': {latest: '1.9.0'}, versions: {} };
  let bytes = read(pkg.file);
  const request = async url => url === dist.tarball ? new Response(bytes) : Response.json(meta);
  assert.equal(await inspect(pkg, request), 'missing');
  meta.versions[version] = { dist };
  assert.equal(await inspect(pkg, request), 'pending');
  meta['dist-tags'].latest = version;
  assert.equal(await inspect(pkg, async url => url === dist.tarball ? null : request(url)), 'pending');
  assert.equal(await inspect(pkg, request), 'ready');
  bytes = Buffer.from('corrupt');
  await assert.rejects(inspect(pkg, request), /Downloaded bytes/);
  dist.integrity = 'invalid';
  await assert.rejects(inspect(pkg, request), /integrity mismatch/);
  meta['dist-tags'].latest = '1.11.0';
  await assert.rejects(inspect(pkg, request), /downgrade/);
});

test('partial recovery skips existing packages and waits for all platforms before the launcher', async () => {
  const sent = [];
  const ready = new Set(archives.slice(0, 2));
  const scanning = new Set([archives[2]]);
  await publish(archives, {
    check: async p => ready.has(p) ? 'ready' : scanning.has(p) ? 'pending' : 'missing',
    send: async p => {
      if (p.id === manifest.name) assert.equal(ready.size, 5);
      sent.push(p.id);
      scanning.add(p);
    },
    wait: async () => {
      for (const p of scanning) ready.add(p);
      scanning.clear();
    }
  });
  assert.deepEqual(sent, ids.slice(3));
  assert.equal(ready.size, 6);
});

test('a preflight failure on the launcher stops every upload', async () => {
  let uploads = 0;
  await assert.rejects(publish(archives, {
    check: async p => { if (p.id === manifest.name) throw new Error('registry unavailable'); return 'missing'; },
    send: async () => { uploads++; }
  }), /registry unavailable/);
  assert.equal(uploads, 0);
});

test('an ambiguous upload error stops the batch without retry', async () => {
  let uploads = 0;
  await assert.rejects(publish(archives, {
    check: async () => 'missing',
    send: async () => { uploads++; throw new Error('lost reply'); }
  }), /lost reply/);
  assert.equal(uploads, 1);
});
