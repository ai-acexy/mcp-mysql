import assert from 'node:assert/strict';
import { execFileSync } from 'node:child_process';
import { createHash } from 'node:crypto';
import { readFileSync, writeFileSync } from 'node:fs';
import { npmCommand } from './npm-command.mjs';

// A manual rehearsal may use a version that already exists on npm.
const archivesOnly = process.argv[2] === '--archives-only';
assert(process.argv.length <= 3, 'Usage: node scripts/check-release.mjs [vX.Y.Z | --archives-only]');
const pkg = JSON.parse(readFileSync('npm/package.json', 'utf8'));
const { name, version, optionalDependencies } = pkg;
assert.equal(name, '@acexy/mysql-mcp');
assert.match(version, /^\d+\.\d+\.\d+$/);
if (!archivesOnly && process.argv[2] !== undefined) assert.equal(process.argv[2], 'v' + version, 'tag differs from package version');
const targets = ['darwin-arm64', 'darwin-x64', 'linux-arm64', 'linux-x64', 'win32-x64'];
assert.deepEqual(Object.keys(optionalDependencies).sort(), targets.map(t => name + '-' + t));
const registry = 'https://registry.npmjs.org/';
const sums = [];
for (const target of [...targets, 'wrapper']) {
  const wrapper = target === 'wrapper';
  const id = wrapper ? name : name + '-' + target;
  if (!wrapper) assert.equal(optionalDependencies[id], version);
  const file = './dist/' + id.slice(1).replace('/', '-') + '-' + version + '.tgz';
  const extract = path => execFileSync('tar', ['-xOzf', file, 'package/' + path], { encoding: 'utf8' });
  const manifest = JSON.parse(extract('package.json'));
  assert.equal(manifest.name, id);
  assert.equal(manifest.version, version);
  assert.equal(manifest.repository.url, 'git+https://github.com/ai-acexy/mcp-mysql.git');
  assert.deepEqual(manifest.publishConfig, { access: 'public', registry });
  assert.equal(manifest.scripts, undefined);
  if (wrapper) {
    assert.deepEqual(manifest, pkg);
    assert.equal(extract('bin.cjs'), readFileSync('npm/bin.cjs', 'utf8'));
  } else {
    const [os, cpu] = target.split('-');
    assert.deepEqual(manifest.os, [os]);
    assert.deepEqual(manifest.cpu, [cpu]);
  }
  const readme = extract('README.md');
  assert.match(readme, /npx -y @acexy\/mysql-mcp/);
  assert.doesNotMatch(readme, /go build|(?:href="|\]\()(?:README_zh|asserts\/|LICENSE)/);
  if (wrapper) {
    const base = pkg.homepage.split('#')[0] + '/blob/main/';
    for (const text of ['README_zh.md', 'asserts/configuration.md', 'asserts/agent-setup.md']) {
      assert(readme.includes(base + text), 'missing documentation link: ' + text);
    }
    for (const text of ['MCP_MYSQL_CONFIG_YAML', 'list_database_profiles', 'sql_execute', 'reload_database']) {
      assert(readme.includes(text), 'missing launcher instructions: ' + text);
    }
    assert.doesNotMatch(readme, /not yet published/);
  } else {
    assert(readme.startsWith('# ' + id + '\n'));
    assert(readme.includes('`' + target + '`'));
    assert(readme.includes('](https://www.npmjs.com/package/' + name + ')'));
    assert.match(readme, /automatically as an optional dependency/);
    assert.doesNotMatch(readme, /MCP_MYSQL_|## Highlights/);
  }
  const args = archivesOnly ? ['pack', file, '--offline'] : ['publish', file, '--access=public', '--registry=' + registry];
  const report = JSON.parse(execFileSync(...npmCommand('npm', [...args, '--dry-run', '--ignore-scripts', '--json']),
    { encoding: 'utf8' }));
  // pack reports an array. publish may group results by package name.
  const result = archivesOnly ? report[0] : report[id] ?? report;
  assert.equal(result.id, id + '@' + version);
  const bin = wrapper ? 'bin.cjs' : target === 'win32-x64' ? 'bin/mysql-mcp.exe' : 'bin/mysql-mcp';
  assert.deepEqual(result.files.map(f => f.path).sort(), [bin, 'LICENSE', 'README.md', 'package.json'].sort());
  assert(result.files.find(f => f.path === bin).mode & 0o111);
  const bytes = readFileSync(file);
  assert.equal(result.integrity, 'sha512-' + createHash('sha512').update(bytes).digest('base64'));
  sums.push(createHash('sha256').update(bytes).digest('hex') + '  ' + file);
  console.log('Checked', id, version, bytes.length);
}
writeFileSync('dist/SHA256SUMS', sums.join('\n') + '\n');
