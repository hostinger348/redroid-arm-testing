// Live native Windows end-to-end for the Phase 7 surfaces.
// Boots the real local stack (PostgreSQL + control plane), performs the normal
// machine activation flow with the owner-approved desktop machine identity,
// mints an operator token against a lab Firebase-cert fixture, and drives the
// compiled Windows fleet CLI through catalog, custom upload, library, workflow
// and snapshot surfaces. Device execution stays fail-closed without an ARM64
// worker; those paths are proven by the ARM64 CI runs instead.
//
// usage: node scripts/live-windows-e2e.mjs <product-root> <evidence-out.json>
import { createServer } from 'node:http'
import { createSign, createPublicKey, createPrivateKey, createHash, sign as cryptoSign } from 'node:crypto'
import { spawn, execFileSync } from 'node:child_process'
import { writeFileSync, readFileSync, existsSync } from 'node:fs'
import { join } from 'node:path'
import { fileURLToPath } from 'node:url'

const [productRoot, evidenceOut] = process.argv.slice(2)
if (!productRoot || !evidenceOut) {
  console.error('usage: node live-windows-e2e.mjs <product-root> <evidence-out.json>')
  process.exit(2)
}
const local = process.env.LOCALAPPDATA
const go = join(local, 'ZeloDroid', 'tools', 'go1.27.5', 'bin', 'go.exe')
const pgBin = join(local, 'ZeloDroid', 'tools', 'pgsql-17.6', 'bin')
const password = readFileSync(join(local, 'ZeloDroid', 'secrets', 'postgres-control-plane.password'), 'utf8').trim()
const databaseUrl = `postgres://zelo:${password}@127.0.0.1:55432/zelodroid_control_plane?sslmode=disable`
const steps = []
const record = (name, ok, detail) => {
  steps.push({ name, status: ok ? 'passed' : 'failed', detail })
  console.log(`${ok ? 'PASS' : 'FAIL'} ${name}${detail ? ' — ' + detail : ''}`)
}
const sleep = (ms) => new Promise((resolve) => setTimeout(resolve, ms))
const b64url = (buf) => Buffer.from(buf).toString('base64url')

// 1. Lab Firebase certificate fixture in the kid-to-PEM map format the
// control-plane verifier consumes.
const labRoot = fileURLToPath(new URL('..', import.meta.url))
const certFixture = JSON.parse(execFileSync(go, ['run', '.'], { cwd: join(labRoot, 'scripts', 'firebase-fixture'), timeout: 120000 }).toString())
const kid = certFixture.kid
const privateKey = createPrivateKey(certFixture.private_key_pem)
const certs = createServer((req, res) => {
  res.setHeader('Content-Type', 'application/json')
  res.setHeader('Cache-Control', 'public, max-age=3600')
  res.end(JSON.stringify({ [kid]: certFixture.certificate_pem }))
})
await new Promise((resolve) => certs.listen(0, '127.0.0.1', resolve))
const certsUrl = `http://127.0.0.1:${certs.address().port}/certs`
const shutdown = (code) => {
  try { execFileSync('taskkill', ['/F', '/T', '/PID', String(api.pid)], { stdio: 'ignore' }) } catch {}
  certs.closeAllConnections()
  certs.close()
  process.exit(code)
}

// 2. PostgreSQL + migrations.
try {
  execFileSync(join(pgBin, 'pg_isready.exe'), ['-h', '127.0.0.1', '-p', '55432'], { stdio: 'ignore' })
} catch {
  execFileSync(join(pgBin, 'pg_ctl.exe'), ['-D', join(local, 'ZeloDroid', 'pgdata', 'control-plane'), '-l', join(local, 'ZeloDroid', 'pgdata', 'control-plane', 'postgres.log'), 'start'], { stdio: 'ignore' })
  await sleep(4000)
}
const psql = (sql) => execFileSync(join(pgBin, 'psql.exe'), ['-h', '127.0.0.1', '-p', '55432', '-U', 'zelo', '-d', 'zelodroid_control_plane', '-tAc', sql], { env: { ...process.env, PGPASSWORD: password } }).toString().trim()
execFileSync(go, ['run', './cmd/migrate'], { cwd: join(productRoot, 'control-plane'), env: { ...process.env, ZELODROID_DATABASE_URL: databaseUrl }, stdio: 'ignore' })
const customerUid = psql("SELECT customer_firebase_uid FROM licenses WHERE product='zelodroid-client' AND environment='staging' AND status='issued' ORDER BY created_at LIMIT 1")
record('local stack migrated and client license found', customerUid.length > 0, customerUid ? 'customer uid resolved' : 'no issued client license')

