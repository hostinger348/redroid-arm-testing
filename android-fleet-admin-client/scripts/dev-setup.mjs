// Dev demo setup: mints a sign-in token and issues a client activation key
// bound to the exact machine public key shown on the desktop's activation
// screen. It targets the local development control plane and database; run it
// AFTER the API is up (see README).
//
//   node scripts/dev-setup.mjs --machine-key <87-char-base64url> [--worker]
//
// Optional --worker seeds an online worker (idempotent) so the device "start"
// action succeeds instead of returning `worker_unavailable`.
//
// ZELODROID_API        overrides the API base (default http://127.0.0.1:8080).
// ZELODROID_DEMO_DB    overrides the database name (default zelodroid_control_plane)
//                      so the helper can be exercised against a disposable DB.

import { spawnSync } from 'node:child_process'
import { readFileSync } from 'node:fs'
import { dirname, join } from 'node:path'
import { fileURLToPath } from 'node:url'

const scriptDir = dirname(fileURLToPath(import.meta.url))
const repoRoot = join(scriptDir, '..', '..')
const controlPlane = join(repoRoot, 'control-plane')
const tools = join(process.env.LOCALAPPDATA ?? '', 'ZeloDroid', 'tools')
const secrets = join(process.env.LOCALAPPDATA ?? '', 'ZeloDroid', 'secrets')

const api = process.env.ZELODROID_API ?? 'http://127.0.0.1:8080'
const dbName = process.env.ZELODROID_DEMO_DB ?? 'zelodroid_control_plane'
const product = 'zelodroid-client'
const stamp = Date.now().toString(36)

function argument(name) {
  const index = process.argv.indexOf(name)
  return index === -1 || index + 1 >= process.argv.length ? null : process.argv[index + 1]
}

const machineKey = argument('--machine-key')
const seedWorker = process.argv.includes('--worker')

if (!machineKey || !/^[A-Za-z0-9_-]{87}$/.test(machineKey)) {
  console.error('Usage: node scripts/dev-setup.mjs --machine-key <87-char base64url public key> [--worker]')
  console.error('  The machine key is shown on the desktop activation screen under "Machine identity".')
  process.exit(2)
}

const webApiKey = readFileSync(join(repoRoot, 'zelodroid-web', '.env.local'), 'utf8')
  .split(/\r?\n/)
  .find(line => line.startsWith('VITE_FIREBASE_API_KEY='))
  ?.slice('VITE_FIREBASE_API_KEY='.length)
  .trim()
if (!webApiKey) {
  console.error('Firebase web API key is missing from zelodroid-web/.env.local')
  process.exit(2)
}

const dbPassword = readFileSync(join(secrets, 'postgres-control-plane.password'), 'utf8').trim()
const databaseURL = `postgres://zelo:${encodeURIComponent(dbPassword)}@127.0.0.1:55432/${dbName}?sslmode=disable`
const psql = join(tools, 'pgsql-17.6', 'bin', 'psql.exe')
const go = join(tools, 'go1.27.5', 'bin', 'go.exe')

async function request(method, path, body, token, headers = {}) {
  const response = await fetch(`${api}${path}`, {
    method,
    headers: {
      Accept: 'application/json',
      ...(body === undefined ? {} : { 'Content-Type': 'application/json' }),
      ...(token ? { Authorization: `Bearer ${token}` } : {}),
      ...headers,
    },
    body: body === undefined ? undefined : JSON.stringify(body),
    signal: AbortSignal.timeout(20_000),
  })
  const text = await response.text()
  let parsed = null
  try { parsed = text ? JSON.parse(text) : null } catch { parsed = text }
  return { status: response.status, body: parsed, text }
}

function fail(message) {
  console.error(`dev-setup: ${message}`)
  process.exit(1)
}

// 1. The API must be healthy.
const health = await request('GET', '/v1/health')
if (health.status !== 200) {
  fail(`control plane is not healthy at ${api}/v1/health (HTTP ${health.status}). Start it first.`)
}

