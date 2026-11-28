#!/usr/bin/env node
// Runs Go commands for apps/api-go, preferring the toolchain installed by `pnpm setup:go`.
import { spawn, spawnSync } from 'node:child_process';
import { existsSync } from 'node:fs';
import { join } from 'node:path';
import { fileURLToPath } from 'node:url';

const root = fileURLToPath(new URL('../', import.meta.url));
const app = join(root, 'apps', 'api-go');

function findGo() {
  if (process.env.GO_BIN) return process.env.GO_BIN;
  const name = process.platform === 'win32' ? 'go.exe' : 'go';
  const local = join(root, '.tools', 'go-sdk', 'bin', name);
  if (existsSync(local)) return local;
  const windowsInstall = 'C:\\Program Files\\Go\\bin\\go.exe';
  if (process.platform === 'win32' && existsSync(windowsInstall)) return windowsInstall;
  return 'go';
}

const go = findGo();
const probe = spawnSync(go, ['version'], { encoding: 'utf8', windowsHide: true });
if (probe.error || probe.status !== 0) {
  console.error('未找到 Go 工具链。请先运行 pnpm setup:go，或安装 Go 1.25+ 并确保 go 在 PATH 中。');
  process.exit(1);
}
console.log(probe.stdout.trim());

const commands = {
  run: ['run', '.'],
  test: ['test', '-count=1', './...'],
  build: ['build', '-o', join('bin', process.platform === 'win32' ? 'api.exe' : 'api'), '.'],
};

const [action = 'run', ...extra] = process.argv.slice(2);
const args = commands[action];
if (!args) {
  console.error(`未知命令 ${action}。可用命令：${Object.keys(commands).join('、')}`);
  process.exit(1);
}

const env = {
  ...process.env,
  // Keep the toolchain cache inside the workspace so no external directory is required.
  GOCACHE: process.env.GOCACHE || join(root, '.tools', 'gocache'),
  GOPATH: process.env.GOPATH || join(root, '.tools', 'gopath'),
  GOMODCACHE: process.env.GOMODCACHE || join(root, '.tools', 'gomodcache'),
  GOFLAGS: process.env.GOFLAGS || '-mod=mod',
};

const child = spawn(go, [...args, ...extra], { cwd: app, env, stdio: 'inherit', windowsHide: true });
for (const signal of ['SIGINT', 'SIGTERM']) {
  process.on(signal, () => child.kill(signal));
}
child.on('exit', code => process.exit(code ?? 1));
child.on('error', error => {
  console.error(`启动 Go 失败：${error.message}`);
  process.exit(1);
});