// 3. Control plane with the lab cert fixture. Server-side APK inspection needs
// aapt/apksigner; expose the local official build-tools on its PATH.
const buildTools = join(local, 'ZeloDroid', 'tools', 'build-tools-34', 'android-14')
const api = spawn(go, ['run', './cmd/api'], {
  cwd: join(productRoot, 'control-plane'),
  env: {
    ...process.env,
    PATH: `${buildTools};${process.env.PATH}`,
    ZELODROID_DATABASE_URL: databaseUrl,
    ZELODROID_FIREBASE_PROJECT_ID: 'zelodroid-live-e2e',
    ZELODROID_FIREBASE_CERTS_URL: certsUrl,
    ZELODROID_JWT_PRIVATE_KEY_FILE: join(local, 'ZeloDroid', 'secrets', 'control-plane-jwt-private.pem'),
  },
  stdio: 'ignore',
})
let healthy = false
for (let i = 0; i < 60; i++) {
  await sleep(1000)
  try {
    const response = await fetch('http://127.0.0.1:8080/v1/health')
    if (response.ok) { healthy = true; break }
  } catch {}
}
record('control plane live on 127.0.0.1:8080', healthy)
if (!healthy) shutdown(1)

// 4. Normal machine activation with the owner-approved desktop identity.
const dpapi = `
Add-Type -TypeDefinition @"
using System;
using System.Runtime.InteropServices;
public class Dpapi {
  [StructLayout(LayoutKind.Sequential)] public struct BLOB { public int cbData; public IntPtr pbData; }
  [DllImport("crypt32.dll", SetLastError=true)] public static extern bool CryptUnprotectData(ref BLOB inp, IntPtr descr, ref BLOB entropy, IntPtr reserved, IntPtr prompt, int flags, ref BLOB outp);
  [DllImport("kernel32.dll")] public static extern IntPtr LocalFree(IntPtr h);
  public static byte[] Unprotect(byte[] data, byte[] entropy) {
    BLOB i = new BLOB(); i.cbData = data.Length; i.pbData = Marshal.AllocHGlobal(data.Length); Marshal.Copy(data, 0, i.pbData, data.Length);
    BLOB e = new BLOB(); e.cbData = entropy.Length; e.pbData = Marshal.AllocHGlobal(entropy.Length); Marshal.Copy(entropy, 0, e.pbData, entropy.Length);
    BLOB o = new BLOB();
    if (!CryptUnprotectData(ref i, IntPtr.Zero, ref e, IntPtr.Zero, IntPtr.Zero, 0, ref o)) throw new Exception("dpapi failed");
    byte[] result = new byte[o.cbData]; Marshal.Copy(o.pbData, result, 0, o.cbData); LocalFree(o.pbData);
    Marshal.FreeHGlobal(i.pbData); Marshal.FreeHGlobal(e.pbData);
    return result;
  }
}
"@
$bytes = [IO.File]::ReadAllBytes("$env:LOCALAPPDATA\\ZeloDroid\\Desktop\\machine-identity.bin")
$entropy = [Text.Encoding]::UTF8.GetBytes("com.zelodroid.desktop.machine-identity.v1")
[Convert]::ToBase64String([Dpapi]::Unprotect($bytes, $entropy))
`
let machineKey
try {
  const der = Buffer.from(execFileSync('powershell', ['-NoProfile', '-Command', dpapi], { timeout: 60000 }).toString().trim(), 'base64')
  machineKey = createPrivateKey({ key: der, format: 'der', type: 'pkcs8' })
} catch (error) {
  record('desktop machine identity available for activation', false, String(error).slice(0, 200))
  shutdown(1)
}
const machineJwk = createPublicKey(machineKey).export({ format: 'jwk' })
const point = Buffer.concat([Buffer.from([4]), Buffer.from(machineJwk.x, 'base64url'), Buffer.from(machineJwk.y, 'base64url')])
const activationKey = readFileSync(join(local, 'ZeloDroid', 'secrets', 'owner-client-activation-key.txt'), 'utf8').trim()
const challengeResponse = await fetch('http://127.0.0.1:8080/v1/activation/challenge', { method: 'POST' })
const challenge = await challengeResponse.json()
const purpose = 'activate:zelodroid-client:0.7.0'
const keyHash = createHash('sha256').update(activationKey).digest('hex')
const message = `zelodroid-machine-v1\n${purpose}\n${challenge.challenge_id}\n${keyHash}`
const proof = b64url(cryptoSign('sha256', Buffer.from(message), machineKey))
const activateResponse = await fetch('http://127.0.0.1:8080/v1/activation/submit', {
  method: 'POST', headers: { 'Content-Type': 'application/json' },
  body: JSON.stringify({ key: activationKey, product: 'zelodroid-client', client_version: '0.7.0', challenge_id: challenge.challenge_id, machine_public_key: b64url(point), signature: proof }),
})
const activation = await activateResponse.json()
record('machine activation yields client certificate', activateResponse.status === 200 && !!activation.certificate, `status ${activateResponse.status}`)
if (!activation.certificate) shutdown(1)