// 2. A temporary Firebase identity becomes the machine's customer + sign-in user.
const email = `zelodroid.demo.${stamp}@gmail.com`
const password = `Zelo-${Buffer.from(`${Date.now()}`).toString('base64url').slice(0, 16)}-9x`
const signUp = await fetch(`https://identitytoolkit.googleapis.com/v1/accounts:signUp?key=${webApiKey}`, {
  method: 'POST',
  headers: { 'Content-Type': 'application/json' },
  body: JSON.stringify({ email, password, returnSecureToken: true }),
  signal: AbortSignal.timeout(20_000),
})
const identity = await signUp.json()
if (!signUp.ok || !identity.idToken || !identity.localId) {
  fail(`Firebase sign-up failed: ${JSON.stringify(identity).slice(0, 400)}`)
}
console.log(`Created temporary Firebase user ${email} (uid ${identity.localId})`)

// 3. Grant a tenant membership with the admin role.
const tenantSlug = `dev-demo-${stamp}`
const bootstrap = spawnSync(go, [
  'run', './cmd/bootstrap',
  '-database-url', databaseURL,
  '-tenant-slug', tenantSlug,
  '-tenant-name', 'ZeloDroid Dev Demo',
  '-firebase-uid', identity.localId,
  '-email', email,
  '-display-name', 'Dev Demo Admin',
  '-role', 'admin',
], {
  cwd: controlPlane,
  encoding: 'utf8',
  timeout: 120_000,
  windowsHide: true,
})
if (bootstrap.status !== 0) {
  fail(`bootstrap failed: ${bootstrap.stdout ?? ''}\n${bootstrap.stderr ?? ''}`)
}
const tenantID = (bootstrap.stdout ?? '').match(/tenant_id=([0-9a-f-]{36})/)?.[1]
if (!tenantID) fail(`bootstrap did not return a tenant id: ${bootstrap.stdout ?? ''}`)

// 4. Exchange the Firebase ID token for a control-plane access token.
const exchange = await request('POST', '/v1/auth/firebase/exchange', { id_token: identity.idToken })
if (exchange.status !== 200) fail(`Firebase exchange failed (HTTP ${exchange.status}): ${exchange.text.slice(0, 400)}`)
const accessToken = exchange.body.access_token

// 5. Optionally seed an online worker so device "start" succeeds.
if (seedWorker) {
  const seeded = spawnSync(psql, [
    '-h', '127.0.0.1', '-p', '55432', '-U', 'zelo', '-d', dbName, '-v', 'ON_ERROR_STOP=1', '-c',
    `INSERT INTO workers (name, endpoint, status, capacity_profiles)
       VALUES ('dev-worker', 'http://dev-worker.test:9000', 'online', 4)
       ON CONFLICT (name) DO NOTHING`,
  ], { env: { ...process.env, PGPASSWORD: dbPassword }, encoding: 'utf8', timeout: 60_000, windowsHide: true })
  if (seeded.status !== 0) fail(`worker seed failed: ${seeded.stderr ?? ''}`)
  console.log('Seeded online worker "dev-worker" (capacity 4)')
}

// 6. Issue a staging client license bound to this machine's public key.
const expiry = new Date(Date.now() + 365 * 24 * 60 * 60 * 1000).toISOString()
const issued = await request('POST', '/v1/licenses', {
  customer_firebase_uid: identity.localId,
  product,
  environment: 'staging',
  expires_at: expiry,
  limits: { maxProfiles: 8, privateWorkerLimit: 1, githubMinutes: 0 },
  reason: 'Local development activation',
  machine_public_key: machineKey,
}, accessToken, { 'Idempotency-Key': `dev-demo-issue-${stamp}` })
if (issued.status !== 201) fail(`license issue failed (HTTP ${issued.status}): ${issued.text.slice(0, 400)}`)

console.log('')
console.log('Setup complete. Use these in the desktop:')
console.log(`  Sign-in token (paste):  ${accessToken}`)
console.log(`  Activation key:         ${issued.body.key}`)
console.log(`  License id:             ${issued.body.license?.id ?? ''}`)
console.log(`  Machine bound:          ${issued.body.license?.machine_id ?? ''}`)
console.log(`  Tenant:                 ${tenantID}`)
console.log('')
console.log('Temporary Firebase user (delete when done):')
console.log(`  localId:  ${identity.localId}`)
console.log(`  idToken:  ${identity.idToken}`)
console.log(`  email:    ${email}`)