<template>
  <section
    data-testid="astra-retention" :aria-label="t('admin.accounts.astraRetention.title')"
    class="min-w-0 space-y-2 rounded-xl border border-primary-200 p-3 text-xs leading-relaxed dark:border-primary-800"
  >
    <div class="flex flex-wrap items-center gap-2">
      <h4 class="text-sm font-semibold">{{ t('admin.accounts.astraRetention.title') }}</h4>
      <span v-if="pool" class="rounded-md bg-primary-50 px-2 py-0.5 font-medium text-primary-800 dark:bg-primary-900/40 dark:text-primary-200">
        {{ t('admin.accounts.astraRetention.count', { count: entries.length + inactive.length }) }}
      </span>
      <button
        type="button" data-testid="retention-refresh" class="btn btn-secondary btn-sm ml-auto min-h-9"
        :disabled="writing || saving || reading" @click="readPool"
      >{{ t('common.refresh') }}</button>
    </div>
    <p>{{ t('admin.accounts.astraRetention.scope') }}</p>
    <p v-if="error" role="alert" class="text-red-600 dark:text-red-400">{{ t(`admin.accounts.astraRetention.${error}`) }}</p>
    <p v-else-if="!pool" aria-live="polite">{{ t('common.loading') }}</p>
    <template v-if="pool">
      <div class="flex min-w-0 flex-wrap items-center gap-x-4 gap-y-1 rounded-lg bg-gray-50 px-2 py-1.5 dark:bg-dark-700">
        <span>{{ t('admin.accounts.astraRetention.defaultProxy') }} · {{ defaultProxyId === null ? t('admin.accounts.astraProbe.direct') : defaultProxyId ? `#${defaultProxyId}` : '—' }}</span>
        <span class="min-w-0 break-words font-medium">
          {{ t('admin.accounts.astraRetention.activeProxy') }} · {{ current ? proxyLabel(current.proxy_id) : '—' }}
        </span>
        <span class="font-semibold">{{ pool.selected_id ? t('admin.accounts.astraRetention.manual') : t('admin.accounts.astraRetention.automatic') }}</span>
        <span v-if="!pool.auto_switch_seconds">{{ t('admin.accounts.astraRetention.off') }}</span>
        <span v-else-if="!pool.selected_id && canRotate && pool.next_switch_at" class="tabular-nums">
          {{ t('admin.accounts.astraRetention.next', { time: remaining(pool.next_switch_at) }) }}
        </span>
      </div>
      <div class="flex flex-wrap items-center gap-2">
        <label class="flex min-w-0 flex-wrap items-center gap-1.5 font-medium">
          {{ t('admin.accounts.astraRetention.interval') }}
          <input
            type="number" inputmode="numeric" min="0" max="86400" step="1" data-testid="retention-interval"
            class="input h-9 w-24 px-2 py-1 tabular-nums" :value="draft ?? pool.auto_switch_seconds"
            :disabled="writing || saving" :aria-invalid="!validInterval" @input="editInterval"
          />
        </label>
        <button
          type="button" data-testid="retention-apply" class="btn btn-primary btn-sm min-h-9"
          :disabled="locked || !validInterval || !selectionValid" @click="change('apply')"
        >{{ t('admin.accounts.astraRetention.apply') }}</button>
        <button
          type="button" data-testid="retention-auto" class="btn btn-secondary btn-sm min-h-9"
          :disabled="locked || !pool.selected_id" @click="change('auto')"
        >{{ t('admin.accounts.astraRetention.auto') }}</button>
        <span v-if="applied" aria-live="polite" class="text-emerald-700 dark:text-emerald-300">{{ t('admin.accounts.astraRetention.applied') }}</span>
      </div>
      <p :class="validInterval ? 'text-gray-600 dark:text-gray-400' : 'text-red-600 dark:text-red-400'">
        {{ t('admin.accounts.astraRetention.range') }}
      </p>
      <p v-if="!canRotate" class="font-medium text-amber-800 dark:text-amber-300">{{ t('admin.accounts.astraRetention.waiting') }}</p>
      <p v-if="!entries.length && !inactive.length" class="py-2">{{ t('admin.accounts.astraRetention.empty') }}</p>
      <div
        v-for="group in groups" :key="group.kind" :data-testid="group.kind === 'inactive' ? 'retention-inactive' : undefined"
        class="min-w-0 space-y-2"
      >
        <div v-if="group.kind === 'inactive'" class="space-y-1 text-amber-800 dark:text-amber-300">
          <h5 class="font-semibold">{{ t('admin.accounts.astraRetention.inactive') }} ({{ group.items.length }})</h5>
          <p>{{ t('admin.accounts.astraRetention.inactiveHint') }}</p>
        </div>
        <ul class="grid min-w-0 gap-2 lg:grid-cols-2">
          <li
            v-for="item in group.items" :key="item.id" data-testid="retention-entry"
            class="min-w-0 space-y-1.5 rounded-lg border p-2"
            :class="current === item ? 'border-primary-400 bg-primary-50/50 dark:bg-primary-900/20' : 'border-gray-200 dark:border-dark-600'"
          >
            <div class="flex flex-wrap items-center gap-x-2 gap-y-1">
              <strong class="min-w-0 break-words">{{ proxyLabel(item.proxy_id) }}</strong>
              <span class="font-mono text-gray-600 dark:text-gray-400">{{ mask(item.id) }}</span>
              <span v-if="current === item" class="font-semibold text-primary-700 dark:text-primary-300">{{ t('admin.accounts.astraRetention.current') }}</span>
              <span v-if="!eligible(item, now)" class="text-amber-800 dark:text-amber-300">{{ t('admin.accounts.astraRetention.unavailable') }}</span>
            </div>
            <dl class="grid min-w-0 grid-cols-2 gap-x-2 tabular-nums">
              <div class="min-w-0">
                <dt class="text-gray-600 dark:text-gray-400">{{ t('admin.accounts.astraRetention.saved') }}</dt>
                <dd class="break-words">{{ formatDateTime(item.saved_at) }}</dd>
              </div>
              <div class="min-w-0">
                <dt class="text-gray-600 dark:text-gray-400">{{ t('admin.accounts.astraRetention.used') }}</dt>
                <dd class="break-words">{{ formatDateTime(item.last_used_at) }}</dd>
              </div>
            </dl>
            <div class="flex flex-wrap items-center gap-x-3 gap-y-1 tabular-nums">
              <span>{{ t('admin.accounts.astraRetention.reuse', { count: item.reuse_count }) }}</span>
              <span>{{ t('admin.accounts.astraRetention.ttl', { time: remaining(item.expires_at) }) }}</span>
              <div class="ml-auto flex gap-2">
                <button
                  type="button" data-testid="retention-select" class="btn btn-secondary btn-sm min-h-9"
                  :aria-pressed="pool.selected_id === item.id" :disabled="locked || !eligible(item, now) || pool.selected_id === item.id"
                  @click="change('select', item)"
                >{{ t('admin.accounts.astraRetention.select') }}<span class="sr-only"> {{ mask(item.id) }}</span></button>
                <button
                  type="button" data-testid="retention-release" class="btn btn-secondary btn-sm min-h-9 text-red-600 dark:text-red-400"
                  :disabled="releaseLocked" @click="change('release', item)"
                >{{ t('admin.accounts.astraRetention.release') }}<span class="sr-only"> {{ mask(item.id) }}</span></button>
              </div>
            </div>
          </li>
        </ul>
      </div>
    </template>
    <p class="text-gray-600 dark:text-gray-400">{{ t('admin.accounts.astraRetention.lifetime') }}</p>
  </section>