// 5. Operator token for the licensed customer + exchange. The customer must be
// the one the activated license belongs to, else entitlement denies.
const operatorUid = activation.license.customer_firebase_uid || customerUid
const now = Math.floor(Date.now() / 1000)
const header = b64url(JSON.stringify({ alg: 'RS256', kid, typ: 'JWT' }))
const claims = b64url(JSON.stringify({
  iss: 'https://securetoken.google.com/zelodroid-live-e2e',
  aud: 'zelodroid-live-e2e',
  sub: operatorUid,
  uid: operatorUid,
  auth_time: now, iat: now, exp: now + 3600,
}))
const signer = createSign('RSA-SHA256')
signer.update(`${header}.${claims}`)
const idToken = `${header}.${claims}.${b64url(signer.sign(privateKey))}`
const exchange = await fetch('http://127.0.0.1:8080/v1/auth/firebase/exchange', {
  method: 'POST', headers: { 'Content-Type': 'application/json' }, body: JSON.stringify({ id_token: idToken }),
})
const session = await exchange.json()
record('firebase exchange yields operator session', exchange.status === 200, `status ${exchange.status} ${JSON.stringify(session).slice(0, 300)}`)
const accessToken = session.access_token || session.accessToken
if (!accessToken) shutdown(1)

// 6. Native Windows fleet CLI against the live API.
execFileSync(go, ['build', '-o', join(productRoot, '.tmp-bin', 'fleet-live.exe'), './cmd/fleet'], { cwd: join(productRoot, 'control-plane'), stdio: 'ignore' })
const fleet = join(productRoot, '.tmp-bin', 'fleet-live.exe')
const runFleet = (args) => {
  try {
    const out = execFileSync(fleet, [...args, '--format', 'json'], { env: { ...process.env, FLEET_ACCESS_TOKEN: accessToken, FLEET_ACTIVATION: activation.certificate, FLEET_API_URL: 'http://127.0.0.1:8080' }, timeout: 60000 })
    return { ok: true, out: out.toString() }
  } catch (error) {
    return { ok: false, out: `${error.stdout || ''}${error.stderr || ''}` }
  }
}
const catalog = runFleet(['app', 'list'])
let catalogCount = 0
try { catalogCount = JSON.parse(catalog.out).apps.length } catch {}
record('fleet app list shows the 57-title catalog', catalog.ok && catalogCount === 57, `${catalogCount} entries`)

const fixture = join(productRoot, '.tmp-bin', 'fixture.apk')
if (!existsSync(fixture)) {
  record('fixture APK present for upload', false, 'download phase7-fixture artifact first')
} else {
  const upload = runFleet(['app', 'upload', fixture])
  record('fleet app upload registers signed APK live', upload.ok || /app_exists/.test(upload.out), upload.out.slice(0, 200))
  const library = runFleet(['app', 'list', '--custom'])
  record('fleet custom library lists the upload', library.ok && library.out.includes('com.zelodroid.phase7fixture'))
}
const workflow = join(productRoot, '.tmp-bin', 'live-workflow.yaml')
writeFileSync(workflow, 'name: live smoke\nsteps:\n  - action: wait\n    duration_ms: 100\n')
const absentProfile = '11111111-1111-1111-1111-111111111111'
const run = runFleet(['test', 'run', workflow, '--profile', absentProfile])
record('workflow submit fails closed without a worker lease', !run.ok && /lease|selector|profile/i.test(run.out), run.out.slice(0, 200))
const exportAttempt = runFleet(['snapshot', 'export', absentProfile, '--output', join(productRoot, '.tmp-bin', 'live.zelo')])
record('snapshot export fails closed for unknown profile', !exportAttempt.ok, exportAttempt.out.slice(0, 200))

const passed = steps.filter((s) => s.status === 'passed').length
writeFileSync(evidenceOut, JSON.stringify({ date: new Date().toISOString(), kind: 'live-windows-e2e', passed, total: steps.length, steps }, null, 2))
console.log(`live windows e2e: ${passed}/${steps.length} passed`)
shutdown(passed === steps.length ? 0 : 1)