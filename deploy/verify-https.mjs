// Build and exercise a disposable localhost deployment, never the live demo.
import { spawnSync } from 'node:child_process';
import { randomBytes } from 'node:crypto';
import { mkdtemp, rm, rmdir } from 'node:fs/promises';
import { tmpdir } from 'node:os';
import { join } from 'node:path';
import { setTimeout as sleep } from 'node:timers/promises';
import { fileURLToPath } from 'node:url';

const root = fileURLToPath(new URL('../', import.meta.url));
const project = `flashsale-smoke-${randomBytes(6).toString('hex')}`;
const port = '18444';
const hex = () => randomBytes(32).toString('hex');
const env = {
  ...process.env,
  COMPOSE_DISABLE_ENV_FILE: '1',
  FLASHSALE_DOMAIN: 'localhost',
  FLASHSALE_REHEARSAL_PORT: port,
  FLASHSALE_PROXY_SUBNET: '10.245.233.0/28',
  FLASHSALE_PROXY_DYNAMIC_RANGE: '10.245.233.8/29',
  FLASHSALE_PROXY_IP: '10.245.233.2',
  FLASHSALE_SESSION_KEY: hex(),
  FLASHSALE_DB_PASSWORD: hex(),
  FLASHSALE_DB_ROOT_PASSWORD: hex(),
};
const temporary = await mkdtemp(join(tmpdir(), 'flashsale-smoke-'));
const caPath = join(temporary, 'root.crt');
delete env.COMPOSE_ENV_FILES;
const composeArgs = ['compose', '-p', project,
  '-f', 'compose.deploy.yaml', '-f', 'compose.rehearsal.yaml'];

function run(binary, args, quiet = false) {
  const result = spawnSync(binary, args, { cwd: root, env, stdio: quiet ? 'ignore' : 'inherit' });
  if (result.error) throw result.error;
  return result.status === 0;
}
const compose = (args, quiet) => run('docker', [...composeArgs, ...args], quiet);

try {
  if (!compose(['up', '-d', '--build', '--wait', '--wait-timeout', '150'])) {
    throw new Error('Deployment build or health checks failed');
  }
  const copyCA = ['cp', 'edge:/data/caddy/pki/authorities/local/root.crt', caPath];
  let copied = false;
  for (let attempt = 0; attempt < 10 && !copied; attempt++) {
    copied = compose(copyCA, true);
    if (!copied) await sleep(500);
  }
  if (!copied) throw new Error('Caddy did not produce a local CA certificate');
  for (const mode of [[], ['--merchant'], ['--restock'], ['--price'], ['--checkout']]) {
    if (!run(process.execPath, ['deploy/smoke-rehearsal.mjs', caPath, `--port=${port}`, ...mode])) {
      throw new Error(`HTTPS smoke failed: ${mode[0] ?? 'flash sale'}`);
    }
  }
} catch (err) {
  console.error(err.message);
  process.exitCode = 1;
  try { compose(['logs', '--no-color', '--tail', '80']); } catch { /* Preserve the original failure. */ }
} finally {
  try {
    if (!compose(['down', '--volumes', '--remove-orphans', '--rmi', 'local'])) process.exitCode = 1;
  } finally {
    await rm(caPath, { force: true });
    await rmdir(temporary);
  }
}
