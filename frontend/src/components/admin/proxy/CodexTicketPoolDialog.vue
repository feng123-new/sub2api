<template>
  <BaseDialog :show="show" :title="t('admin.accounts.codexRoute.title')" width="extra-wide" @close="emit('close')">
    <div class="space-y-4 text-sm text-gray-700 dark:text-gray-200">
      <div class="space-y-1 text-gray-600 dark:text-gray-300">
        <p>{{ t('admin.accounts.codexRoute.window', { count: capacity }) }}</p>
        <p class="text-xs leading-relaxed">{{ t('admin.accounts.codexRoute.rule') }}</p>
      </div>
      <div class="flex flex-wrap items-end justify-between gap-3">
        <label class="min-w-0 flex-1 space-y-1 text-xs font-medium sm:max-w-60">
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
        <button type="button" class="btn btn-secondary" data-testid="route-refresh" :disabled="loading" @click="refresh++">
          <Icon name="refresh" size="sm" class="mr-1.5" :class="{ 'animate-spin': loading }" />
          {{ t('common.refresh') }}
        </button>
      </div>

      <p v-if="loading" role="status" class="py-8 text-center">{{ t('common.loading') }}</p>
      <p v-else-if="failed" role="alert" class="py-4 text-red-600 dark:text-red-400">
        {{ t('admin.accounts.codexRoute.loadError') }}
      </p>
      <p v-else-if="!rows.length" role="status" class="py-8 text-center">
        {{ items.length ? t('admin.accounts.codexRoute.noResults') : t('admin.accounts.codexRoute.empty') }}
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
import { getCodexRouteObservations, type CodexRouteObservation } from '@/api/admin/accounts'
import BaseDialog from '@/components/common/BaseDialog.vue'
import Icon from '@/components/icons/Icon.vue'
import { formatDateTime } from '@/utils/format'

const props = defineProps<{ show: boolean }>()
const emit = defineEmits<{ close: [] }>()
const { t } = useI18n()
const maxRows = 256
const capacity = ref(maxRows)
const items = shallowRef<CodexRouteObservation[]>([])
const accountId = ref('')
const loading = ref(false)
const failed = ref(false)
const refresh = ref(0)
const rows = computed(() => accountId.value
  ? items.value.filter(item => String(item.account_id) === accountId.value)
  : items.value)

watch([() => props.show, refresh], async ([visible], _, onCleanup) => {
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
