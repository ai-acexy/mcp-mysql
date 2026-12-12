import { dirname, join } from 'node:path';

// Windows 下直接用 Node 执行随附的 CLI，避免通过 shell 启动 .cmd。
export function npmCommand(name, args) {
  if (process.platform !== 'win32') return [name, args];
  const cli = join(dirname(process.execPath), 'node_modules', 'npm', 'bin', name + '-cli.js');
  return [process.execPath, [cli, ...args]];
}
