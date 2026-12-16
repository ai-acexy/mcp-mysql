import { chmod, cp, mkdir, readFile, writeFile } from 'node:fs/promises';
import { spawnSync } from 'node:child_process';
import { dirname, join, resolve } from 'node:path';
import { fileURLToPath } from 'node:url';
import { npmCommand } from './npm-command.mjs';
const root = resolve(dirname(fileURLToPath(import.meta.url)), '..');
const flag = process.argv[2];
if (flag && flag !== '--only-wrapper') throw new Error('Usage: node scripts/pack.mjs [--only-wrapper]');
const wrapper = JSON.parse(await readFile(join(root, 'npm/package.json'), 'utf8'));
// Expand relative links only in the npm copy to preserve local repository navigation.
const base = wrapper.homepage.split('#')[0] + '/blob/main/';
const readme = (await readFile(join(root, 'README.md'), 'utf8'))
  .replace(/(href="|\]\()(?=README_zh\.md|asserts\/|LICENSE\))/g, '$1' + base);
const dest = join(root, 'dist');
const npmRoot = join(dest, 'packages');
await mkdir(npmRoot, { recursive: true });
function run(command, args, options = {}) {
  const result = spawnSync(command, args, { stdio: 'inherit', ...options });
  if (result.error) throw result.error;
  if (result.status !== 0) throw new Error(command + ' exited with code ' + result.status);
}
function nativeReadme(name, target) {
  return [
    '# ' + name,
    'Native binary for **MySQL MCP Server** on `' + target + '`.',
    'npm installs this package automatically as an optional dependency of ' +
      '[@acexy/mysql-mcp](https://www.npmjs.com/package/@acexy/mysql-mcp). ' +
      'You do not need to install it directly.',
    '## Getting started',
    '```sh\nnpx -y @acexy/mysql-mcp\n```',
    'See the [main package](https://www.npmjs.com/package/@acexy/mysql-mcp) ' +
      'for installation, configuration and usage, or visit the [GitHub repository](' +
      wrapper.homepage.split('#')[0] + ').'
  ].join('\n\n') + '\n';
}

async function common(out, documentation) {
  await mkdir(out, { recursive: true });
  await writeFile(join(out, 'README.md'), documentation);
  await cp(join(root, 'LICENSE'), join(out, 'LICENSE'));
}
if (!flag) {
  run('go', ['mod', 'verify'], { cwd: root });
  for (const [name, version] of Object.entries(wrapper.optionalDependencies)) {
    const target = name.slice('@acexy/mysql-mcp-'.length);
    if (version !== wrapper.version) throw new Error('version drift: ' + name);
    const [os, cpu] = target.split('-');
    const out = join(npmRoot, target);
    const executable = os === 'win32' ? 'bin/mysql-mcp.exe' : 'bin/mysql-mcp';
    const bin = join(out, executable);
    await common(out, nativeReadme(name, target));
    await mkdir(dirname(bin), { recursive: true });
    run('go', ['build', '-mod=readonly', '-trimpath', '-ldflags', '-s -w -X main.version=' + version,
      '-o', bin, './cmd/mysql-mcp'], {
      cwd: root, env: { ...process.env, GOOS: os === 'win32' ? 'windows' : os, GOARCH: cpu === 'x64' ? 'amd64' : cpu, CGO_ENABLED: '0' }
    });
    await chmod(bin, 0o755);
    await writeFile(join(out, 'package.json'), JSON.stringify({
      name, version, os: [os], cpu: [cpu], description: 'mysql-mcp native binary for ' + target,
      license: wrapper.license, files: [executable, 'LICENSE', 'README.md'],
      author: wrapper.author, homepage: wrapper.homepage, bugs: wrapper.bugs,
      repository: wrapper.repository, publishConfig: wrapper.publishConfig
    }, null, 2) + '\n');
    run(...npmCommand('npm', ['pack', '--ignore-scripts', '--pack-destination', dest]), { cwd: out });
  }
}
const npm = join(npmRoot, 'wrapper');
await common(npm, readme);
await cp(join(root, 'npm/bin.cjs'), join(npm, 'bin.cjs'));
await chmod(join(npm, 'bin.cjs'), 0o755);
await writeFile(join(npm, 'package.json'), JSON.stringify(wrapper, null, 2) + '\n');
run(...npmCommand('npm', ['pack', '--ignore-scripts', '--pack-destination', dest]), { cwd: npm });
