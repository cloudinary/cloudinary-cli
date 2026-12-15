#!/usr/bin/env node
// The `cld` command of the npm package: finds the platform package that holds the cld binary
// for this machine and runs it, passing arguments, stdio, the exit code and signals through.
// No dependencies, no install script, no download: the binary comes from the platform package
// npm installed as an optional dependency (packaging/npm/build_packages.py writes them).
//
// On Linux and macOS with a Node.js that has process.execve (22.15 and later), this process is
// replaced by the binary, so the binary is the process the shell started: same stdio (a terminal
// stays a terminal), its own exit code and signals, Ctrl-C handled by cld alone. A failed execve
// aborts Node.js instead of throwing, so the binary is checked first: executable, and a format
// this system runs.
//
// Elsewhere (Windows, older Node.js) the binary runs as a child with inherited stdio. A terminal
// sends Ctrl-C and Ctrl-\ to the whole foreground process group, so cld receives them itself;
// this process ignores those and forwards SIGTERM and SIGHUP. When the child exits, this process
// exits with its code; when a signal kills it, this process dies of the same signal, or exits
// with 128 + the signal's number for the signals Node.js does not die of (SIGPIPE, SIGUSR1).
'use strict';

const fs = require('fs');
const os = require('os');
const pkg = require('../package.json');

const nodePlatform = process.platform;
const target = nodePlatform + '-' + process.arch;
const platformPkg = pkg.name + '-' + target;
const exe = nodePlatform === 'win32' ? 'cld.exe' : 'cld';

function fail(message) {
  process.stderr.write('cld (npm launcher): ' + message + '\n');
  process.exit(1);
}

const supported = Object.keys(pkg.optionalDependencies || {});
if (supported.indexOf(platformPkg) < 0) {
  const names = supported.map(function (n) { return n.slice(pkg.name.length + 1); }).join(', ');
  fail('no cld build for ' + target + ' (builds: ' + names + '). Download a release archive from ' +
    pkg.homepage + ' instead.');
}

let bin;
try {
  bin = require.resolve(platformPkg + '/bin/' + exe);
} catch (e) {
  fail('the package ' + platformPkg + ', which holds the cld binary for this machine, is not installed. ' +
    'npm installs it as an optional dependency of ' + pkg.name + ', so it is missing when optional ' +
    'dependencies were left out (--omit=optional, --no-optional) or failed to install. ' +
    'Fix: npm install ' + pkg.name + '@' + pkg.version + ' again without --omit=optional, ' +
    'or add it directly: npm install ' + platformPkg + '@' + pkg.version);
}

const reinstall = 'reinstall it: npm install ' + platformPkg + '@' + pkg.version;

// runnable reports why bin cannot be run here, or '' when it can.
function runnable() {
  if (nodePlatform === 'win32') return '';
  try {
    fs.accessSync(bin, fs.constants.X_OK);
  } catch (e) {
    return bin + ' is not executable (' + e.code + ')';
  }
  const head = Buffer.alloc(4);
  let n = 0;
  try {
    const fd = fs.openSync(bin, 'r');
    try { n = fs.readSync(fd, head, 0, 4, 0); } finally { fs.closeSync(fd); }
  } catch (e) {
    return 'cannot read ' + bin + ' (' + e.code + ')';
  }
  const magic = head.slice(0, n).toString('hex');
  const ok = nodePlatform === 'darwin'
    ? ['cffaedfe', 'cefaedfe', 'feedfacf', 'feedface', 'cafebabe'].indexOf(magic) >= 0
    : magic === '7f454c46';
  if (ok || magic.slice(0, 4) === '2321') return ''; // or a script with #!
  return bin + ' is not a program for ' + target;
}

const args = process.argv.slice(2);
const problem = runnable();
if (problem) fail(problem + '; ' + reinstall);

if (nodePlatform !== 'win32' && typeof process.execve === 'function') {
  // Keep stderr free of Node.js's notice that execve is experimental, in the versions that print one.
  const emitWarning = process.emitWarning;
  process.emitWarning = function (warning) {
    const text = typeof warning === 'string' ? warning : (warning && warning.message) || '';
    if (text.indexOf('execve') >= 0) return;
    return emitWarning.apply(process, arguments);
  };
  process.execve(bin, [bin].concat(args), process.env);
}

const { spawn } = require('child_process');

const ignored = nodePlatform === 'win32' ? ['SIGINT'] : ['SIGINT', 'SIGQUIT'];
const forwarded = nodePlatform === 'win32' ? [] : ['SIGTERM', 'SIGHUP'];
// Signals Node.js does not die of when it sends them to itself: it ignores SIGPIPE, and SIGUSR1
// starts its inspector.
const notFatal = ['SIGPIPE', 'SIGUSR1'];
const child = spawn(bin, args, { stdio: 'inherit', windowsHide: false });
const noop = function () {};
ignored.forEach(function (s) { process.on(s, noop); });
forwarded.forEach(function (s) { process.on(s, function () { child.kill(s); }); });

child.on('error', function (e) { fail('cannot run ' + bin + ': ' + e.message + '; ' + reinstall); });
child.on('exit', function (code, signal) {
  if (signal) {
    const number = os.constants.signals[signal] || 0;
    ignored.concat(forwarded).forEach(function (s) { process.removeAllListeners(s); });
    if (notFatal.indexOf(signal) < 0) process.kill(process.pid, signal);
    process.exit(128 + number);
    return;
  }
  process.exit(code);
});
