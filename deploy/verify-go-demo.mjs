// Reproduce the Go interview scenarios without a host Go install or a live demo DB.
import { spawnSync } from 'node:child_process';
import { randomBytes } from 'node:crypto';
import { statSync } from 'node:fs';
import { resolve } from 'node:path';
import { fileURLToPath } from 'node:url';

const root = fileURLToPath(new URL('../', import.meta.url));
const project = `flashsale-go-demo-${randomBytes(6).toString('hex')}`;
const env = { ...process.env, COMPOSE_DISABLE_ENV_FILE: '1' };
delete env.COMPOSE_ENV_FILES;
const args = ['compose', '-p', project, '-f', 'compose.yaml', '-f', 'compose.ci.yaml'];
const selected = [
  'TestMySQLReservation', 'TestVisitorOrderIsolation', 'TestRedisSharedOrderLimit',
  'TestMySQLMerchantRestock', 'TestMySQLMerchantCheckoutSlices', 'TestLocalBurst',
];

function compose(command, capture = false) {
  const result = spawnSync('docker', [...args, ...command], {
    cwd: root, env, encoding: 'utf8', maxBuffer: 8 * 1024 * 1024,
    stdio: capture ? ['ignore', 'pipe', 'inherit'] : 'inherit',
  });
  if (result.error) throw result.error;
  return result;
}

let started = false;
try {
  const run = ['run', '--rm', '-T', '--no-deps', '-e', 'FLASHSALE_LOAD_TEST=1'];
  if (env.GO_DEMO_MODULE_PROXY_DIR) {
    const proxy = resolve(env.GO_DEMO_MODULE_PROXY_DIR);
    if (!statSync(proxy).isDirectory()) throw new Error('GO_DEMO_MODULE_PROXY_DIR must be a directory');
    run.push('-v', `${proxy}:/modproxy:ro`, '-e', 'GOPROXY=file:///modproxy');
  }
  console.log(`Isolated Docker project: ${project}`);
  started = true;
  if (compose(['up', '-d', '--wait', '--wait-timeout', '120', 'mysql', 'redis']).status !== 0) {
    throw new Error('MySQL/Redis did not become healthy');
  }
  const result = compose([...run, 'test', 'go', 'test', '-mod=readonly', '-json', '-count=1',
    '-run', `^(${selected.join('|')})$`, './internal/repository'], true);
  const passed = new Set();
  const skipped = [];
  for (const line of result.stdout.split(/\r?\n/).filter(Boolean)) {
    let event;
    try { event = JSON.parse(line); } catch { console.log(line); continue; }
    if (event.Output) process.stdout.write(event.Output);
    if (event.Action === 'pass' && event.Test) passed.add(event.Test);
    if (event.Action === 'skip' && event.Test) skipped.push(event.Test);
  }
  const missing = selected.filter((name) => !passed.has(name));
  if (result.status !== 0 || skipped.length || missing.length) {
    throw new Error(`Go evidence incomplete (exit=${result.status}, skipped=${skipped.join(', ') || 'none'}, not passed=${missing.join(', ') || 'none'})`);
  }
  console.log(`Verified all ${selected.length} Go demo suites against the temporary MySQL and Redis.`);
} catch (error) {
  console.error(error.message);
  process.exitCode = 1;
} finally {
  if (started) {
    try {
      if (compose(['down', '--volumes', '--remove-orphans']).status !== 0) throw new Error('docker compose down failed');
    } catch (error) {
      console.error(`Could not clean temporary project ${project}: ${error.message}`);
      process.exitCode = 1;
    }
  }
}
