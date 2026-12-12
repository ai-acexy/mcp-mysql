import assert from 'node:assert/strict';
import { spawn } from 'node:child_process';
import { createHash } from 'node:crypto';
import { createServer } from 'node:http';
import { chmod, cp, mkdtemp, mkdir, readdir, readFile, rm, writeFile } from 'node:fs/promises';
import { tmpdir } from 'node:os';
import { dirname, join, resolve } from 'node:path';
import { fileURLToPath } from 'node:url';
import { npmCommand } from './npm-command.mjs';

const root = resolve(dirname(fileURLToPath(import.meta.url)), '..');
const target = process.platform + '-' + process.arch;
const wrapper = JSON.parse(await readFile(join(root,'npm/package.json'), 'utf8'));
const version = wrapper.version;
const platform = wrapper.name + '-' + target;
assert(wrapper.optionalDependencies[platform], 'unsupported smoke test platform: ' + target);
const windows = process.platform === 'win32';
const real = process.argv[2] === '--real' || windows;
assert(!process.argv[2] || process.argv[2] === '--real', 'Usage: node scripts/smoke-npx.mjs [--real]');
const temp = await mkdtemp(join(tmpdir(), 'mysql-mcp-smoke-'));
const packages = new Map();
const tarballs = new Map();
const fetched = new Set();
const registry = createServer((req, res) => {
  const path = decodeURIComponent(new URL(req.url, 'http://localhost').pathname);
  if (tarballs.has(path)) {
    fetched.add(path);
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
    const child = spawn(...npmCommand(file, args), { cwd, env, stdio: ['pipe', 'pipe', 'pipe'], signal: AbortSignal.timeout(60_000) });
    let out = '', err = '';
    child.stdout.setEncoding('utf8').on('data', s => { out += s; });
    child.stderr.setEncoding('utf8').on('data', s => { err += s; });
    child.stdin.on('error', () => {});
    child.stdin.end(input);
    child.on('error', fail);
    child.on('close', (code) => ok({ code, out, err }));
  });
}

// 在临时项目中验证安装结果，防止 npx 复用上一次同版本的启动器。
async function installFor(cwd, env, selection, flags = []) {
  fetched.clear();
  await mkdir(cwd);
  await writeFile(join(cwd, 'package.json'), '{"private":true}');
  const install = await command('npm', ['install', '--ignore-scripts', '--no-save', '--no-package-lock',
    ...flags, wrapper.name + '@' + version], cwd, env);
  assert.equal(install.code, 0, install.err);
  const expected = [wrapper.name, wrapper.name + '-' + selection];
  // 共享缓存命中时可能没有下载请求，仍需核对实际安装的包。
  for (const path of fetched) {
    assert(expected.some(name => path === '/tarballs/' + name.slice(1).replace('/', '-') + '-' + version + '.tgz'),
      'unexpected tarball: ' + path);
  }
  const installed = await readdir(join(cwd, 'node_modules', '@acexy'));
  assert.deepEqual(installed.sort(), expected.map(name => name.split('/')[1]));
  console.log('Installed:', installed.join(', '), 'Fetched tarballs:', [...fetched].join(', ') || 'cache hit');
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
    ...(process.env.npm_config_cache && { npm_config_cache: process.env.npm_config_cache }),
    ...(windows && { SystemRoot: process.env.SystemRoot, ComSpec: process.env.ComSpec,
      PATHEXT: process.env.PATHEXT, TEMP: temp, TMP: temp, USERPROFILE: temp }),
    npm_config_registry: url,
    npm_config_audit: 'false',
    npm_config_fund: 'false',
    npm_config_update_notifier: 'false',
    npm_config_fetch_retries: '0'
  };
  const cwd = join(temp, 'consumer');
  const artifacts = [];
  if (real) {
    // 使用最终 tarball，让 npm 根据每个包声明的 os 和 cpu 选择二进制。
    for (const dir of ['wrapper', ...Object.keys(wrapper.optionalDependencies).map(name => name.slice(wrapper.name.length + 1))]) {
      const manifest = JSON.parse(await readFile(join(root, 'dist/packages', dir, 'package.json'), 'utf8'));
      assert.equal(manifest.version, version);
      const filename = manifest.name.slice(1).replace('/', '-') + '-' + version + '.tgz';
      artifacts.push([manifest, filename, join(root, 'dist', filename)]);
    }
  } else {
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
    await writeFile(bin, `#!/bin/sh
if [ "$1" = "--version" ]; then echo "mysql-mcp fixture ${version}"; elif [ "$1" = "--fail" ]; then echo transparent-failure >&2; exit 42; else cat; fi
`);
    await chmod(bin, 0o755);
    for (const [manifest, dir] of [[wrapper, wrapDir], [platformPkg, platformDir]]) {
      const result = await command('npm', ['pack', '--json', '--ignore-scripts', '--pack-destination', temp], dir, env);
      assert.equal(result.code, 0, result.err);
      const [{ filename }] = JSON.parse(result.out);
      artifacts.push([manifest, filename, join(temp, filename)]);
    }
  }
  for (const [manifest, filename, file] of artifacts) {
    const buffer = await readFile(file);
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
  await installFor(cwd, env, target);
  if (real && !windows) {
    await installFor(join(temp, 'windows'), env, 'win32-x64', ['--os=win32', '--cpu=x64']);
  }
  const base = ['--no-install', wrapper.name + '@' + version];
  const versionCheck = await command('npx', [...base, '--version'], cwd, env);
  assert.equal(versionCheck.code, 0, versionCheck.err);
  assert.equal(versionCheck.out.trim(), real ? 'mysql-mcp ' + version : 'mysql-mcp fixture ' + version);
  if (!real) {
    const failure = await command('npx', [...base, '--fail'], cwd, env);
    assert.equal(failure.code, 42, failure.err);
    assert.equal(failure.out, '');
    assert.match(failure.err, /transparent-failure/);
    const stream = await command('npx', base, cwd, env, '{"test":"stdio"}\n');
    assert.equal(stream.code, 0, stream.err);
    assert.equal(stream.out, '{"test":"stdio"}\n');
  }
  console.log('PASS: npx ' + wrapper.name + '@' + version + ' on ' + target +
    ' via isolated registry (' + (real ? 'Go binary version' : 'launcher fixture, not the Go server') + ')');
} finally {
  registry.close();
  await rm(temp, { recursive: true, force: true });
}