</template>

<script setup lang="ts">
import { computed, onBeforeUnmount, ref, shallowRef, watch } from 'vue'
import { useI18n } from 'vue-i18n'
import {
  getAstraRetention, releaseAstraBinding, updateAstraRetention,
  type AstraAffinity, type AstraBinding, type AstraRetention
} from '@/api/admin/accounts'
import type { Proxy as AccountProxy } from '@/types'
import { formatDateTime } from '@/utils/format'

const props = defineProps<{
  accountId: number
  defaultProxyId?: number | null
  affinity: AstraAffinity | null
  available: Pick<AccountProxy, 'id' | 'expires_at'>[]
  proxyLabel: (id: number) => string
  saving: boolean
  refresh: number
}>()
const emit = defineEmits<{ busy: [value: boolean]; released: [count: number] }>()
const { t } = useI18n()
const pool = shallowRef<AstraRetention>()
const draft = ref<string>()
const reading = ref(false)
const writing = ref(false)
const applied = ref(false)
const error = ref<'readError' | 'actionError'>()
const releaseLocked = computed(() => writing.value || props.saving || !props.affinity || !!error.value)
const locked = computed(() => releaseLocked.value || !props.affinity?.enabled)
const seconds = computed(() => Number(draft.value ?? pool.value?.auto_switch_seconds))
const validInterval = computed(() => draft.value !== '' && Number.isInteger(seconds.value) &&
  (seconds.value === 0 || (seconds.value >= 15 && seconds.value <= 86400)))
