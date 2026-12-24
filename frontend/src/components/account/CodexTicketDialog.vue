<template>
  <BaseDialog :show="show" :title="t('admin.accounts.codexTicket.title')" width="wide" @close="emit('close')">
    <div v-if="account" class="space-y-4 text-sm text-gray-700 dark:text-gray-200">
      <div class="flex flex-wrap items-center justify-between gap-3">
        <div class="min-w-0 break-words">
          <p class="font-semibold text-gray-900 dark:text-white">
            {{ account.name }} <span class="font-normal text-gray-500 dark:text-gray-400">#{{ account.id }}</span>
          </p>
          <p class="mt-1 font-mono text-xs">{{ model }}</p>
        </div>
        <button type="button" class="btn btn-secondary" :disabled="loading" @click="refresh++">
          <Icon name="refresh" size="sm" class="mr-1.5" :class="{ 'animate-spin': loading }" />
          {{ t('common.refresh') }}
        </button>
      </div>
      <p v-if="loading" role="status" class="py-8 text-center">{{ t('common.loading') }}</p>
      <p v-else-if="failed" role="alert" class="py-4 text-red-600 dark:text-red-400">
        {{ t('admin.accounts.codexTicket.loadError') }}
      </p>
      <p v-else-if="!history?.items.length" role="status" class="py-8 text-center">
        {{ t('admin.accounts.codexTicket.empty') }}
      </p>
      <ul v-else class="divide-y divide-gray-200 rounded-xl border border-gray-200 dark:divide-dark-600 dark:border-dark-600">
        <li
          v-for="item in history.items"
          :key="item.id"
          class="grid grid-cols-2 items-center gap-2 px-3 py-2.5 tabular-nums sm:grid-cols-4"
        >
          <span class="font-medium">{{ t(`admin.accounts.codexTicket.${item.outcome}`) }}</span>
          <time :datetime="item.occurred_at" class="text-right text-xs text-gray-500 dark:text-gray-400 sm:order-last">
            {{ formatDateTime(item.occurred_at) }}
          </time>
          <span class="text-xs">HTTP {{ item.http_status ?? '—' }}</span>
          <span class="text-right text-xs sm:text-left">{{ item.duration_ms }} ms</span>
        </li>
      </ul>
      <div v-if="history && history.total > 0" class="flex flex-wrap items-center justify-between gap-2 text-xs">
        <span>{{ t('admin.accounts.codexTicket.total', { count: history.total }) }}</span>
        <div class="flex items-center gap-2">
          <button
            type="button"
            class="btn btn-secondary btn-sm"
            :aria-label="t('admin.accounts.codexTicket.previous')"
            :disabled="history.page <= 1"
            @click="page--"
          >‹</button>
          <span aria-live="polite">{{ history.page }} / {{ pageCount }}</span>
          <button
            type="button"
            class="btn btn-secondary btn-sm"
            :aria-label="t('admin.accounts.codexTicket.next')"
            :disabled="history.page >= pageCount"
            @click="page++"
          >›</button>
        </div>
      </div>
    </div>
  </BaseDialog>
</template>

<script setup lang="ts">
import { computed, ref, shallowRef, watch } from 'vue'
import { useI18n } from 'vue-i18n'
import { getCodexTicketHistory, type CodexTicketHistory } from '@/api/admin/accounts'
import BaseDialog from '@/components/common/BaseDialog.vue'
import Icon from '@/components/icons/Icon.vue'
import type { AccountListItem } from '@/types'
import { formatDateTime } from '@/utils/format'

const props = defineProps<{ show: boolean; account: AccountListItem | null; model: string }>()
const emit = defineEmits<{ close: [] }>()
const { t } = useI18n()
const history = shallowRef<CodexTicketHistory | null>(null)
const page = ref(1)
const pageCount = computed(() => history.value ? Math.ceil(history.value.total / history.value.page_size) : 0)
const refresh = ref(0)
const loading = ref(false)
const failed = ref(false)
const context = computed(() => [props.show, props.account?.id, props.model] as const)

watch(context, () => { page.value = 1 })
watch([context, page, refresh], async ([[visible, accountId, model], requestedPage], _, onCleanup) => {
  history.value = null
  if (!visible || accountId == null || !model) return
  let current = true
  onCleanup(() => { current = false })
  loading.value = true
  failed.value = false
  try {
    const result = await getCodexTicketHistory(accountId, model, requestedPage)
    if (current) history.value = result
  } catch {
    if (current) failed.value = true
  } finally {
    if (current) loading.value = false
  }
}, { immediate: true })
</script>
