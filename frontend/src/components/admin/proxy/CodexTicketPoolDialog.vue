<template>
  <BaseDialog
    :show="show"
    :title="account ? t('admin.accounts.astraAffinity.title') : t('admin.accounts.codexRoute.title')"
    width="extra-wide"
    @close="emit('close')"
  >
    <div class="space-y-4 text-sm text-gray-700 dark:text-gray-200">
      <div v-if="account && scopeId != null" class="grid min-w-0 gap-3 lg:grid-cols-2">
        <section class="min-w-0 space-y-3 rounded-xl border border-gray-200 p-3 dark:border-dark-600">
          <h4 class="break-words font-semibold">{{ account.name }} · #{{ account.id }}</h4>
          <p v-if="settingsFailed || proxyState === 'error'" role="alert" class="text-red-600 dark:text-red-400">
            {{ settingsFailed ? t('admin.accounts.astraAffinity.loadError') : t('admin.accounts.astraAffinity.proxyError') }}
            <button type="button" class="btn btn-secondary ml-2" @click="retrySettings">{{ t('common.refresh') }}</button>
          </p>
          <p v-else-if="!draft || proxyState === 'loading'" role="status">{{ t('common.loading') }}</p>
          <fieldset v-else :disabled="saving" class="min-w-0 space-y-2" @change="saveResult = null">
            <label class="flex items-center gap-2 font-medium">
              <input v-model="draft.enabled" type="checkbox" data-testid="affinity-enabled" class="h-4 w-4 rounded" />
              {{ t('admin.accounts.astraAffinity.enabled') }}
            </label>
            <p class="text-xs">{{ t('admin.accounts.astraAffinity.hint') }}</p>
            <fieldset data-testid="affinity-proxies" class="min-w-0 space-y-1">
              <legend class="font-medium">
                {{ t('admin.accounts.astraAffinity.pool', { count: draft.proxy_ids.length, limit: maxProxies }) }}
              </legend>
              <p class="text-xs">{{ t('admin.accounts.astraAffinity.original') }}</p>
              <div v-if="available.length" class="grid max-h-40 gap-x-3 overflow-y-auto sm:grid-cols-2">
                <label v-for="proxy in available" :key="proxy.id" class="flex min-w-0 items-center gap-2 py-1.5">
                  <input
                    v-model="draft.proxy_ids"
                    type="checkbox"
                    class="h-4 w-4 shrink-0 rounded"
                    :value="proxy.id"
                    :disabled="draft.proxy_ids.length >= maxProxies && !draft.proxy_ids.includes(proxy.id)"
                  />
                  <span class="truncate" :title="proxy.name">{{ proxy.name }}</span>
                  <span class="shrink-0 text-xs tabular-nums">#{{ proxy.id }}</span>
                </label>
              </div>
              <p v-else class="text-xs">{{ t('admin.accounts.astraAffinity.none') }}</p>
              <div v-if="unavailable.length" class="space-y-1 text-xs text-amber-800 dark:text-amber-300">
                <p>{{ t('admin.accounts.astraAffinity.removeHint') }}</p>
                <div v-for="id in unavailable" :key="id" class="flex flex-wrap items-center gap-2">
                  {{ t('admin.accounts.astraAffinity.unavailable', { id }) }}
                  <button type="button" class="btn btn-secondary" @click="removeProxy(id)">
                    {{ t('common.remove') }} <span class="sr-only">#{{ id }}</span>
                  </button>
                </div>
              </div>
              <p v-if="draft.proxy_ids.length > maxProxies" role="alert">
                {{ t('admin.accounts.astraAffinity.limit', { limit: maxProxies }) }}
              </p>
            </fieldset>
            <div class="flex flex-wrap items-center gap-2">
              <button type="button" class="btn btn-primary" data-testid="affinity-save" :disabled="!canSave" @click="saveAffinity">
                {{ saving ? t('common.saving') : t('common.save') }}
              </button>
              <span v-if="saveResult === 'error'" role="alert" class="text-red-600 dark:text-red-400">
                {{ t('admin.accounts.astraAffinity.saveError') }}
              </span>
              <span v-else-if="saveResult === 'success'" role="status">{{ t('admin.accounts.astraAffinity.saveSuccess') }}</span>
            </div>
          </fieldset>
        </section>

        <section data-testid="astra-probe-status" class="min-w-0 space-y-2 rounded-xl border border-gray-200 p-3 text-xs leading-relaxed dark:border-dark-600">
          <div class="flex flex-wrap items-center gap-2">
            <h4 class="text-sm font-semibold">{{ t('admin.accounts.astraProbe.title') }}</h4>
            <span aria-live="polite" class="font-medium" :class="{ 'text-emerald-700 dark:text-emerald-300': probe?.running && !probeError }">
              {{ probeError ? t('admin.accounts.astraProbe.unknown') : !probe ? t('common.loading')
                : probe.running ? t('admin.accounts.astraProbe.running') : t('admin.accounts.astraProbe.idle') }}
            </span>
            <button
              v-if="probe?.running" type="button" data-testid="astra-probe-stop" class="btn btn-secondary ml-auto"
              :disabled="saving || probeBusy" @click="requestProbe('stop')"
            >{{ t('admin.accounts.astraProbe.stop') }}</button>
            <button
              v-else type="button" data-testid="astra-probe-start" class="btn btn-primary ml-auto"
              :disabled="!canStartProbe" @click="requestProbe('start')"
            >{{ t('admin.accounts.astraProbe.start') }}</button>
          </div>
          <p class="font-medium">{{ t('admin.accounts.astraProbe.quota') }}</p>
          <p v-if="probeError" role="alert" class="flex flex-wrap items-center gap-2 text-red-600 dark:text-red-400">
            {{ t(`admin.accounts.astraProbe.${probeError}`) }}
            <button type="button" class="btn btn-secondary" :disabled="probeBusy || saving" @click="requestProbe('read')">
              {{ t('common.refresh') }}
            </button>
          </p>
          <p v-if="probe?.running">{{ t('admin.accounts.astraProbe.cancel') }}</p>
          <p v-else-if="!poolReady" class="text-amber-800 dark:text-amber-300">{{ t('admin.accounts.astraProbe.setup') }}</p>
          <dl class="grid grid-cols-2 gap-2 rounded-lg bg-gray-50 p-2 dark:bg-dark-700">
            <div class="min-w-0">
              <dt>{{ t('admin.accounts.astraProbe.defaultProxy') }}</dt>
              <dd class="break-words font-semibold">{{ account.proxy_id === null ? t('admin.accounts.astraProbe.direct') : proxyLabel(account.proxy_id) }}</dd>
            </div>
            <div class="min-w-0">
              <dt>{{ t('admin.accounts.astraProbe.preferred') }}</dt>
              <dd class="break-words font-semibold">{{ proxyLabel(probe?.preferred_proxy_id) }}</dd>
            </div>
          </dl>
          <p>{{ t('admin.accounts.astraProbe.preference') }}</p>
          <dl v-if="probe" class="grid grid-cols-2 gap-2 border-t border-gray-200 pt-2 tabular-nums dark:border-dark-600 sm:grid-cols-4">
            <div v-for="field in probeFields" :key="field.label" class="min-w-0" :class="{ 'col-span-2': field.wide }">
              <dt class="break-words text-gray-600 dark:text-gray-400">{{ field.label }}</dt>
              <dd class="break-words font-medium">{{ field.value ?? '—' }}</dd>
            </div>
          </dl>
          <div aria-live="polite" aria-atomic="true">
            <p
              v-if="!probeError && probe?.outcome === 'ok' && probe.top_p === 1 && probe.safety_buffering === false"
              data-testid="astra-probe-match" class="rounded-lg bg-primary-50 px-2 py-1 font-medium text-primary-800 dark:bg-primary-900/40 dark:text-primary-200"
            >{{ t('admin.accounts.astraProbe.match') }}</p>
          </div>
          <section v-if="probe && (probe.running || probe.attempts > 0)" data-testid="astra-probe-breakdown"
            class="space-y-1 rounded-lg bg-gray-50 p-2 dark:bg-dark-700">
            <h5 class="font-semibold">{{ t('admin.accounts.astraProbe.breakdown') }}</h5>
            <dl class="grid gap-x-4 gap-y-1 tabular-nums sm:grid-cols-2">
              <div v-for="metric in probeBreakdown" :key="metric.field" class="flex min-w-0 flex-wrap justify-between gap-x-2">
                <dt class="break-words text-gray-600 dark:text-gray-400">{{ metric.label }}</dt>
                <dd :data-field="metric.field" class="font-medium">{{ metric.count }} ({{ metric.percent }})</dd>
              </div>
            </dl>
          </section>
          <p class="text-gray-600 dark:text-gray-400">{{ t('admin.accounts.astraProbe.schedule') }}</p>
        </section>
      </div>

      <AstraTestChats
        v-if="scopeId != null" :key="`chats-${scopeId}`" :account-id="scopeId"
        :affinity-enabled="saved?.enabled === true" :routes="chatRoutes" :proxy-label="proxyLabel" :saving="saving" :now="now"
        :refresh="refresh + settingsRevision + chatRevision"
      />

      <AstraRetentionPanel
        v-if="account && scopeId != null" :key="scopeId"
        :account-id="scopeId" :default-proxy-id="account.proxy_id" :affinity="saved"
        :available="liveProxies"
        :proxy-label="proxyLabel" :saving="saving" :refresh="refresh + settingsRevision"
        @busy="retentionBusy = $event" @released="activeBindings = $event"
      />

      <div class="space-y-1 text-gray-600 dark:text-gray-300">
        <p>{{ t('admin.accounts.codexRoute.window', { count: capacity }) }}</p>
        <p class="text-xs leading-relaxed">{{ t('admin.accounts.codexRoute.rule') }}</p>
      </div>
      <div class="flex flex-wrap items-end justify-between gap-3">
        <dl v-if="account" data-testid="route-stats" class="grid flex-1 grid-cols-2 gap-2 text-xs sm:grid-cols-5">
          <div v-for="stat in stats" :key="stat.field">
            <dt>{{ stat.label }}</dt>
            <dd :data-field="stat.field" class="text-base font-semibold tabular-nums">{{ stat.value ?? '—' }}</dd>
          </div>
        </dl>
        <label v-else class="min-w-0 flex-1 space-y-1 text-xs font-medium sm:max-w-60">
          <span>{{ t('admin.accounts.codexRoute.account') }}</span>
          <input
            v-model.trim="accountId"
            type="search"
            inputmode="numeric"
            data-testid="route-account-filter"
            class="input w-full"
            :placeholder="t('admin.accounts.codexRoute.all')"
          />
        </label>
        <button type="button" class="btn btn-secondary" data-testid="route-refresh" :disabled="loading || saving || probeBusy || retentionBusy" @click="refresh++">
          <Icon name="refresh" size="sm" class="mr-1.5" :class="{ 'animate-spin': loading }" />
          {{ t('common.refresh') }}
        </button>
      </div>

      <p v-if="loading" role="status" class="py-8 text-center">{{ t('common.loading') }}</p>
      <p v-else-if="failed" role="alert" class="py-4 text-red-600 dark:text-red-400">
        {{ t('admin.accounts.codexRoute.loadError') }}
      </p>
      <p v-else-if="!rows.length" role="status" class="py-8 text-center">
        {{ account ? t('admin.accounts.astraAffinity.waiting')
          : items.length ? t('admin.accounts.codexRoute.noResults') : t('admin.accounts.codexRoute.empty') }}
      </p>
      <ul v-else class="divide-y divide-gray-200 rounded-xl border border-gray-200 text-xs dark:divide-dark-600 dark:border-dark-600">
        <li
          v-for="(row, index) in rows"
          :key="`${row.observed_at}-${row.account_id}-${index}`"
          data-testid="route-observation"
          class="grid items-center gap-3 p-3 lg:grid-cols-[minmax(0,2fr)_minmax(0,3fr)] lg:gap-5"
        >
          <div class="min-w-0 space-y-1.5">
            <div class="flex flex-wrap items-center gap-x-2 gap-y-1">
              <span class="font-semibold text-gray-900 dark:text-white">
                {{ t('admin.accounts.codexRoute.account') }} <span data-field="account_id">{{ row.account_id }}</span>
              </span>
              <span v-if="row.proxy_id != null">
                {{ t('admin.accounts.astraAffinity.proxyId') }} <span data-field="proxy_id">{{ row.proxy_id }}</span>
              </span>
              <span v-if="row.affinity" data-field="affinity" class="font-medium">
                {{ row.affinity === 'reused' ? t('admin.accounts.astraAffinity.reused') : t('admin.accounts.astraAffinity.saved') }}
              </span>
              <time data-field="observed_at" :datetime="row.observed_at" class="tabular-nums text-gray-500 dark:text-gray-400">
                {{ formatDateTime(row.observed_at) }}
              </time>
            </div>
            <div class="flex flex-wrap items-center gap-2">
              <span class="sr-only">{{ t('admin.accounts.codexRoute.model') }}</span>
              <span class="break-all font-mono">{{ row.model }}</span>
              <span class="sr-only">{{ t('admin.accounts.codexRoute.transport') }}</span>
              <span data-field="transport" class="font-medium uppercase text-gray-500 dark:text-gray-400">{{ row.transport }}</span>
              <span
                data-field="matched"
                class="rounded-md px-2 py-0.5 font-medium"
                :class="row.matched
                  ? 'bg-primary-50 text-primary-800 dark:bg-primary-900/40 dark:text-primary-200'
                  : 'bg-gray-100 text-gray-600 dark:bg-dark-700 dark:text-gray-300'"
              >{{ row.matched ? t('admin.accounts.codexRoute.match') : t('admin.accounts.codexRoute.noMatch') }}</span>
            </div>
          </div>
          <dl class="grid grid-cols-2 gap-2 tabular-nums sm:grid-cols-4 [&_dt]:mb-1 [&_dt]:text-gray-500 dark:[&_dt]:text-gray-400">
            <div>
              <dt>top_p</dt>
              <dd data-field="top_p">{{ row.top_p ?? '—' }}</dd>
            </div>
            <div>
              <dt class="break-words">safety_buffering</dt>
              <dd data-field="safety_buffering">{{ row.safety_buffering ?? '—' }}</dd>
            </div>
            <div>
              <dt>{{ t('admin.accounts.codexRoute.reasoning') }}</dt>
              <dd data-field="reasoning_tokens">{{ row.reasoning_tokens ?? '—' }}</dd>
            </div>
            <div>
              <dt>{{ t('admin.accounts.codexRoute.turnState') }}</dt>
              <dd data-field="turn_state_present">{{ row.turn_state_present }}</dd>
            </div>
          </dl>
        </li>
      </ul>
    </div>
  </BaseDialog>
