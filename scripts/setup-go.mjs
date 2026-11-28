#!/usr/bin/env node
// Installs the official Go toolchain into .tools/go-sdk (Linux and macOS).
import { createHash } from 'node:crypto';
import { access, chmod, mkdir, rename, rm, writeFile } from 'node:fs/promises';
import { execFile } from 'node:child_process';
import { fileURLToPath } from 'node:url';
import { promisify } from 'node:util';

const run = promisify(execFile);
const directory = fileURLToPath(new URL('../.tools/', import.meta.url));
const target = `${directory}go-sdk`;
const goBinary = `${target}/bin/go`;

try {
  const current = await run(goBinary, ['version']);
  console.log(`已安装 ${current.stdout.trim()}（.tools/go-sdk），如需更新请先删除该目录。`);
  process.exit(0);
} catch {
  // Not installed yet; continue.
}

if (!['linux', 'darwin'].includes(process.platform)) {
  throw new Error('自动安装目前支持 Linux 和 macOS；Windows 请从 https://go.dev/dl/ 安装 Go 1.25+ 并确保 go 在 PATH 中。');
}
const arch = { x64: 'amd64', arm64: 'arm64' }[process.arch];
if (!arch) throw new Error(`自动安装暂不支持 ${process.arch} 架构，请从 https://go.dev/dl/ 手动安装。`);

async function get(url) {
  const response = await fetch(url, {
    headers: { 'User-Agent': 'video-notes-demo-setup', Accept: 'application/vnd.github+json' },
    signal: AbortSignal.timeout(300000),
  });
  if (!response.ok) throw new Error(`下载失败 HTTP ${response.status}，可从 https://go.dev/dl/ 手动安装。`);
  return response;
}

console.log('正在查询 Go 最新稳定版…');
const releases = await (await get('https://go.dev/dl/?mode=json')).json();
const release = releases[0];
const file = release?.files?.find(item => item.os === process.platform && item.arch === arch && item.kind === 'archive');
if (!file || !/^[a-f0-9]{64}$/i.test(file.sha256 || '')) {
  throw new Error('无法解析官方 Go 发布信息，请从 https://go.dev/dl/ 手动安装。');
}
console.log(`正在安装 ${release.version}（${file.filename}，约 ${Math.round(file.size / 1024 / 1024)} MB）…`);

await mkdir(directory, { recursive: true });
const archive = `${directory}${file.filename}`;
const bytes = Buffer.from(await (await get(`https://go.dev/dl/${file.filename}`)).arrayBuffer());
if (createHash('sha256').update(bytes).digest('hex') !== file.sha256.toLowerCase()) {
  throw new Error('Go 工具链 SHA256 校验失败，未安装。');
}
await writeFile(archive, bytes);

const staging = `${directory}go-staging`;
await rm(staging, { recursive: true, force: true });
await mkdir(staging, { recursive: true });
try {
  await run('tar', ['-C', staging, '-xzf', archive], { timeout: 300000 });
  await chmod(`${staging}/go/bin/go`, 0o755);
  await rm(target, { recursive: true, force: true });
  await rename(`${staging}/go`, target);
} finally {
  await rm(archive, { force: true });
  await rm(staging, { recursive: true, force: true });
}

const installed = await run(goBinary, ['version']);
await access(goBinary);
console.log(`${installed.stdout.trim()} 已安装到 .tools/go-sdk。`);
