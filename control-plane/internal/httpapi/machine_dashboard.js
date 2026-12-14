'use strict'

const lookup = document.querySelector('#lookup')
const transfer = document.querySelector('#transfer')
const token = document.querySelector('#token')
const licenseID = document.querySelector('#license-id')
const status = document.querySelector('#status')
const details = document.querySelector('#license')
let current = null
let busy = false

async function request(path, input) {
  const headers = { Authorization: `Bearer ${token.value.trim()}` }
  const options = { headers, redirect: 'error', cache: 'no-store' }
  if (input !== undefined) {
    headers['Content-Type'] = 'application/json'
    headers['Idempotency-Key'] = crypto.randomUUID()
    options.method = 'POST'
    options.body = JSON.stringify(input)
  }
  const response = await fetch(path, options)
  const body = await response.json()
  if (!response.ok) throw new Error(body.error?.message ?? 'The request was not confirmed.')
  return body.license
}

function show(license) {
  current = license
  details.textContent = license ? [
    `License: ${license.id}`,
    `Product: ${license.product}`,
    `Status: ${license.status} (revision ${license.revision})`,
    `Approved machine: ${license.machine_id || 'none'}`,
    `Active binding: ${license.machine_binding_id || 'none'}`,
    `Replacement used: ${license.machine_transferred ? 'yes' : 'no'}`,
  ].join('\n') : ''
  transfer.hidden = !license || license.source !== 'control-plane' ||
    license.status !== 'issued' || !license.machine_binding_id || license.machine_transferred
}

function invalidate() {
  show(null)
  status.textContent = ''
}

licenseID.addEventListener('input', invalidate)
token.addEventListener('input', invalidate)
lookup.addEventListener('submit', async event => {
  event.preventDefault()
  if (busy) return
  invalidate()
  busy = true
  const id = licenseID.value.trim()
  const credential = token.value
  try {
    const license = await request(`/v1/licenses/${encodeURIComponent(id)}`)
    if (licenseID.value.trim() === id && token.value === credential) show(license)
  } catch (error) {
    status.textContent = error.message
  } finally {
    busy = false
  }
})

transfer.addEventListener('submit', async event => {
  event.preventDefault()
  if (busy || !current || current.id !== licenseID.value.trim()) return
  if (!window.confirm('Invalidate the original binding and consume the only permitted replacement?')) return
  busy = true
  const id = current.id
  const credential = token.value
  try {
    const license = await request(`/v1/licenses/${encodeURIComponent(id)}/machine-transfer`, {
      expected_revision: current.revision,
      machine_public_key: document.querySelector('#public-key').value.trim(),
      reason: document.querySelector('#reason').value.trim(),
    })
    if (licenseID.value.trim() === id && token.value === credential) show(license)
    transfer.reset()
    status.textContent = 'Replacement approved. The new machine must now activate.'
  } catch (error) {
    show(null)
    status.textContent = `${error.message} Look up the license again before retrying.`
  } finally {
    busy = false
  }
})