</template>

<script setup lang="ts">
import { computed, ref, shallowRef, watch } from 'vue'
import { useI18n } from 'vue-i18n'
import {
  getAstraAffinity, getAstraProbe, getCodexRouteObservations, startAstraProbe, stopAstraProbe, updateAstraAffinity,
  type AstraAffinity, type AstraProbe, type CodexRouteObservation
} from '@/api/admin/accounts'
import type { Proxy as AccountProxy } from '@/types'
import BaseDialog from '@/components/common/BaseDialog.vue'
import AstraRetentionPanel from './AstraRetentionPanel.vue'
import AstraTestChats from './AstraTestChats.vue'
import Icon from '@/components/icons/Icon.vue'
import { formatDateTime } from '@/utils/format'

const props = defineProps<{
  show: boolean
  account?: { id: number; name: string; platform: string; type: string; proxy_id?: number | null } | null
  proxies?: Pick<AccountProxy, 'id' | 'name' | 'status' | 'expires_at'>[]
  proxyState?: 'loading' | 'ready' | 'error'
}>()
const emit = defineEmits<{ close: []; reloadProxies: [] }>()
const { t } = useI18n()
const maxRows = 256
const capacity = ref(maxRows)
const items = shallowRef<CodexRouteObservation[]>([])
const accountId = ref('')
const loading = ref(false)
const failed = ref(false)
const refresh = ref(0)
const rows = computed(() => {
  const id = props.account?.id
  if (id != null) return items.value.filter(item => item.account_id === id)
  return accountId.value ? items.value.filter(item => String(item.account_id) === accountId.value) : items.value
})

