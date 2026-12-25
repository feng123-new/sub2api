import { enableAutoUnmount, flushPromises, mount } from '@vue/test-utils'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { createI18n } from 'vue-i18n'
import en from '@/i18n/locales/en'
import zh from '@/i18n/locales/zh'
import { formatDateTime } from '@/utils/format'
import CodexTicketPoolDialog from '../CodexTicketPoolDialog.vue'

const { get, write } = vi.hoisted(() => ({ get: vi.fn(), write: vi.fn() }))
const put = vi.hoisted(() => vi.fn((...args: unknown[]) => write(...args)))
vi.mock('@/api/client', () => ({ apiClient: { get, post: write, put, patch: write, delete: write } }))

const { getAstraProbe, startAstraProbe, stopAstraProbe } = vi.hoisted(() => ({
  getAstraProbe: vi.fn(), startAstraProbe: vi.fn(), stopAstraProbe: vi.fn()
}))
const { getAstraRetention, updateAstraRetention, releaseAstraBinding } = vi.hoisted(() => ({
  getAstraRetention: vi.fn(), updateAstraRetention: vi.fn(), releaseAstraBinding: vi.fn()
}))
vi.mock('@/api/admin/accounts', async importOriginal => ({
  ...await importOriginal<typeof import('@/api/admin/accounts')>(),
  getAstraProbe, startAstraProbe, stopAstraProbe,
  getAstraRetention, updateAstraRetention, releaseAstraBinding
}))