const now = ref(Date.now())
const entries = computed(() => pool.value?.items.filter(item => Date.parse(item.expires_at) > now.value) ?? [])
const inactive = computed(() => pool.value?.inactive?.filter(item => Date.parse(item.expires_at) > now.value) ?? [])
const groups = computed(() => [
  { kind: 'active', items: entries.value },
  { kind: 'inactive', items: inactive.value }
].filter(group => group.items.length))
const routes = computed(() => entries.value.filter(item => eligible(item, now.value)))
const current = computed(() => routes.value.find(item => item.id === pool.value?.current_id))
const selectionValid = computed(() => !pool.value?.selected_id || routes.value.some(item => item.id === pool.value?.selected_id))
const canRotate = computed(() => new Set(routes.value.map(item => item.proxy_id)).size >= 2)

function eligible(item: AstraBinding, at: number) {
  return props.affinity?.enabled && item.proxy_id > 0 && props.affinity.proxy_ids.includes(item.proxy_id) &&
    Date.parse(item.expires_at) > at && props.available.some(proxy => proxy.id === item.proxy_id &&
      (proxy.expires_at == null || Date.parse(proxy.expires_at) > at))
}

function mask(id: string) {
  return id.length > 8 ? `${id.slice(0, 4)}…${id.slice(-4)}` : `…${id.slice(-Math.floor(id.length / 2) || id.length)}`
}

function remaining(timestamp: string) {
  const total = Math.max(0, Math.ceil((Date.parse(timestamp) - now.value) / 1000))
  const parts = [Math.floor(total / 60) % 60, total % 60]
  if (total >= 3600) parts.unshift(Math.floor(total / 3600))
  return parts.map(part => String(part).padStart(2, '0')).join(':')
}

function editInterval(event: Event) {
  draft.value = (event.target as HTMLInputElement).value
  applied.value = false
}

// Snapshots are authoritative for routing. A local interval edit survives reads and unrelated actions.
let version = 0
let poll: ReturnType<typeof setTimeout> | undefined
function scheduleRead() {
  const next = pool.value?.next_switch_at
  const delay = next ? Date.parse(next) - Date.now() : 0
  poll = setTimeout(readPool, delay > 0 ? Math.min(delay, 10000) : 10000)
}

async function readPool() {
  if (writing.value) return
  clearTimeout(poll)
  const request = ++version
  reading.value = true
  try {
    const result = await getAstraRetention(props.accountId)
    if (request !== version) return
    pool.value = result
    error.value = undefined
  } catch {
    if (request === version) error.value = 'readError'
  } finally {
    if (request === version) {
      reading.value = false
      scheduleRead()
    }
  }
}

async function change(action: 'apply' | 'auto' | 'select' | 'release', item?: AstraBinding) {
  const snapshot = pool.value
  if (!snapshot || (action === 'release' ? releaseLocked.value || !item : locked.value)) return
  now.value = Date.now()
  if (action === 'apply' && (!validInterval.value || !selectionValid.value)) return
  if (action === 'select' && (!item || !eligible(item, now.value))) return
  const request = ++version
  clearTimeout(poll)
  reading.value = false
  writing.value = true
  applied.value = false
  emit('busy', true)
  try {
    const result = action === 'release' && item
      ? await releaseAstraBinding(props.accountId, item.id)
      : await updateAstraRetention(props.accountId, {
          selected_id: action === 'apply' ? snapshot.selected_id : item?.id ?? '',
          auto_switch_seconds: action === 'apply' ? seconds.value : snapshot.auto_switch_seconds,
          ...(action === 'select' && item && snapshot.inactive?.includes(item) ? { restore_inactive: true as const } : {})
        })
    if (request !== version) return
    pool.value = result
    if (action === 'apply') {
      draft.value = undefined
      applied.value = true
    }
    if (action === 'release' || action === 'select') emit('released', result.items.length)
  } catch {
    if (request === version) error.value = 'actionError'
  } finally {
    if (request === version) {
      writing.value = false
      emit('busy', false)
      scheduleRead()
    }
  }
}

// The parent keys this panel by account and removes it when the dialog closes.
watch(() => props.refresh, readPool, { immediate: true })
const clock = setInterval(() => { now.value = Date.now() }, 1000)
onBeforeUnmount(() => {
  version++
  clearInterval(clock)
  clearTimeout(poll)
})
</script>
