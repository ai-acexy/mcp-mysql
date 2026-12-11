import { chmod, cp, mkdir, readFile, writeFile } from 'node:fs/promises';
import { spawnSync } from 'node:child_process';
import { dirname, join, resolve } from 'node:path';
import { fileURLToPath } from 'node:url';
const root = resolve(dirname(fileURLToPath(import.meta.url)), '..');
const flag = process.argv[2];
if (flag && flag !== '--only-wrapper') throw new Error('Usage: node scripts/pack.mjs [--only-wrapper]');
const wrapper = JSON.parse(await readFile(join(root, 'npm/package.json'), 'utf8'));
const dest = join(root, 'dist');
const npmRoot = join(dest, 'packages');
await mkdir(npmRoot, { recursive: true });
function run(command, args, options = {}) {
  const result = spawnSync(command, args, { stdio: 'inherit', ...options });
  if (result.error) throw result.error;
  if (result.status !== 0) throw new Error(command + ' exited with code ' + result.status);
}
async function common(out) {
  await mkdir(out, { recursive: true });
  await cp(join(root, 'README.md'), join(out, 'README.md'));
  await cp(join(root, 'LICENSE'), join(out, 'LICENSE'));
}
if (!flag) {
  run('go', ['mod', 'verify'], { cwd: root });
  for (const [name, version] of Object.entries(wrapper.optionalDependencies)) {
    const target = name.slice('@acexy/mysql-mcp-'.length);
    if (version !== wrapper.version) throw new Error('version drift: ' + name);
    const [os, cpu] = target.split('-');
    const out = join(npmRoot, target);
    const bin = join(out, 'bin/mysql-mcp');
    await common(out);
    await mkdir(dirname(bin), { recursive: true });
    run('go', ['build', '-mod=readonly', '-trimpath', '-ldflags', '-s -w -X main.version=' + version,
      '-o', bin, './cmd/mysql-mcp'], {
      cwd: root, env: { ...process.env, GOOS: os, GOARCH: cpu === 'x64' ? 'amd64' : cpu, CGO_ENABLED: '0' }
    });
    await chmod(bin, 0o755);
    await writeFile(join(out, 'package.json'), JSON.stringify({
      name, version, os: [os], cpu: [cpu], description: 'mysql-mcp native binary for ' + target,
      license: wrapper.license, files: ['bin/mysql-mcp', 'LICENSE', 'README.md'],
      repository: wrapper.repository, publishConfig: wrapper.publishConfig
    }, null, 2) + '\n');
    run('npm', ['pack', '--ignore-scripts', '--pack-destination', dest], { cwd: out });
  }
}
const npm = join(npmRoot, 'wrapper');
await common(npm);
await cp(join(root, 'npm/bin.cjs'), join(npm, 'bin.cjs'));
await chmod(join(npm, 'bin.cjs'), 0o755);
await writeFile(join(npm, 'package.json'), JSON.stringify(wrapper, null, 2) + '\n');
run('npm', ['pack', '--ignore-scripts', '--pack-destination', dest], { cwd: npm });
