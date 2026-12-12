#!/usr/bin/env node
'use strict';
const { spawn } = require('node:child_process');
const { constants } = require('node:os');
const path = require('node:path');
const pkg = require('./package.json');
const target = process.platform + '-' + process.arch;
const platforms = Object.keys(pkg.optionalDependencies).map(name => name.slice((pkg.name + '-').length));
if (!platforms.includes(target)) {
  console.error('mysql-mcp: unsupported platform ' + target + '; supported: ' + platforms.join(', '));
  process.exit(1);
}
const platformPkg = pkg.name + '-' + target;
let binary;
try {
  const manifest = require.resolve(platformPkg + '/package.json');
  if (require(manifest).version !== pkg.version) throw new Error('platform package version mismatch');
  binary = path.join(path.dirname(manifest), 'bin', process.platform === 'win32' ? 'mysql-mcp.exe' : 'mysql-mcp');
} catch (error) {
  console.error('mysql-mcp: cannot load ' + platformPkg + '@' + pkg.version +
    '; make sure npm is not omitting optional dependencies (' + error.message + ')');
  process.exit(1);
}
const child = spawn(binary, process.argv.slice(2), { stdio: 'inherit' });
for (const name of ['SIGINT', 'SIGTERM']) {
  process.on(name, () => { if (child.exitCode === null && child.signalCode === null) child.kill(name); });
}
child.on('error', (error) => {
  console.error('mysql-mcp: failed to start the binary: ' + error.message);
  process.exitCode = 1;
});
child.on('exit', (code, signal) => {
  process.exitCode = code ?? (128 + (constants.signals[signal] ?? 0));
});
