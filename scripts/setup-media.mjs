import { createHash } from 'node:crypto';
import { access, mkdir, writeFile, rename, chmod } from 'node:fs/promises';
import { fileURLToPath } from 'node:url';
import { createRequire } from 'node:module';
import { promisify } from 'node:util';
import { execFile } from 'node:child_process';

const require = createRequire(new URL('../package.json', import.meta.url));
const directory = fileURLToPath(new URL('../.tools/', import.meta.url));
const name = process.platform === 'win32' ? 'yt-dlp.exe' : process.platform === 'darwin' ? 'yt-dlp_macos' : 'yt-dlp_linux';
if (!['win32', 'darwin', 'linux'].includes(process.platform) || process.arch !== 'x64') {
  throw new Error('自动安装目前支持 x64 Windows/macOS/Linux；其他架构请自行安装并设置 YTDLP_PATH。');
}
async function get(url) {
  const response = await fetch(url, { headers: { 'User-Agent': 'video-notes-demo-setup', Accept: 'application/vnd.github+json' }, signal: AbortSignal.timeout(180000) });
  if (!response.ok) throw new Error(`下载失败 HTTP ${response.status}。可从 yt-dlp 官方 Releases 手动安装并设置 YTDLP_PATH。`);
  return response;
}
await mkdir(directory, { recursive: true });
const release = await (await get('https://api.github.com/repos/yt-dlp/yt-dlp/releases/latest')).json();
const binary = release.assets.find(asset => asset.name === name);
const checksums = release.assets.find(asset => asset.name === 'SHA2-256SUMS');
if (!binary || !checksums) throw new Error('官方发布缺少适用于本机的工具或校验文件');
console.log(`正在安装官方 yt-dlp ${release.tag_name}（${name}）…`);
const manifest = await (await get(checksums.browser_download_url)).text();
const expected = manifest.split('\n').map(line => line.trim().split(/\s+/)).find(parts => parts.at(-1)?.replace(/^\*/, '') === name)?.[0];
if (!expected || !/^[a-f0-9]{64}$/i.test(expected)) throw new Error('无法解析官方 SHA256 校验值');
const bytes = Buffer.from(await (await get(binary.browser_download_url)).arrayBuffer());
if (createHash('sha256').update(bytes).digest('hex') !== expected.toLowerCase()) throw new Error('工具 SHA256 校验失败，未安装');
const target = `${directory}/${process.platform === 'win32' ? 'yt-dlp.exe' : 'yt-dlp'}`;
await writeFile(`${target}.tmp`, bytes);
if (process.platform !== 'win32') await chmod(`${target}.tmp`, 0o755);
await rename(`${target}.tmp`, target);
const run = promisify(execFile);
const version = await run(target, ['--version'], { windowsHide: true, timeout: 30000 });
const ffmpeg = require('ffmpeg-static');
if (!ffmpeg) throw new Error('没有适用于本机的 FFmpeg，请安装并配置 FFMPEG_PATH');
try { await access(ffmpeg); }
catch {
  console.log('正在安装 ffmpeg-static 提供的 FFmpeg…');
  await run(process.execPath, [require.resolve('ffmpeg-static/install.js')], { windowsHide: true, timeout: 180000, maxBuffer: 2 * 1024 * 1024 });
}
await run(ffmpeg, ['-version'], { windowsHide: true, timeout: 30000 });
console.log(`yt-dlp ${version.stdout.trim()} 已安装并通过 SHA256 校验；FFmpeg 已就绪。`);
