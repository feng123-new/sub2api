<template>
  <BaseDialog
    :show="show"
    :title="account ? t('admin.accounts.astraAffinity.title') : t('admin.accounts.codexRoute.title')"
    width="extra-wide"
    @close="emit('close')"
  >
    <div class="space-y-4 text-sm text-gray-700 dark:text-gray-200">
      <section v-if="account && scopeId != null" class="space-y-3 rounded-xl border border-gray-200 p-3 dark:border-dark-600">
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
            <div v-if="available.length" class="grid max-h-40 gap-x-3 overflow-y-auto sm:grid-cols-2 lg:grid-cols-3">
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
        <button type="button" class="btn btn-secondary" data-testid="route-refresh" :disabled="loading || saving" @click="refresh++">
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
  getAstraAffinity, getCodexRouteObservations, updateAstraAffinity,
  type AstraAffinity, type CodexRouteObservation
} from '@/api/admin/accounts'
import type { Proxy as AccountProxy } from '@/types'
import BaseDialog from '@/components/common/BaseDialog.vue'
import Icon from '@/components/icons/Icon.vue'
import { formatDateTime } from '@/utils/format'

const props = defineProps<{
  show: boolean
  account?: { id: number; name: string; platform: string; type: string } | null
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
const canSave = computed(() => draft.value && !saving.value && !unavailable.value.length &&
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

function retrySettings() {
  if (props.proxyState === 'error') emit('reloadProxies')
  if (settingsFailed.value) settingsRetry.value++
}

function removeProxy(id: number) {
  if (draft.value) draft.value.proxy_ids = draft.value.proxy_ids.filter(value => value !== id)
  saveResult.value = null
}

watch([scopeId, settingsRetry, refresh], async ([id], [previousId]) => {
  const version = ++affinityVersion
  if (id !== previousId) {
    draft.value = null
    saving.value = false
    saveResult.value = null
  }
  activeBindings.value = undefined
  settingsFailed.value = false
  if (id == null) return
  try {
    const settings = await getAstraAffinity(id)
    if (version !== affinityVersion) return
    activeBindings.value = settings.active_bindings
    if (!draft.value) {
      now.value = Date.now()
      draft.value = settings
    }
  } catch {
    if (version === affinityVersion && !draft.value) settingsFailed.value = true
  }
}, { immediate: true })

async function saveAffinity() {
  const id = scopeId.value
  const current = draft.value
  now.value = Date.now()
  if (id == null || !current || !canSave.value) return
  // A pending refresh must not overwrite the count returned by this save.
  affinityVersion++
  saving.value = true
  saveResult.value = null
  try {
    const settings = await updateAstraAffinity(id, { enabled: current.enabled, proxy_ids: [...current.proxy_ids] })
    if (draft.value !== current) return
    draft.value = settings
    activeBindings.value = settings.active_bindings
    saveResult.value = 'success'
    saving.value = false
  } catch {
    if (draft.value !== current) return
    saveResult.value = 'error'
    saving.value = false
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