const idleProbe = {
  running: false, attempts: 0, successes: 0, matches: 0, proxy_id: 0, preferred_proxy_id: 0,
  top_p_1_count: 0, top_p_098_count: 0, safety_false_count: 0, safety_true_count: 0, safety_missing_count: 0,
  duration_ms: 0, outcome: '', top_p: null, safety_buffering: null, last_checked_at: null, next_check_at: null
}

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
  getAstraRetention.mockReset().mockResolvedValue({
    items: [], selected_id: '', current_id: '', auto_switch_seconds: 300, next_switch_at: null
  })
  updateAstraRetention.mockReset()
  releaseAstraBinding.mockReset()
  getAstraProbe.mockReset().mockResolvedValue(idleProbe)
  startAstraProbe.mockReset().mockImplementation(async () => {
    const running = { ...idleProbe, running: true }
    getAstraProbe.mockResolvedValue(running)
    return running
  })
  stopAstraProbe.mockReset().mockImplementation(async () => {
    const stopped = { ...idleProbe, outcome: 'stopped' }
    getAstraProbe.mockResolvedValue(stopped)
    return stopped
  })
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

  async function openAccount(
    items: unknown[], type = 'oauth', proxyIds: number[] = [], enabled = false, locale = 'en'
  ) {
    const settings = { enabled, proxy_ids: proxyIds, active_bindings: 5 }
    get.mockImplementation(async (url: string) => {
      if (url === endpoint) return { data: { capacity: 256, items } }
      if (url === affinityUrl) return { data: settings }
      throw new Error(`Unexpected GET ${url}`)
    })
    write.mockImplementation(async (_url: string, body: object) => ({ data: { ...settings, ...body } }))
    const props = { show: false, account: { ...account, type, proxy_id: 12 }, proxies }
    const wrapper = mount(CodexTicketPoolDialog, {
      props,
      global: {
        plugins: [createI18n({ legacy: false, locale, messages: { en, zh } })],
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

  describe('Astra retention', () => {
    const panel = '[data-testid="astra-retention"]'
    const entry = '[data-testid="retention-entry"]'
    const select = '[data-testid="retention-select"]'
    const release = '[data-testid="retention-release"]'
    const auto = '[data-testid="retention-auto"]'
    const interval = '[data-testid="retention-interval"]'
    const apply = '[data-testid="retention-apply"]'
    const refresh = '[data-testid="retention-refresh"]'
    const tokyo = {
      id: 'ab31cdef0123456789abcdef0123a8f1', proxy_id: 83, reuse_count: 47,
      saved_at: '2026-12-24T19:04:11Z', last_used_at: '2026-12-24T20:33:19Z',
      expires_at: '2026-12-24T21:33:19Z'
    }
    const osaka = {
      id: 'cd42fedcba9876543210fedcba98b9e2', proxy_id: 12, reuse_count: 68,
      saved_at: '2026-12-24T19:16:14Z', last_used_at: '2026-12-24T20:37:22Z',
      expires_at: '2026-12-24T21:37:22Z'
    }
    const pool = {
      items: [tokyo, osaka], selected_id: '', current_id: osaka.id, auto_switch_seconds: 300,
      next_switch_at: '2026-12-24T20:39:28Z'
    }
    const openPool = (type = 'oauth') => openAccount([{ ...matched, proxy_id: 83 }], type, [83, 12], true, 'zh')
    type Dialog = Awaited<ReturnType<typeof openPool>>
    function row(wrapper: Dialog, name: string) {
      const found = wrapper.findAll(entry).find(item => item.text().includes(name))
      if (!found) throw new Error(`Missing retention entry for ${name}`)
      return found
    }

    beforeEach(() => {
      vi.useFakeTimers({ now: new Date(matched.observed_at) })
      getAstraRetention.mockResolvedValue(pool)
    })
    afterEach(() => {
      vi.useRealTimers()
    })

    it('shows retention before history with masked IDs, proxy details and a live countdown', async () => {
      const wrapper = await openPool()
      expect(getAstraRetention.mock.calls).toEqual([[account.id]])
      const section = wrapper.get(panel)
      expect(section.isVisible()).toBe(true)
      expect(section.text()).toContain('粘性对话保留池')
      expect(section.element.compareDocumentPosition(wrapper.get('[data-testid="route-stats"]').element)
        & Node.DOCUMENT_POSITION_FOLLOWING).toBeTruthy()
      expect(section.findAll(entry)).toHaveLength(2)
      for (const [name, item] of [['Tokyo', tokyo], ['Osaka', osaka]] as const) {
        const text = row(wrapper, name).text()
        expect(text).toContain(String(item.proxy_id))
        expect(text).toMatch(new RegExp(`${item.id.slice(0, 4)}|${item.id.slice(-4)}`))
        expect(section.html()).not.toContain(item.id)
        expect(text).toContain(formatDateTime(item.saved_at))
        expect(text).toContain(formatDateTime(item.last_used_at))
        expect(text).toMatch(new RegExp(`复用\\D*${item.reuse_count}(?!\\d)`))
      }
      expect(section.html()).not.toMatch(/private-user|private-password/)
      expect(row(wrapper, 'Osaka').text()).toMatch(/当前|生效/)
      expect(section.text()).toMatch(/剩余|倒计时|下次切换/)
      expect(section.text()).toMatch(/37\s*(秒|s)|00:37/)
      await vi.advanceTimersByTimeAsync(1000)
      expect(section.text()).toMatch(/36\s*(秒|s)|00:36/)
      expect(updateAstraRetention).not.toHaveBeenCalled()
    })

    it('selects and switches retention routes for new conversations only, then returns to auto', async () => {
      const wrapper = await openPool('apikey')
      const section = wrapper.get(panel)
      expect(section.text()).toMatch(/同一?账号|本账号|当前账号|该账号/)
      expect(section.text()).toMatch(/显式/)
      expect(section.text()).toMatch(/新(?:对话|会话)/)
      expect(section.text()).toMatch(/(?:已有|现有|原有|当前|旧)(?:对话|会话).{0,24}(?:不变|不受影响|粘性|亲和|保持|继续)/)
      expect(section.text()).toMatch(/不(?:会)?复制.{0,24}(?:会话|对话|session).{0,20}(?:令牌|token)/i)
      // The matching Tokyo observation must not override the server's current Osaka route.
      expect(row(wrapper, 'Osaka').text()).toMatch(/当前|生效/)
      expect(updateAstraRetention).not.toHaveBeenCalled()
      for (const [name, item] of [['Tokyo', tokyo], ['Osaka', osaka]] as const) {
        const manual = { ...pool, selected_id: item.id, current_id: item.id, next_switch_at: null }
        updateAstraRetention.mockResolvedValueOnce(manual)
        getAstraRetention.mockResolvedValue(manual)
        await row(wrapper, name).get(select).trigger('click')
        await flushPromises()
        expect(updateAstraRetention).toHaveBeenLastCalledWith(account.id, {
          selected_id: item.id, auto_switch_seconds: 300
        })
        expect(row(wrapper, name).text()).toMatch(/已选|手动|当前|生效/)
      }
      updateAstraRetention.mockResolvedValueOnce(pool)
      getAstraRetention.mockResolvedValue(pool)
      await section.get(auto).trigger('click')
      await flushPromises()
      expect(updateAstraRetention).toHaveBeenCalledTimes(3)
      expect(updateAstraRetention).toHaveBeenLastCalledWith(account.id, { selected_id: '', auto_switch_seconds: 300 })
      expect(section.text()).toMatch(/37\s*(秒|s)|00:37/)
      expect(wrapper.props('account')).toMatchObject({ proxy_id: 12 })
      expect(releaseAstraBinding).not.toHaveBeenCalled()
      expect(write).not.toHaveBeenCalled()
    })

    it('prevents retention writes until affinity is enabled', async () => {
      const wrapper = await openAccount([], 'oauth', [83], false)
      const save = () => wrapper.get<HTMLButtonElement>(apply)
      await wrapper.get(interval).setValue('15')
      expect(save().element.disabled).toBe(true)
      await save().trigger('click')

      await wrapper.get('[data-testid="affinity-enabled"]').setValue(true)
      expect(save().element.disabled).toBe(true)
      await save().trigger('click')
      expect(updateAstraRetention).not.toHaveBeenCalled()
      expect(write).not.toHaveBeenCalled()

      await wrapper.get('[data-testid="affinity-save"]').trigger('click')
      await flushPromises()
      expect(put).toHaveBeenCalledWith(affinityUrl, { enabled: true, proxy_ids: [83] })
      expect(save().element.disabled).toBe(false)
    })

    it('persists retention seconds including off and both limits independently of the probe', async () => {
      const wrapper = await openPool()
      const seconds = () => wrapper.get<HTMLInputElement>(interval)
      expect(seconds().element.value).toBe('300')
      for (const value of ['-1', '14', '15.5', '86401']) {
        await seconds().setValue(value)
        await wrapper.get(apply).trigger('click')
        await flushPromises()
        expect(updateAstraRetention).not.toHaveBeenCalled()
      }
      for (const value of [15, 86400, 0]) {
        const saved = {
          ...pool, auto_switch_seconds: value,
          next_switch_at: value ? new Date(Date.now() + value * 1000).toISOString() : null
        }
        await seconds().setValue(String(value))
        updateAstraRetention.mockResolvedValueOnce(saved)
        await wrapper.get(apply).trigger('click')
        await flushPromises()
        expect(updateAstraRetention).toHaveBeenLastCalledWith(account.id, { selected_id: '', auto_switch_seconds: value })
        getAstraRetention.mockResolvedValue(saved)
        await wrapper.setProps({ show: false })
        await wrapper.setProps({ show: true })
        await flushPromises()
        expect(seconds().element.value).toBe(String(value))
      }
      expect(updateAstraRetention).toHaveBeenCalledTimes(3)
      expect(wrapper.get(panel).text()).toMatch(/关闭|停用|不自动切换/)
      expect(startAstraProbe).not.toHaveBeenCalled()
      expect(stopAstraProbe).not.toHaveBeenCalled()
      expect(write).not.toHaveBeenCalled()
    })

    it('waits for two distinct available retention proxies and refreshes without selecting a match', async () => {
      getAstraRetention.mockResolvedValue({
        ...pool, items: [tokyo, { ...osaka, proxy_id: 83 }], current_id: tokyo.id, next_switch_at: null
      })
      const wrapper = await openPool()
      const section = wrapper.get(panel)
      expect(section.findAll(entry)).toHaveLength(2)
      expect(section.text()).toMatch(/(?:至少|需要|不足).{0,16}(?:2|两).{0,16}代理/)
      await vi.advanceTimersByTimeAsync(301_000)
      expect(section.text()).not.toContain('Osaka')
      getAstraRetention.mockClear().mockResolvedValue(pool)
      await section.get(refresh).trigger('click')
      await flushPromises()
      expect(getAstraRetention.mock.calls).toEqual([[account.id]])
      expect(row(wrapper, 'Osaka').text()).toMatch(/当前|生效/)
      expect(updateAstraRetention).not.toHaveBeenCalled()
      expect(releaseAstraBinding).not.toHaveBeenCalled()
    })

    it('releases only the chosen retention binding and renders the returned pool', async () => {
      getAstraRetention.mockResolvedValue({ ...pool, selected_id: osaka.id, next_switch_at: null })
      const wrapper = await openPool()
      const remaining = { ...pool, items: [tokyo], current_id: tokyo.id, next_switch_at: null }
      releaseAstraBinding.mockResolvedValueOnce(remaining)
      getAstraRetention.mockResolvedValue(remaining)
      await row(wrapper, 'Osaka').get(release).trigger('click')
      await flushPromises()
      expect(releaseAstraBinding.mock.calls).toEqual([[account.id, osaka.id]])
      expect(wrapper.findAll(entry)).toHaveLength(1)
      expect(row(wrapper, 'Tokyo').text()).toMatch(/当前|生效/)
      expect(updateAstraRetention).not.toHaveBeenCalled()
      expect(write).not.toHaveBeenCalled()
    })

    it('omits retention reads and controls from global observations even after filtering', async () => {
      const wrapper = await openDialog()
      expect(wrapper.find(panel).exists()).toBe(false)
      await wrapper.get('[data-testid="route-account-filter"]').setValue('42')
      await wrapper.get('[data-testid="route-refresh"]').trigger('click')
      await vi.advanceTimersByTimeAsync(120_000)
      expect(wrapper.find(`${panel}, [data-testid^="retention-"]`).exists()).toBe(false)
      expect(getAstraRetention).not.toHaveBeenCalled()
      expect(updateAstraRetention).not.toHaveBeenCalled()
      expect(releaseAstraBinding).not.toHaveBeenCalled()
    })

    it.each(['close', 'switch', 'unmount'])('discards stale retention polling on %s', async action => {
      const wrapper = await openPool()
      expect(getAstraRetention).toHaveBeenCalledWith(account.id)
      getAstraRetention.mockClear()
      let resolveOld!: (snapshot: typeof pool) => void
      const pending = new Promise<typeof pool>(resolve => { resolveOld = resolve })
      getAstraRetention.mockImplementationOnce(() => pending)
      await vi.advanceTimersByTimeAsync(60_000)
      expect(getAstraRetention).toHaveBeenCalledWith(account.id)
      getAstraRetention.mockClear()
      if (action === 'switch') {
        const other = { ...account, id: 142, name: 'Other account' }
        get.mockImplementation(async (url: string) => {
          if (url === endpoint) return { data: { capacity: 256, items: [] } }
          if (url === `/admin/accounts/${other.id}/astra-affinity`) {
            return { data: { enabled: true, proxy_ids: [12], active_bindings: 0 } }
          }
          throw new Error(`Unexpected GET ${url}`)
        })
        getAstraRetention.mockResolvedValue({
          items: [], selected_id: '', current_id: '', auto_switch_seconds: 0, next_switch_at: null
        })
        await wrapper.setProps({ account: other })
        await flushPromises()
        expect(getAstraRetention).toHaveBeenCalledWith(other.id)
      } else if (action === 'close') {
        await wrapper.setProps({ show: false })
      } else {
        wrapper.unmount()
      }
      resolveOld(pool)
      await flushPromises()
      if (action === 'switch') {
        expect(wrapper.findAll(entry)).toHaveLength(0)
        expect(wrapper.get<HTMLInputElement>(interval).element.value).toBe('0')
      }
      await vi.advanceTimersByTimeAsync(120_000)
      expect(getAstraRetention).not.toHaveBeenCalledWith(account.id)
      expect(updateAstraRetention).not.toHaveBeenCalled()
      expect(releaseAstraBinding).not.toHaveBeenCalled()
    })

    it('provides named, keyboard-accessible retention controls and numeric input on mobile', async () => {
      getAstraRetention.mockResolvedValue({ ...pool, selected_id: osaka.id, next_switch_at: null })
      const wrapper = await openPool()
      const section = wrapper.get(panel)
      const input = section.get<HTMLInputElement>(interval).element
      expect(input.type === 'number' || input.inputMode === 'numeric').toBe(true)
      const label = input.getAttribute('aria-label') || input.labels?.[0]?.textContent
      expect(label).toMatch(/秒/)
      for (const selector of [select, release, auto, apply, refresh]) {
        const controls = section.findAll<HTMLButtonElement>(selector)
        expect(controls).toHaveLength(selector === select || selector === release ? 2 : 1)
        for (const control of controls) {
          expect(control.isVisible()).toBe(true)
          expect(control.element.tagName).toBe('BUTTON')
          expect(control.element.tabIndex).toBeGreaterThanOrEqual(0)
          expect(control.attributes('aria-label') || control.text()).toMatch(/\S/)
        }
      }
    })
  })

  describe('Astra monitor', () => {
    const start = '[data-testid="astra-probe-start"]'
    const stop = '[data-testid="astra-probe-stop"]'
    const status = '[data-testid="astra-probe-status"]'
    const match = '[data-testid="astra-probe-match"]'
    const healthy = {
      running: true, attempts: 3, successes: 2, matches: 1, proxy_id: 83, preferred_proxy_id: 83,
      top_p_1_count: 1, top_p_098_count: 1, safety_false_count: 1, safety_true_count: 1, safety_missing_count: 0,
      duration_ms: 317, outcome: 'ok', top_p: 1, safety_buffering: false,
      last_checked_at: matched.observed_at, next_check_at: '2026-12-24T20:39:51Z'
    }

    beforeEach(() => {
      vi.useFakeTimers({ now: new Date(matched.observed_at) })
    })
    afterEach(() => {
      vi.useRealTimers()
    })

    const breakdown = '[data-testid="astra-probe-breakdown"]'
    const metrics = {
      top_p_1_count: /\b7\D*58\.3%/,
      top_p_098_count: /\b5\D*41\.7%/,
      safety_false_count: /\b6\D*50%/,
      safety_true_count: /\b4\D*33\.3%/,
      safety_missing_count: /\b2\D*16\.7%/,
      matches: /\b3\D*25%/
    }

    it.each([
      { locale: 'en', running: true, title: 'Successful probes this run' },
      { locale: 'zh', running: false, title: '本轮成功响应分布' }
    ])('probe breakdown uses successes and separates missing from false (running: $running)', async ({ locale, running, title }) => {
      getAstraProbe.mockResolvedValue({
        ...healthy, running, attempts: 15, successes: 12, matches: 3,
        top_p_1_count: 7, top_p_098_count: 5, safety_false_count: 6, safety_true_count: 4, safety_missing_count: 2,
        outcome: running ? 'ok' : 'stopped', next_check_at: running ? healthy.next_check_at : null
      })
      const wrapper = await openAccount([], 'oauth', [83], true, locale)
      const panel = wrapper.get(breakdown)
      expect(panel.isVisible()).toBe(true)
      expect(panel.text()).toContain(title)
      if (locale === 'zh') expect(panel.text()).toContain('未返回')
      for (const [field, expected] of Object.entries(metrics)) {
        expect(panel.get(`[data-field="${field}"]`).text()).toMatch(expected)
      }
    })

    it('probe breakdown shows zero counts and a dash for every percentage without successes', async () => {
      getAstraProbe.mockResolvedValue({ ...idleProbe, running: true, attempts: 2 })
      const wrapper = await openAccount([], 'oauth', [83], true)
      const panel = wrapper.get(breakdown)
      expect(panel.text()).not.toMatch(/NaN|Infinity|%/)
      for (const field of Object.keys(metrics)) {
        expect(panel.get(`[data-field="${field}"]`).text()).toMatch(/\b0\D*—/)
      }
    })

    it('never loads or runs a probe or shows controls in global observations, even when filtered', async () => {
      const wrapper = await openDialog()
      expect(wrapper.find('[data-testid^="astra-probe-"]').exists()).toBe(false)
      await wrapper.get('[data-testid="route-account-filter"]').setValue('42')
      await wrapper.get('[data-testid="route-refresh"]').trigger('click')
      await vi.advanceTimersByTimeAsync(120_000)
      expect(wrapper.find('[data-testid^="astra-probe-"]').exists()).toBe(false)
      expect(getAstraProbe).not.toHaveBeenCalled()
      expect(startAstraProbe).not.toHaveBeenCalled()
      expect(stopAstraProbe).not.toHaveBeenCalled()
      expect(write).not.toHaveBeenCalled()
    })

    it('disables probe start until enabled affinity and a nonempty pool are both saved', async () => {
      const wrapper = await openAccount([], 'apikey', [83])
      const disabled = () => wrapper.get<HTMLButtonElement>(start).element.matches(':disabled')
      expect(disabled()).toBe(true)
      await wrapper.get('[data-testid="affinity-enabled"]').setValue(true)
      expect(disabled()).toBe(true)
      const selected = '[data-testid="affinity-proxies"] input[value="83"]'
      await wrapper.get(selected).setValue(false)
      await wrapper.get('[data-testid="affinity-save"]').trigger('click')
      await vi.advanceTimersByTimeAsync(0)
      expect(put).toHaveBeenLastCalledWith(affinityUrl, { enabled: true, proxy_ids: [] })
      expect(disabled()).toBe(true)
      await wrapper.get(selected).setValue(true)
      expect(disabled()).toBe(true)
      await wrapper.get('[data-testid="affinity-save"]').trigger('click')
      await vi.advanceTimersByTimeAsync(0)
      expect(put).toHaveBeenLastCalledWith(affinityUrl, { enabled: true, proxy_ids: [83] })
      expect(disabled()).toBe(false)
      expect(startAstraProbe).not.toHaveBeenCalled()
    })

    it.each(['oauth', 'apikey'])('starts and stops a quota-consuming probe only on explicit %s account clicks', async type => {
      const wrapper = await openAccount([], type, [83], true)
      await vi.advanceTimersByTimeAsync(120_000)
      expect(getAstraProbe).toHaveBeenCalledWith(account.id)
      expect(wrapper.text()).toMatch(/quota/i)
      expect(startAstraProbe).not.toHaveBeenCalled()
      expect(stopAstraProbe).not.toHaveBeenCalled()
      await wrapper.get(start).trigger('click')
      await vi.advanceTimersByTimeAsync(0)
      expect(startAstraProbe.mock.calls).toEqual([[account.id]])
      expect(wrapper.get(status).text()).toMatch(/running|monitoring/i)
      expect(stopAstraProbe).not.toHaveBeenCalled()
      await wrapper.get(stop).trigger('click')
      await vi.advanceTimersByTimeAsync(0)
      expect(stopAstraProbe.mock.calls).toEqual([[account.id]])
      expect(wrapper.get<HTMLButtonElement>(start).element.matches(':disabled')).toBe(false)
      const reads = getAstraProbe.mock.calls.length
      await vi.advanceTimersByTimeAsync(120_000)
      expect(getAstraProbe).toHaveBeenCalledTimes(reads)
      expect(startAstraProbe).toHaveBeenCalledTimes(1)
      expect(write).not.toHaveBeenCalled()
    })

    it('shows the account default and preferred healthy proxy separately and treats a probe match as an alert only', async () => {
      getAstraProbe.mockResolvedValue(healthy)
      const wrapper = await openAccount([], 'oauth', [83], true)
      const summary = () => wrapper.get(status).text()
      expect(summary()).toMatch(/(?:default|original|account)\D*?(?:Osaka|#?12\b)/i)
      expect(summary()).toMatch(/(?:preferred|healthy|selected)\D*?(?:Tokyo|#?83\b)/i)
      expect(wrapper.get(match).text()).toMatch(/match/i)
      expect(wrapper.get(match).text()).not.toMatch(/no match|unmatched/i)
      expect(wrapper.get<HTMLButtonElement>(stop).element.matches(':disabled')).toBe(false)
      const reads = getAstraProbe.mock.calls.length
      // A later non-match must not keep the alert just because the cumulative match count is positive.
      getAstraProbe.mockResolvedValue({ ...healthy, attempts: 4, successes: 3, top_p: 0 })
      await vi.advanceTimersByTimeAsync(60_000)
      expect(getAstraProbe.mock.calls.length).toBeGreaterThan(reads)
      expect(wrapper.find(match).exists()).toBe(false)
      expect(wrapper.get<HTMLButtonElement>(stop).element.matches(':disabled')).toBe(false)
      expect(wrapper.props('account')).toMatchObject({ proxy_id: 12 })
      expect(startAstraProbe).not.toHaveBeenCalled()
      expect(stopAstraProbe).not.toHaveBeenCalled()
      expect(write).not.toHaveBeenCalled()
    })

    it('reflects probe cancellation when changed affinity is saved, not while editing', async () => {
      getAstraProbe.mockResolvedValue(healthy)
      const wrapper = await openAccount([], 'oauth', [83], true)
      await wrapper.get('[data-testid="affinity-proxies"] input[value="12"]').setValue(true)
      expect(wrapper.get<HTMLButtonElement>(stop).element.matches(':disabled')).toBe(false)
      expect(stopAstraProbe).not.toHaveBeenCalled()
      write.mockImplementationOnce(async (_url: string, body: object) => {
        getAstraProbe.mockResolvedValue(idleProbe)
        return { data: { ...body, active_bindings: 0 } }
      })
      await wrapper.get('[data-testid="affinity-save"]').trigger('click')
      await vi.advanceTimersByTimeAsync(0)
      expect(put).toHaveBeenCalledWith(affinityUrl, { enabled: true, proxy_ids: [83, 12] })
      expect(wrapper.get<HTMLButtonElement>(start).element.matches(':disabled')).toBe(false)
      expect(wrapper.find(match).exists()).toBe(false)
      const reads = getAstraProbe.mock.calls.length
      await vi.advanceTimersByTimeAsync(120_000)
      expect(getAstraProbe).toHaveBeenCalledTimes(reads)
      expect(startAstraProbe).not.toHaveBeenCalled()
    })

    it.each(['close', 'switch'])('cleans up probe polling on %s without stopping the account job', async action => {
      getAstraProbe.mockResolvedValue(healthy)
      const wrapper = await openAccount([], 'oauth', [83], true)
      expect(getAstraProbe).toHaveBeenCalledWith(account.id)
      getAstraProbe.mockClear()
      await vi.advanceTimersByTimeAsync(60_000)
      expect(getAstraProbe).toHaveBeenCalledWith(account.id)
      getAstraProbe.mockClear()
      if (action === 'close') {
        await wrapper.setProps({ show: false })
        expect(getAstraProbe).not.toHaveBeenCalled()
      } else {
        const other = { ...account, id: 142, name: 'Other account' }
        get.mockImplementation(async (url: string) => {
          if (url === endpoint) return { data: { capacity: 256, items: [] } }
          if (url === `/admin/accounts/${other.id}/astra-affinity`) {
            return { data: { enabled: true, proxy_ids: [12], active_bindings: 0 } }
          }
          throw new Error(`Unexpected GET ${url}`)
        })
        getAstraProbe.mockResolvedValue(idleProbe)
        await wrapper.setProps({ account: other })
        await vi.advanceTimersByTimeAsync(0)
        expect(getAstraProbe.mock.calls).toEqual([[other.id]])
        expect(wrapper.find(match).exists()).toBe(false)
        expect(wrapper.get<HTMLButtonElement>(start).element.matches(':disabled')).toBe(false)
      }
      getAstraProbe.mockClear()
      await vi.advanceTimersByTimeAsync(120_000)
      expect(getAstraProbe).not.toHaveBeenCalled()
      expect(stopAstraProbe).not.toHaveBeenCalled()
      expect(startAstraProbe).not.toHaveBeenCalled()
      expect(write).not.toHaveBeenCalled()
    })
  })
})