const scopeId = computed(() => {
  const account = props.account
  return props.show && account?.platform === 'openai' && (account.type === 'oauth' || account.type === 'apikey')
    ? account.id : null
})
const maxProxies = 16
const draft = ref<Pick<AstraAffinity, 'enabled' | 'proxy_ids'> | null>(null)
const activeBindings = ref<number>()
const retentionBusy = ref(false)
const settingsRevision = ref(0)
const chatRevision = ref(0)
let affinityVersion = 0
const settingsFailed = ref(false)
const settingsRetry = ref(0)
const saving = ref(false)
const saveResult = ref<'success' | 'error' | null>(null)
const now = ref(Date.now())
const available = computed(() => (props.proxies ?? []).filter(proxy =>
  proxy.status === 'active' && (proxy.expires_at == null || Date.parse(proxy.expires_at) > now.value)
))
const unavailable = computed(() => {
  const ids = new Set(available.value.map(proxy => proxy.id))
  return draft.value?.proxy_ids.filter(id => !ids.has(id)) ?? []
})
const saved = shallowRef<AstraAffinity | null>(null)
const liveProxies = computed(() => props.proxyState === 'loading' || props.proxyState === 'error' ? [] : available.value)
const chatRoutes = computed(() => {
  const settings = saved.value
  return settings?.enabled ? liveProxies.value.filter(proxy => proxy.id > 0 && settings.proxy_ids.includes(proxy.id)) : []
})
const probe = shallowRef<AstraProbe | null>(null)
const probeBusy = ref(false)
const probeError = ref<'readError' | 'actionError' | null>(null)
const poolReady = computed(() => {
  const settings = saved.value
  const current = draft.value
  return settings?.enabled && current?.enabled && settings.proxy_ids.length > 0 &&
    settings.proxy_ids.length === current.proxy_ids.length &&
    settings.proxy_ids.every(id => current.proxy_ids.includes(id)) && !unavailable.value.length &&
    props.proxyState !== 'loading' && props.proxyState !== 'error' && !settingsFailed.value
})
const canStartProbe = computed(() => poolReady.value && probe.value?.running === false &&
  !probeError.value && !probeBusy.value && !saving.value)
