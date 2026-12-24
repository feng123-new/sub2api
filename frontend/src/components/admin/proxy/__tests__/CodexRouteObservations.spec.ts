import { enableAutoUnmount, flushPromises, mount } from '@vue/test-utils'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { createI18n } from 'vue-i18n'
import en from '@/i18n/locales/en'
import { formatDateTime } from '@/utils/format'
import CodexTicketPoolDialog from '../CodexTicketPoolDialog.vue'

const { get, write } = vi.hoisted(() => ({ get: vi.fn(), write: vi.fn() }))
vi.mock('@/api/client', () => ({ apiClient: { get, post: write, put: write, patch: write, delete: write } }))

enableAutoUnmount(afterEach)
const endpoint = '/admin/accounts/codex-route-observations'
const matched = {
  observed_at: '2026-12-24T20:38:51Z', account_id: 42, model: 'gpt-6.3-astra', transport: 'ws',
  top_p: 1, safety_buffering: false, reasoning_tokens: 0, turn_state_present: true, matched: true
}
const observations = [
  matched,
  { ...matched, observed_at: '2026-12-24T20:37:51Z', account_id: 142, transport: 'http',
    top_p: 0, reasoning_tokens: 17, turn_state_present: false, matched: false },
  { ...matched, observed_at: '2026-12-24T20:36:51Z', safety_buffering: null, reasoning_tokens: null, matched: false },
  { ...matched, observed_at: '2026-12-24T20:35:51Z', account_id: 7, top_p: null, safety_buffering: true, matched: false }
]

beforeEach(() => {
  vi.clearAllMocks()
  get.mockImplementation(async (url: string) => {
    // Let the old dialog finish loading so failures describe the visible pool behavior.
    if (url === '/admin/proxies/codex-ticket-pool') return { data: { mode: 'all', proxy_ids: [] } }
    if (url === '/admin/proxies/all') return { data: [] }
    if (url === endpoint) return { data: { capacity: 256, items: observations } }
    throw new Error(`Unexpected GET ${url}`)
  })
})

async function openDialog() {
  const wrapper = mount(CodexTicketPoolDialog, {
    props: { show: false },
    global: {
      plugins: [createI18n({ legacy: false, locale: 'en', messages: { en } })],
      stubs: { teleport: true }
    }
  })
  expect(get).not.toHaveBeenCalled()
  await wrapper.setProps({ show: true })
  await flushPromises()
  return wrapper
}

describe('Codex route observations', () => {
  it('reads only the recent process window and offers no pool editing or active requests', async () => {
    const wrapper = await openDialog()
    expect(get.mock.calls.map(([url]) => url)).toEqual([endpoint])
    expect(wrapper.text()).toContain('256')
    expect(wrapper.text()).toMatch(/process|restart/i)
    expect(wrapper.text()).toMatch(/top_p\s*=\s*1/i)
    expect(wrapper.text()).toMatch(/safety_buffering\s*=\s*false/i)
    expect(wrapper.find('input[type="radio"], input[type="checkbox"]').exists()).toBe(false)
    for (const button of wrapper.findAll('button')) {
      expect(button.text() || button.attributes('aria-label') || button.attributes('title'))
        .toMatch(/^(close( modal)?|cancel|refresh)$/i)
    }
    expect(write).not.toHaveBeenCalled()
  })

  it('shows actual values, missing fields and a match indicator for each observation, newest first', async () => {
    const wrapper = await openDialog()
    const rows = wrapper.findAll('[data-testid="route-observation"]')
    expect(rows).toHaveLength(observations.length)
    const values = (field: string) => rows.map(row => row.get(`[data-field="${field}"]`).text())
    expect(values('account_id')).toEqual(['42', '142', '42', '7'])
    expect(values('observed_at')).toEqual(observations.map(item => formatDateTime(item.observed_at)))
    expect(rows[0].text()).toContain(matched.model)
    expect(values('transport').map(value => value.toLowerCase())).toEqual(['ws', 'http', 'ws', 'ws'])
    expect(values('top_p')).toEqual(['1', '0', '1', '—'])
    expect(values('safety_buffering')).toEqual(['false', 'false', '—', 'true'])
    expect(values('reasoning_tokens')).toEqual(['0', '17', '—', '0'])
    expect(values('turn_state_present')).toEqual(['true', 'false', 'true', 'true'])
    expect(values('matched')).toEqual(['Match', 'No match', 'No match', 'No match'])
  })

  it('filters by exact account ID locally, and clearing restores the same snapshot', async () => {
    const wrapper = await openDialog()
    const ids = () => wrapper.findAll('[data-field="account_id"]').map(cell => cell.text())
    expect(ids()).toEqual(['42', '142', '42', '7'])
    const filter = wrapper.get('[data-testid="route-account-filter"]')
    await filter.setValue('42')
    expect(ids()).toEqual(['42', '42'])
    await filter.setValue('')
    expect(ids()).toEqual(['42', '142', '42', '7'])
    expect(get).toHaveBeenCalledTimes(1)
    expect(write).not.toHaveBeenCalled()
  })

  it('replaces stale observations with an explicit empty state on refresh', async () => {
    const wrapper = await openDialog()
    expect(wrapper.text()).toContain(matched.model)
    get.mockResolvedValueOnce({ data: { capacity: 256, items: [] } })
    await wrapper.get('[data-testid="route-refresh"]').trigger('click')
    await flushPromises()
    expect(get.mock.calls.map(([url]) => url)).toEqual([endpoint, endpoint])
    expect(wrapper.text()).not.toContain(matched.model)
    expect(wrapper.text()).toMatch(/no (recent )?observations/i)
    expect(write).not.toHaveBeenCalled()
  })
})
