import { dirname, join } from 'node:path';

// Run the bundled CLI through Node on Windows to avoid launching a .cmd file through the shell.
export function npmCommand(name, args) {
  if (process.platform !== 'win32') return [name, args];
  const cli = join(dirname(process.execPath), 'node_modules', 'npm', 'bin', name + '-cli.js');
  return [process.execPath, [cli, ...args]];
}