const canSave = computed(() => draft.value && !saving.value && !probeBusy.value && !retentionBusy.value && !unavailable.value.length &&
  draft.value.proxy_ids.length <= maxProxies)
const stats = computed(() => {
  const snapshot = loading.value || failed.value ? undefined : rows.value
  return [
    { field: 'total', label: t('admin.accounts.astraAffinity.total'), value: snapshot?.length },
    { field: 'matched', label: t('admin.accounts.astraAffinity.matched'), value: snapshot?.filter(row => row.matched).length },
    { field: 'saved', label: t('admin.accounts.astraAffinity.saved'), value: snapshot?.filter(row => row.affinity === 'saved').length },
    { field: 'reused', label: t('admin.accounts.astraAffinity.reused'), value: snapshot?.filter(row => row.affinity === 'reused').length },
    { field: 'active_bindings', label: t('admin.accounts.astraAffinity.bindings'), value: activeBindings.value }
  ]
})

function proxyLabel(id?: number) {
  if (!id) return '—'
  const name = props.proxies?.find(proxy => proxy.id === id)?.name
  return name ? `#${id} · ${name}` : `#${id}`
}

const probeFields = computed(() => {
  const result = probe.value
  if (!result) return []
  return [
    { label: t('admin.accounts.astraProbe.attempts'), value: result.attempts },
    { label: t('admin.accounts.astraProbe.successes'), value: result.successes },
    { label: t('admin.accounts.astraProbe.matches'), value: result.matches },
    { label: t('admin.accounts.astraProbe.duration'), value: result.attempts ? `${result.duration_ms} ms` : null },
    { label: t('admin.accounts.astraProbe.result'), value: result.outcome ? t(`admin.accounts.astraProbe.outcome.${result.outcome}`) : null },
    { label: t('admin.accounts.astraProbe.lastProxy'), value: result.proxy_id ? `#${result.proxy_id}` : null },
    { label: 'top_p', value: result.top_p },
    { label: 'safety_buffering', value: result.safety_buffering },
    { label: t('admin.accounts.astraProbe.lastCheck'), value: result.last_checked_at && formatDateTime(result.last_checked_at), wide: true },
    { label: t('admin.accounts.astraProbe.nextCheck'), value: result.next_check_at && formatDateTime(result.next_check_at), wide: true }
  ]
})

