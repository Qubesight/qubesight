// npm run setup entry point. Deliberately written in OLD JavaScript (ES5, CommonJS): a very old Node.js version cannot parse the wizard's modern
// syntax ("SyntaxError: Unexpected token '?'") and the version message would never show. Here the version is checked first, and if suitable
// the real wizard (server.mjs) is started with the same arguments.
'use strict';
var MIN_NODE_MAJOR = 20;
var major = Number(process.versions.node.split('.')[0]);
var en = process.argv.indexOf('en') > 0 && process.argv[process.argv.indexOf('en') - 1] === '--lang';
if (major < MIN_NODE_MAJOR) {
  process.stderr.write(en
    ? 'Node.js ' + MIN_NODE_MAJOR + ' or newer is required (found ' + process.version + ').\n' +
      '  Ubuntu: curl -fsSL https://deb.nodesource.com/setup_22.x | sudo -E bash - && sudo apt-get install -y nodejs\n' +
      '  Or let ./setup.sh check and fix the prerequisites (Ubuntu/Debian), or install without the wizard: ./install.sh\n'
    : 'Node.js ' + MIN_NODE_MAJOR + ' ya da üstü gerekir (bulunan: ' + process.version + ').\n' +
      '  Ubuntu: curl -fsSL https://deb.nodesource.com/setup_22.x | sudo -E bash - && sudo apt-get install -y nodejs\n' +
      '  Ya da ön koşulları ./setup.sh denetleyip düzeltsin (Ubuntu/Debian), veya sihirbazsız kurulum: ./install.sh\n');
  process.exit(1);
}
var path = require('path');
var child = require('child_process').spawn(process.execPath, [path.join(__dirname, 'server.mjs')].concat(process.argv.slice(2)), { stdio: 'inherit' });
['SIGINT', 'SIGTERM'].forEach(function (sig) { process.on(sig, function () { child.kill(sig); }); });
child.on('exit', function (code, signal) { process.exit(signal ? 1 : code); });
