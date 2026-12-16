import assert from 'node:assert/strict';
import { execFileSync } from 'node:child_process';
import { createHash } from 'node:crypto';
import { readFileSync } from 'node:fs';
import { setTimeout as sleep } from 'node:timers/promises';

const registry = 'https://registry.npmjs.org/';
const stable = /^(0|[1-9]\d*)\.(0|[1-9]\d*)\.(0|[1-9]\d*)$/;
const hash = (algorithm, data, encoding) => createHash(algorithm).update(data).digest(encoding);

function compare(a, b) {
  assert.match(a, stable);
  assert.match(b, stable);
  const right = b.split('.');
  for (const [i, n] of a.split('.').entries()) {
    const diff = Number(n) - Number(right[i]);
    if (diff) return diff;
  }
  return 0;
}

// Accept only the six expected archive paths in order. The manifest cannot select arbitrary local files.
export function readArchives(tag, read = readFileSync) {
  const { name, version, optionalDependencies } = JSON.parse(read('npm/package.json', 'utf8'));
  assert.equal(name, '@acexy/mysql-mcp');
  assert.match(version, stable);
  assert.equal(tag, 'v' + version);
  const platforms = Object.keys(optionalDependencies).sort();
  assert.equal(platforms.length, 5);
  for (const id of platforms) {
    assert.match(id, /^@acexy\/mysql-mcp-(darwin|linux|win32)-(arm64|x64)$/);
    assert.equal(optionalDependencies[id], version);
  }
  const lines = read('dist/SHA256SUMS', 'utf8').trimEnd().split('\n');
  assert.equal(lines.length, 6);
  return [...platforms, name].map((id, index) => {
    const file = './dist/' + id.slice(1).replace('/', '-') + '-' + version + '.tgz';
    const bytes = read(file);
    const sha256 = hash('sha256', bytes, 'hex');
    assert.equal(lines[index], sha256 + '  ' + file);
    return { id, file, version, sha256, integrity: 'sha512-' + hash('sha512', bytes, 'base64') };
  });
}

async function get(url, archive = false) {
  const res = await fetch(url, { redirect: 'error', signal: AbortSignal.timeout(30_000) });
  if (archive && res.status === 404) return null;
  if (!res.ok) throw new Error('Registry HTTP ' + res.status + ' for ' + url);
  return res;
}

// All six packages already exist. Treat a version as unpublished only after a successful metadata lookup omits it.
export async function inspect(pkg, request = get) {
  const { id, version, integrity, sha256 } = pkg;
  const meta = await (await request(registry + id.replace('/', '%2f'))).json();
  assert.equal(meta.name, id);
  const latest = meta['dist-tags'].latest;
  assert(compare(latest, version) <= 0, 'Refusing to downgrade ' + id);
  const entry = meta.versions[version];
  if (!entry) {
    assert.notEqual(latest, version, 'Inconsistent registry metadata for ' + id);
    return 'missing';
  }
  assert.equal(entry.dist.integrity, integrity, 'Published integrity mismatch for ' + id);
  if (latest !== version) return 'pending';
  const url = new URL(entry.dist.tarball);
  assert.equal(url.origin, new URL(registry).origin);
  const archive = await request(url.href, true);
  if (!archive) return 'pending';
  const bytes = await archive.arrayBuffer();
  assert.equal(hash('sha256', Buffer.from(bytes), 'hex'), sha256, 'Downloaded bytes differ for ' + id);
  return 'ready';
}

function upload(pkg) {
  assert.equal(hash('sha256', readFileSync(pkg.file), 'hex'), pkg.sha256);
  execFileSync('npm', ['publish', pkg.file, '--access=public', '--ignore-scripts',
    '--tag=latest', '--registry=' + registry], { stdio: 'inherit', timeout: 180_000 });
}

export async function publish(archives, { check = inspect, send = upload, wait = sleep } = {}) {
  // Check all six packages before publishing anything so a version conflict stops the entire batch.
  const states = new Map();
  for (const pkg of archives) states.set(pkg, await check(pkg));
  for (const batch of [archives.slice(0, -1), archives.slice(-1)]) {
    const pending = new Set();
    for (const pkg of batch) {
      const state = states.get(pkg);
      console.log(pkg.id, pkg.version, state);
      if (state === 'ready') continue;
      if (state === 'missing') await send(pkg);
      pending.add(pkg);
    }
    // Poll without writing during scanning. Publish the launcher only after all platform downloads match their digests.
    const deadline = Date.now() + 20 * 60_000;
    while (pending.size) {
      for (const pkg of pending) {
        if (await check(pkg) === 'ready') pending.delete(pkg);
      }
      if (!pending.size) break;
      if (Date.now() >= deadline) throw new Error('Registry verification timed out');
      await wait(25_000);
    }
  }
}

if (import.meta.main) {
  assert.equal(process.env.GITHUB_REPOSITORY, 'ai-acexy/mcp-mysql');
  assert.equal(process.env.GITHUB_EVENT_NAME, 'push');
  assert.equal(process.env.GITHUB_REF_TYPE, 'tag');
  assert.equal(process.env.GITHUB_REF_PROTECTED, 'true');
  assert(process.env.ACTIONS_ID_TOKEN_REQUEST_URL, 'OIDC permission required');
  assert(compare(execFileSync('npm', ['--version'], { encoding: 'utf8' }).trim(), '11.5.1') >= 0);
  await publish(readArchives(process.env.GITHUB_REF_NAME));
}