const probeBreakdown = computed(() => {
  const result = probe.value
  if (!result) return []
  const metrics = [
    { field: 'top_p_1_count', label: 'top_p = 1' },
    { field: 'top_p_098_count', label: 'top_p = 0.98' },
    { field: 'safety_false_count', label: 'safety_buffering = false' },
    { field: 'safety_true_count', label: 'safety_buffering = true' },
    { field: 'safety_missing_count', label: `safety_buffering ${t('admin.accounts.astraProbe.missing')}` },
    { field: 'matches', label: t('admin.accounts.astraProbe.jointMatches') }
  ] as const
  return metrics.map(({ field, label }) => {
    const count = result[field]
    const percent = result.successes ? `${Math.round(count * 1000 / result.successes) / 10}%` : '—'
    return { field, label, count, percent }
  })
})

// Only read status on a timer. The server owns model requests and their cadence.
let probeVersion = 0
let pollTimer: ReturnType<typeof setTimeout> | undefined
function invalidateProbe() {
  probeVersion++
  clearTimeout(pollTimer)
}

async function requestProbe(action: 'read' | 'start' | 'stop') {
  const id = scopeId.value
  if (id == null || saving.value || probeBusy.value) return
  if (action === 'start' && !canStartProbe.value) return
  if (action === 'stop' && !probe.value?.running) return
  invalidateProbe()
  const version = probeVersion
  probeBusy.value = action !== 'read'
  const request = { read: getAstraProbe, start: startAstraProbe, stop: stopAstraProbe }[action]
  try {
    const result = await request(id)
    if (version !== probeVersion) return
    const previous = probe.value
    if (result.successes > 0 && (action === 'start' || (previous && (result.successes !== previous.successes ||
      (result.outcome === 'ok' && result.last_checked_at !== previous.last_checked_at))))) {
      chatRevision.value++
    }
    probe.value = result
    probeError.value = null
  } catch {
    if (version !== probeVersion) return
    probeError.value = action === 'read' ? 'readError' : 'actionError'
  } finally {
    if (version === probeVersion) {
      probeBusy.value = false
      if (probe.value?.running) {
        pollTimer = setTimeout(() => void requestProbe('read'), 5000)
      }
    }
  }
}

