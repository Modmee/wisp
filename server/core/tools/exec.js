'use strict';
// Run a command on this computer. Windows: Windows PowerShell (powershell.exe). macOS / Linux: sh -c.
// A short list of commands is refused in every mode (see REFUSE); everything else asks first unless the user switched
// approvals to "trusted" in Settings.
const { spawn, spawnSync } = require('child_process');
const os = require('os');
const path = require('path');
const { clip } = require('../util');

const MAX_OUT = 60 * 1024;

// Refused outright, whatever the approval mode: these wipe disks or the system, turn off the OS's own protection, or
// delete backups. The user can still run them by hand.
const REFUSE = [
  [/\brm\s+(?=(?:-{1,2}[\w-]+\s+)*(?:-[a-zA-Z]*[rR][a-zA-Z]*|--recursive)\s)(?:-{1,2}[\w-]+\s+)*(['"]?)(\/|~|\$HOME|\/\*|\/(bin|boot|etc|lib|lib64|usr|var|System|Library|Users|home))\1(\s|$|\/\s|\/\*|\/$)/i, 'deleting the whole system or home folder'],
  [/\bmkfs(\.\w+)?\b|\bnewfs\b|\bdiskutil\s+(erase\w*|zeroDisk|secureErase|partitionDisk)\b/i, 'formatting a disk'],
  [/\bdd\b[^\n]*\bof=\/dev\/(sd|nvme|disk|hd|mmcblk)/i, 'writing raw data over a disk'],
  [/\bformat(\.com)?\s+[a-z]:/i, 'formatting a drive'],
  [/\b(Format-Volume|Clear-Disk|Initialize-Disk|Remove-Partition)\b|\bdiskpart\b/i, 'formatting or wiping a disk'],
  [/\bRemove-Item\b[^\n]*\s(['"]?)[a-z]:\\?\1(\s|$)[^\n]*-Recurse|\bRemove-Item\b[^\n]*-Recurse[^\n]*\s(['"]?)[a-z]:\\?(Windows|Users|Program Files)?\\?\3(\s|$)/i, 'deleting a whole drive or system folder'],
  [/\b(rd|rmdir)\s+\/s\s+(\/q\s+)?[a-z]:\\(windows)?\s*$/im, 'deleting a whole drive or the Windows folder'],
  [/\bvssadmin\b[^\n]*\bdelete\b|\bwbadmin\b[^\n]*\bdelete\b|\btmutil\s+(delete|disable)\b/i, 'deleting backups or shadow copies'],
  [/\bbcdedit\b|\bcsrutil\s+disable\b|\bspctl\s+--master-disable\b|\bnvram\b/i, 'changing boot or system-integrity settings'],
  [/Set-MpPreference\b[^\n]*-Disable|\bDisable-WindowsOptionalFeature\b[^\n]*Defender|netsh\s+advfirewall\s+set\s+\w+\s+state\s+off|\bufw\s+disable\b|socketfilterfw\b[^\n]*--setglobalstate\s+off/i, 'turning off antivirus or the firewall'],
  [/:\(\)\s*\{\s*:\s*\|\s*:\s*&\s*\}\s*;\s*:/, 'a fork bomb'],
  [/\bcipher\s+\/w\b/i, 'wiping free disk space'],
];

function refusal(cmd) {
  for (const [re, why] of REFUSE) if (re.test(cmd)) return why;
  return null;
}

function shellFor(cmd) {
  if (process.platform === 'win32') {
    const root = process.env.SystemRoot || 'C:\\Windows';
    const ps = path.join(root, 'System32', 'WindowsPowerShell', 'v1.0', 'powershell.exe');
    // UTF-8 output so non-English file names survive
    const pre = '[Console]::OutputEncoding=[System.Text.Encoding]::UTF8; $ProgressPreference=\'SilentlyContinue\'; ';
    return { file: ps, args: ['-NoLogo', '-NoProfile', '-NonInteractive', '-ExecutionPolicy', 'Bypass', '-Command', pre + cmd], name: 'powershell' };
  }
  return { file: 'sh', args: ['-c', cmd], name: 'sh' };
}

function killTree(child) {
  if (!child || child.exitCode != null) return;
  try {
    if (process.platform === 'win32') spawnSync('taskkill', ['/T', '/F', '/PID', String(child.pid)], { windowsHide: true });
    else process.kill(-child.pid, 'SIGKILL');
  } catch {
    try { child.kill('SIGKILL'); } catch { /* gone */ }
  }
}

function runCommand(cmd, { cwd, timeoutMs = 120000, signal } = {}) {
  return new Promise((resolve) => {
    const sh = shellFor(cmd);
    const started = Date.now();
    let out = '';
    let cut = false;
    const child = spawn(sh.file, sh.args, {
      cwd, env: process.env, windowsHide: true, detached: process.platform !== 'win32', stdio: ['ignore', 'pipe', 'pipe'],
    });
    const add = (d) => {
      if (out.length < MAX_OUT * 2) out += d.toString('utf8');
      else cut = true;
    };
    child.stdout.on('data', add);
    child.stderr.on('data', add);
    let timedOut = false;
    const t = setTimeout(() => { timedOut = true; killTree(child); }, timeoutMs);
    const onAbort = () => killTree(child);
    if (signal) signal.addEventListener('abort', onAbort, { once: true });
    const done = (code, err) => {
      clearTimeout(t);
      if (signal) signal.removeEventListener('abort', onAbort);
      resolve({ code, output: out, cut, timedOut, ms: Date.now() - started, shell: sh.name, error: err ? String(err.message || err) : '' });
    };
    child.on('error', (e) => done(-1, e));
    child.on('close', (code) => done(code == null ? -1 : code));
  });
}

const tools = [
  {
    name: 'exec',
    description: `Run a shell command on this computer (${process.platform === 'win32' ? 'Windows PowerShell' : 'sh'}). Output is stdout+stderr, cut at 60 KB. Default timeout 120 s (max 3600). Say what a destructive command will do before running it.`,
    parameters: {
      type: 'object',
      properties: { command: { type: 'string' }, cwd: { type: 'string', description: 'working folder (default: workspace)' }, timeout_s: { type: 'integer' } },
      required: ['command'],
    },
    refuse: (a) => refusal(String(a.command || '')),
    risky: (a) => `run: ${String(a.command || '').slice(0, 400)}`,
    async run(a, ctx) {
      let cwd = ctx.P.workspace;
      if (a.cwd) {
        cwd = String(a.cwd).startsWith('~') ? path.join(os.homedir(), String(a.cwd).slice(1)) : path.resolve(ctx.P.workspace, String(a.cwd));
      }
      const timeoutMs = Math.max(1, Math.min(3600, Number(a.timeout_s) || 120)) * 1000;
      const r = await runCommand(String(a.command), { cwd, timeoutMs, signal: ctx.signal });
      const head = `exit ${r.code}${r.timedOut ? ' (timed out, killed)' : ''} · ${r.ms} ms · ${r.shell}${r.error ? ` · ${r.error}` : ''}`;
      return `${head}\n${clip(r.output, MAX_OUT)}${r.cut ? '\n[output cut]' : ''}`;
    },
  },
];

module.exports = { tools, refusal, runCommand, shellFor, REFUSE };
