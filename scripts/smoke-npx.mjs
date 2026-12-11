import assert from 'node:assert/strict';
import { spawn } from 'node:child_process';
import { createHash } from 'node:crypto';
import { createServer } from 'node:http';
import { chmod, cp, mkdtemp, mkdir, readFile, rm, writeFile } from 'node:fs/promises';
import { tmpdir } from 'node:os';
import { dirname, join, resolve } from 'node:path';
import { fileURLToPath } from 'node:url';

const root = resolve(dirname(fileURLToPath(import.meta.url)), '..');
const target = process.platform + '-' + process.arch;
const wrapper = JSON.parse(await readFile(join(root,'npm/package.json'), 'utf8'));
const version = wrapper.version;
const platform = '@acexy/mysql-mcp-' + target;
assert(wrapper.optionalDependencies[platform], 'unsupported smoke test platform: ' + target);
const real = process.argv[2] === '--real';
assert(!process.argv[2] || real, 'Usage: node scripts/smoke-npx.mjs [--real]');
const temp = await mkdtemp(join(tmpdir(), 'mysql-mcp-smoke-'));
const packages = new Map();
const tarballs = new Map();
const registry = createServer((req, res) => {
  const path = decodeURIComponent(new URL(req.url, 'http://localhost').pathname);
  if (tarballs.has(path)) {
    res.setHeader('content-type', 'application/octet-stream');
    return res.end(tarballs.get(path));
  }
  const pack = packages.get(path.slice(1));
  if (!pack) {
    res.statusCode = 404;
    return res.end('{}');
  }
  res.setHeader('content-type', 'application/json');
  res.end(JSON.stringify(pack));
});
function command(file, args, cwd, env, input) {
  return new Promise((ok, fail) => {
    const child = spawn(file, args, { cwd, env, stdio: ['pipe', 'pipe', 'pipe'], signal: AbortSignal.timeout(60_000) });
    let out = '', err = '';
    child.stdout.setEncoding('utf8').on('data', s => { out += s; });
    child.stderr.setEncoding('utf8').on('data', s => { err += s; });
    child.stdin.on('error', () => {});
    child.stdin.end(input);
    child.on('error', fail);
    child.on('close', (code) => ok({ code, out, err }));
  });
}

try {
  await new Promise((ok, fail) => {
    registry.once('error', fail);
    registry.listen(0, '127.0.0.1', ok);
  });
  const url = 'http://127.0.0.1:' + registry.address().port;
  const env = {
    PATH: process.env.PATH,
    HOME: temp,
    NO_PROXY: '127.0.0.1,localhost',
    no_proxy: '127.0.0.1,localhost',
    npm_config_userconfig: join(temp, 'no-user-config'),
    npm_config_globalconfig: join(temp, 'no-global-config'),
    npm_config_cache: join(temp, 'cache'),
    npm_config_registry: url,
    npm_config_audit: 'false',
    npm_config_fund: 'false',
    npm_config_update_notifier: 'false',
    npm_config_fetch_retries: '0'
  };
  const cwd = join(temp, 'consumer');
  await mkdir(cwd);
  const wrapDir = join(temp, 'wrapper');
  const platformDir = join(temp, target);
  await mkdir(wrapDir);
  await mkdir(join(platformDir, 'bin'), { recursive: true });
  await cp(join(root, 'npm/bin.cjs'), join(wrapDir, 'bin.cjs'));
  await writeFile(join(wrapDir, 'package.json'), JSON.stringify(wrapper));
  const platformPkg = {
    name: platform, version, os: [process.platform], cpu: [process.arch],
    files: ['bin/mysql-mcp']
  };
  await writeFile(join(platformDir, 'package.json'), JSON.stringify(platformPkg));
  const bin = join(platformDir, 'bin/mysql-mcp');
  if (real) {
    await cp(join(root, 'dist/packages', target, 'bin/mysql-mcp'), bin);
  } else {
    // Test double checks the npm command wiring, stdio passthrough and exit status.
    // It never leaves this temp directory and is not a release artifact.
    await writeFile(bin, '#!/bin/sh\nif [ "$1" = "--version" ]; then echo "mysql-mcp fixture 0.1.0"; elif [ "$1" = "--fail" ]; then echo transparent-failure >&2; exit 42; else cat; fi\n');
  }
  await chmod(bin, 0o755);
  for (const [manifest, dir] of [[wrapper, wrapDir], [platformPkg, platformDir]]) {
    const result = await command('npm', ['pack', '--json', '--ignore-scripts', '--pack-destination', temp], dir, env);
    assert.equal(result.code, 0, result.err);
    const [{ filename }] = JSON.parse(result.out);
    const buffer = await readFile(join(temp, filename));
    const pathname = '/tarballs/' + filename;
    tarballs.set(pathname, buffer);
    packages.set(manifest.name, {
      name: manifest.name, 'dist-tags': { latest: version },
      versions: { [version]: { ...manifest, dist: {
        tarball: url + pathname,
        integrity: 'sha512-' + createHash('sha512').update(buffer).digest('base64'),
        shasum: createHash('sha1').update(buffer).digest('hex')
      } } }
    });
  }
  const base = ['-y', wrapper.name + '@' + version];
  const versionCheck = await command('npx', [...base, '--version'], cwd, env);
  assert.equal(versionCheck.code, 0, versionCheck.err);
  assert.equal(versionCheck.out.trim(), real ? 'mysql-mcp 0.1.0' : 'mysql-mcp fixture 0.1.0');
  if (!real) {
    const failure = await command('npx', [...base, '--fail'], cwd, env);
    assert.equal(failure.code, 42, failure.err);
    assert.equal(failure.out, '');
    assert.match(failure.err, /transparent-failure/);
    const stream = await command('npx', base, cwd, env, '{"test":"stdio"}\n');
    assert.equal(stream.code, 0, stream.err);
    assert.equal(stream.out, '{"test":"stdio"}\n');
  }
  console.log('PASS: npx -y ' + wrapper.name + '@' + version + ' on ' + target +
    ' via isolated registry (' + (real ? 'Go binary version' : 'launcher fixture, not the Go server') + ')');
} finally {
  registry.close();
  await rm(temp, { recursive: true, force: true });
}