watch(scopeId, (id, _, onCleanup) => {
  let clock: ReturnType<typeof setInterval> | undefined
  onCleanup(() => {
    invalidateProbe()
    clearInterval(clock)
  })
  // Reset both operations before reading the next account, even if the old save is pending.
  saving.value = false
  retentionBusy.value = false
  saveResult.value = null
  draft.value = null
  probe.value = null
  probeError.value = null
  probeBusy.value = false
  if (id != null) {
    now.value = Date.now()
    clock = setInterval(() => { now.value = Date.now() }, 1000)
    void requestProbe('read')
  }
}, { immediate: true })
watch(refresh, () => void requestProbe('read'))

function retrySettings() {
  if (props.proxyState === 'error') emit('reloadProxies')
  if (settingsFailed.value) settingsRetry.value++
}

function removeProxy(id: number) {
  if (draft.value) draft.value.proxy_ids = draft.value.proxy_ids.filter(value => value !== id)
  saveResult.value = null
}

watch([scopeId, settingsRetry, refresh], async ([id], _, onCleanup) => {
  onCleanup(() => { affinityVersion++ })
  const version = ++affinityVersion
  saved.value = null
  activeBindings.value = undefined
  settingsFailed.value = false
  if (id == null) return
  try {
    const settings = await getAstraAffinity(id)
    if (version !== affinityVersion) return
    activeBindings.value = settings.active_bindings
    saved.value = settings
    now.value = Date.now()
    if (!draft.value) draft.value = { enabled: settings.enabled, proxy_ids: [...settings.proxy_ids] }
  } catch {
    if (version !== affinityVersion) return
    if (!draft.value) settingsFailed.value = true
  }
}, { immediate: true })

async function saveAffinity() {
  const id = scopeId.value
  const current = draft.value
  now.value = Date.now()
  if (id == null || !current || !canSave.value) return
  // A pending refresh must not overwrite the count returned by this save.
  const version = ++affinityVersion
  invalidateProbe()
  saving.value = true
  saveResult.value = null
  try {
    const settings = await updateAstraAffinity(id, { enabled: current.enabled, proxy_ids: [...current.proxy_ids] })
    if (version !== affinityVersion) return
    saved.value = settings
    draft.value = { enabled: settings.enabled, proxy_ids: [...settings.proxy_ids] }
    activeBindings.value = settings.active_bindings
    saveResult.value = 'success'
    settingsRevision.value++
    // A changed pool cancels the job server-side. Discard the old route before re-reading it.
    probe.value = null
    probeError.value = null
  } catch {
    if (version !== affinityVersion) return
    saveResult.value = 'error'
  } finally {
    if (version === affinityVersion) {
      saving.value = false
      void requestProbe('read')
    }
  }
}

watch([() => props.show, () => props.account?.id, refresh], async ([visible], _, onCleanup) => {
  items.value = []
  if (!visible) {
    accountId.value = ''
    return
  }
  let current = true
  onCleanup(() => { current = false })
  loading.value = true
  failed.value = false
  try {
    const snapshot = await getCodexRouteObservations()
    if (!current) return
    capacity.value = Math.min(maxRows, snapshot.capacity)
    items.value = [...snapshot.items]
      .sort((a, b) => Date.parse(b.observed_at) - Date.parse(a.observed_at))
      .slice(0, capacity.value)
  } catch {
    if (current) failed.value = true
  } finally {
    if (current) loading.value = false
  }
}, { immediate: true })
</script>
