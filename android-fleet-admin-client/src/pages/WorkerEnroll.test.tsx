// @vitest-environment jsdom
import { act } from 'react'
import { createRoot } from 'react-dom/client'
import type { Root } from 'react-dom/client'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { WorkerEnroll } from './WorkerEnroll'
import { WorkerEnrollmentError } from '../workers'
import type { CreatedEnrollment, WorkerEnrollment, WorkersAPI } from '../workers'

const enrollment: WorkerEnrollment = {
  id: 'e590f6c4-47b9-45ef-a4ff-27d63d2c1e6f',
  name: 'redroid-01',
  capacityProfiles: 2,
  expiresAt: '2026-12-13T01:00:00Z',
  createdAt: '2026-12-13T00:00:00Z',
}

const created: CreatedEnrollment = { enrollment, enrollmentCode: 'zwe_abc123' }

describe('WorkerEnroll', () => {
  let container: HTMLDivElement
  let root: Root
  let api: WorkersAPI

  beforeEach(() => {
    vi.useFakeTimers()
    vi.stubGlobal('IS_REACT_ACT_ENVIRONMENT', true)
    api = {
      createEnrollment: vi.fn().mockResolvedValue(created),
      listEnrollments: vi.fn().mockResolvedValue([]),
    }
    container = document.createElement('div')
    document.body.append(container)
    root = createRoot(container)
  })

  afterEach(async () => {
    await act(async () => root.unmount())
    container.remove()
    vi.unstubAllGlobals()
    vi.useRealTimers()
  })

  async function render() {
    await act(async () => {
      root.render(<WorkerEnroll token="access-token" adminCertificate="admin.certificate.test" workers={api} />)
    })
  }

  async function enterName(value: string) {
    const input = container.querySelector<HTMLInputElement>('input[aria-label="Worker name"]')
    expect(input).not.toBeNull()
    await act(async () => {
      const setter = Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, 'value')?.set
      setter?.call(input, value)
      input?.dispatchEvent(new Event('change', { bubbles: true }))
    })
  }

  it('lists existing enrollments', async () => {
    api.listEnrollments = vi.fn().mockResolvedValue([enrollment])
    await render()
    expect(container.textContent).toContain('redroid-01')
  })

  it('shows the one-time code after generating an enrollment', async () => {
    await render()
    await enterName('redroid-01')
    await act(async () => {
      container.querySelector<HTMLButtonElement>('button')?.click()
    })
    expect(container.textContent).toContain('zwe_abc123')
    expect(api.createEnrollment).toHaveBeenCalledWith('access-token', expect.objectContaining({ name: 'redroid-01' }))
  })

  it('surfaces an enrollment failure', async () => {
    api.createEnrollment = vi.fn().mockRejectedValue(new WorkerEnrollmentError('conflict'))
    await render()
    await enterName('redroid-01')
    await act(async () => {
      container.querySelector<HTMLButtonElement>('button')?.click()
    })
    expect(container.textContent).toContain('A worker with this name already exists.')
  })
})