import { enableAutoUnmount, flushPromises, mount } from '@vue/test-utils'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { createI18n } from 'vue-i18n'
import en from '@/i18n/locales/en'
import type { AccountListItem } from '@/types'
import { formatDateTime } from '@/utils/format'
import CodexTicketDialog from '../CodexTicketDialog.vue'

const { get, write } = vi.hoisted(() => ({ get: vi.fn(), write: vi.fn() }))
vi.mock('@/api/client', () => ({ apiClient: { get, post: write, put: write, patch: write, delete: write } }))

enableAutoUnmount(afterEach)
const account = { id: 42, name: 'History account' } as AccountListItem
const model = 'gpt-6-astra'
const endpoint = `/admin/accounts/${account.id}/codex-ticket-history`
const attempt = {
  id: 81, account_id: account.id, model, occurred_at: '2026-12-24T19:12:31Z',
  outcome: 'success', trigger: 'automatic', http_status: 200, duration_ms: 37, ticket_length: 120
}
const history = { items: [attempt], total: 1, page: 1, page_size: 20 }

beforeEach(() => {
  vi.clearAllMocks()
  get.mockImplementation(async (url: string) => {
    if (url === endpoint) return { data: history }
    // The legacy dialog waits for this second GET before displaying any records.
    if (url === `/admin/accounts/${account.id}/codex-ticket-binding`) {
      return { data: { active: false, pin: null, enabled: false, model_enabled: false, last_check: {} } }
    }
    throw new Error(`Unexpected GET ${url}`)
  })
})

async function openHistory() {
  const wrapper = mount(CodexTicketDialog, {
    props: { show: false, account, model },
    global: {
      plugins: [createI18n({ legacy: false, locale: 'en', messages: { en } })],
      stubs: { teleport: true }
    }
  })
  await wrapper.setProps({ show: true })
  await flushPromises()
  return wrapper
}

describe('Codex ticket history', () => {
  it('renders historical metadata from the account and model history GET alone', async () => {
    const wrapper = await openHistory()
    expect(wrapper.text()).toContain(account.name)
    expect(wrapper.text()).toContain(formatDateTime(attempt.occurred_at))
    expect(wrapper.text()).toContain(en.admin.accounts.codexTicket.success)
    expect(wrapper.text()).toContain('HTTP 200')
    expect(get).toHaveBeenCalledWith(endpoint, expect.objectContaining({
      params: expect.objectContaining({ model, page: 1 })
    }))
    expect(get.mock.calls.map(([url]) => url)).toEqual([endpoint])
    expect(wrapper.find('[data-testid="current-ticket-state"]').exists()).toBe(false)
    expect(write).not.toHaveBeenCalled()
  })

  it('never offers material, copy, validation, pin, probe, harvest or participation actions, even on successes', async () => {
    const wrapper = await openHistory()
    const checkReadOnly = () => {
      expect(wrapper.text()).toContain(formatDateTime(attempt.occurred_at))
      const actions = wrapper.findAll('button, a, [role="button"]').map(control =>
        control.text() || control.attributes('aria-label') || control.attributes('title') || ''
      )
      const navigation = /^(close( modal)?|refresh|requests|successful tickets|previous( page)?|next( page)?|‹|›)$/i
      expect.soft(actions.filter(label => !navigation.test(label))).toEqual([])
      expect.soft(wrapper.find('textarea, input[type="checkbox"], input[type="radio"], [role="switch"]').exists()).toBe(false)
    }
    checkReadOnly()
    const successes = wrapper.findAll('button').find(button => button.text() === 'Successful tickets')
    if (successes) {
      await successes.trigger('click')
      await flushPromises()
      checkReadOnly()
    }
    expect(get.mock.calls.every(([url]) => url === endpoint)).toBe(true)
    expect(write).not.toHaveBeenCalled()
  })

  it('ignores unexpected material and legacy live status fields alongside the history page', async () => {
    get.mockResolvedValueOnce({ data: {
      ...history,
      items: [{ ...attempt, ticket: 'excluded-material-marker', turn_state: 'excluded-state-marker' }],
      manual_available: true,
      ticket_status: { model, validation_rejected: true }
    } })
    const wrapper = await openHistory()
    expect(wrapper.text()).toContain(formatDateTime(attempt.occurred_at))
    expect(wrapper.html()).not.toMatch(/excluded-(material|state)-marker/)
    expect(wrapper.text()).not.toMatch(/current ticket|try again|business requests|participates/i)
    expect(write).not.toHaveBeenCalled()
  })
})
