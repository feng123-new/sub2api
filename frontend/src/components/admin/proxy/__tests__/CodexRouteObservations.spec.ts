import { enableAutoUnmount, flushPromises, mount } from '@vue/test-utils'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { createI18n } from 'vue-i18n'
import en from '@/i18n/locales/en'
import { formatDateTime } from '@/utils/format'
import CodexTicketPoolDialog from '../CodexTicketPoolDialog.vue'

const { get, write } = vi.hoisted(() => ({ get: vi.fn(), write: vi.fn() }))
const put = vi.hoisted(() => vi.fn((...args: unknown[]) => write(...args)))
vi.mock('@/api/client', () => ({ apiClient: { get, post: write, put, patch: write, delete: write } }))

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


describe('Astra affinity', () => {
  const account = { id: 42, name: 'Selected account', platform: 'openai', type: 'oauth' }
  const affinityUrl = `/admin/accounts/${account.id}/astra-affinity`
  const proxy = {
    id: 83, name: 'Tokyo', protocol: 'socks5', host: 'proxy.invalid', port: 1080,
    username: 'private-user', password: 'private-password', status: 'active', expires_at: null,
    fallback_mode: 'none', expiry_warn_days: 7, created_at: matched.observed_at, updated_at: matched.observed_at
  } as const
  const proxies = [
    { ...proxy, id: 12, name: 'Osaka' }, proxy,
    { ...proxy, id: 26, name: 'Inactive exit', status: 'inactive' as const },
    { ...proxy, id: 37, name: 'Expired exit', expires_at: '2000-01-01T00:00:00Z' }
  ]

  async function openAccount(items: unknown[], type = 'oauth', proxyIds: number[] = []) {
    const settings = { enabled: false, proxy_ids: proxyIds, active_bindings: 5 }
    get.mockImplementation(async (url: string) => {
      if (url === endpoint) return { data: { capacity: 256, items } }
      if (url === affinityUrl) return { data: settings }
      throw new Error(`Unexpected GET ${url}`)
    })
    write.mockImplementation(async (_url: string, body: object) => ({ data: { ...settings, ...body } }))
    const props = { show: false, account: { ...account, type }, proxies }
    const wrapper = mount(CodexTicketPoolDialog, {
      props,
      global: {
        plugins: [createI18n({ legacy: false, locale: 'en', messages: { en } })],
        stubs: { teleport: true }
      }
    })
    await wrapper.setProps({ show: true })
    await flushPromises()
    return wrapper
  }

  it('account scopes history and statistics to the selected account in the shared window', async () => {
    const wrapper = await openAccount([
      { ...matched, affinity: 'reused', proxy_id: 83 },
      { ...observations[1], affinity: 'reused', proxy_id: 12 },
      { ...observations[2], affinity: 'saved', proxy_id: 83 }
    ])
    const rows = wrapper.findAll('[data-testid="route-observation"]')
    expect(rows.map(row => row.get('[data-field="account_id"]').text())).toEqual(['42', '42'])
    expect(wrapper.text()).toContain(account.name)
    expect(wrapper.find('[data-testid="route-account-filter"]').exists()).toBe(false)
    expect(rows[0].get('[data-field="proxy_id"]').text()).toContain('83')
    expect(rows[0].get('[data-field="affinity"]').text()).toMatch(/reus/i)
    expect(rows[1].get('[data-field="affinity"]').text()).toMatch(/sav/i)
    const stats = wrapper.get('[data-testid="route-stats"]')
    expect(stats.get('[data-field="total"]').text()).toBe('2')
    expect(stats.get('[data-field="matched"]').text()).toBe('1')
    expect(stats.get('[data-field="reused"]').text()).toBe('1')
    expect(stats.get('[data-field="active_bindings"]').text()).toBe('5')
    expect(get.mock.calls.map(([url]) => url).sort()).toEqual([endpoint, affinityUrl].sort())
    expect(write).not.toHaveBeenCalled()
  })

  it('refreshes binding count with account history while preserving unsaved checkbox edits', async () => {
    const wrapper = await openAccount([])
    const bindings = () => wrapper.get('[data-field="active_bindings"]').text()
    const enabled = () => wrapper.get<HTMLInputElement>('[data-testid="affinity-enabled"]')
    const selected = () => wrapper.get<HTMLInputElement>('[data-testid="affinity-proxies"] input[value="83"]')
    expect(bindings()).toBe('5')
    await enabled().setValue(true)
    await selected().setValue(true)

    get.mockImplementation(async (url: string) => {
      if (url === endpoint) return { data: { capacity: 256, items: [matched] } }
      if (url === affinityUrl) return { data: { enabled: false, proxy_ids: [], active_bindings: 8 } }
      throw new Error(`Unexpected GET ${url}`)
    })
    await wrapper.get('[data-testid="route-refresh"]').trigger('click')
    await flushPromises()

    expect(wrapper.get('[data-field="account_id"]').text()).toBe(String(account.id))
    expect(enabled().element.checked).toBe(true)
    expect(selected().element.checked).toBe(true)
    expect(write).not.toHaveBeenCalled()
    expect(bindings()).toBe('8')
  })

  it('account enables affinity and saves an eligible existing proxy by ID while waiting for observations', async () => {
    const wrapper = await openAccount([], 'apikey')
    expect(wrapper.get('[role="status"]').text()).toMatch(/wait|await/i)
    const toggle = wrapper.get<HTMLInputElement>('[data-testid="affinity-enabled"]')
    expect(toggle.element.checked).toBe(false)
    await toggle.setValue(true)
    const pool = wrapper.get('[data-testid="affinity-proxies"]')
    expect(pool.text()).toContain(proxy.name)
    expect(pool.text()).toContain(String(proxy.id))
    expect(pool.text()).not.toMatch(/Inactive exit|Expired exit/)
    expect(wrapper.html()).not.toMatch(/private-user|private-password/)
    await pool.get('input[type="checkbox"][value="83"]').setValue(true)
    expect(write).not.toHaveBeenCalled()
    await wrapper.get('[data-testid="affinity-save"]').trigger('click')
    await flushPromises()
    expect(put).toHaveBeenCalledWith(affinityUrl, { enabled: true, proxy_ids: [83] })
    expect(write).toHaveBeenCalledTimes(1)
    expect(get.mock.calls.every(([url]) => url === endpoint || url === affinityUrl)).toBe(true)
  })

  it('account can clear the saved pool to use the original proxy when only other accounts have observations', async () => {
    const wrapper = await openAccount([observations[1]], 'oauth', [83])
    expect(wrapper.find('[data-testid="route-observation"]').exists()).toBe(false)
    expect(wrapper.get('[role="status"]').text()).toMatch(/wait|await/i)
    await wrapper.get('[data-testid="affinity-enabled"]').setValue(true)
    const selected = wrapper.get<HTMLInputElement>('[data-testid="affinity-proxies"] input[value="83"]')
    expect(selected.element.checked).toBe(true)
    await selected.setValue(false)
    await wrapper.get('[data-testid="affinity-save"]').trigger('click')
    await flushPromises()
    expect(put).toHaveBeenCalledWith(affinityUrl, { enabled: true, proxy_ids: [] })
  })
})
