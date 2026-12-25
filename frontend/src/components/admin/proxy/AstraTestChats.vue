<template>
  <section
    data-testid="astra-test-chats" :aria-label="t('admin.accounts.astraChats.title')"
    class="min-w-0 space-y-2 rounded-xl border border-gray-200 p-3 text-xs leading-relaxed dark:border-dark-600"
  >
    <div class="flex flex-wrap items-center gap-2">
      <h4 class="text-sm font-semibold">{{ t('admin.accounts.astraChats.title') }}</h4>
      <button type="button" class="btn btn-secondary btn-sm ml-auto min-h-9" :disabled="!!busy" @click="refreshList">
        {{ t('common.refresh') }}
      </button>
    </div>
    <p>{{ t('admin.accounts.astraChats.hint') }}</p>
    <p class="text-gray-600 dark:text-gray-400">{{ t('admin.accounts.astraChats.lifetime', { maxTurns }) }}</p>
    <p v-if="listFailed" role="alert" class="text-red-600 dark:text-red-400">{{ t('admin.accounts.astraChats.listError') }}</p>
    <p v-if="error" role="alert" class="text-red-600 dark:text-red-400">{{ t(`admin.accounts.astraChats.${error}`) }}</p>
    <p v-if="!items.length && !listFailed" aria-live="polite">
      {{ busy === 'list' ? t('common.loading') : t('admin.accounts.astraChats.empty') }}
    </p>
    <div v-if="items.length" class="grid min-w-0 gap-3 lg:grid-cols-[minmax(0,15rem)_minmax(0,1fr)]">
      <ul class="max-h-40 min-w-0 space-y-1.5 overflow-y-auto lg:max-h-96">
        <li v-for="item in items" :key="item.id">
          <button
            type="button" data-testid="chat-open" :aria-pressed="chat?.id === item.id"
            class="block w-full space-y-1 rounded-lg border p-2 text-left hover:border-primary-400"
            :class="chat?.id === item.id
              ? 'border-primary-400 bg-primary-50 dark:bg-primary-900/30' : 'border-gray-200 dark:border-dark-600'"
            :disabled="!!busy" @click="openChat(item.id)"
          >
            <span class="block break-words font-semibold">{{ routeLabel(item.proxy_id) }}</span>
            <span class="flex flex-wrap justify-between gap-x-2 tabular-nums">
              <time :datetime="item.updated_at">{{ formatDateTime(item.updated_at) }}</time>
              <span>{{ t('admin.accounts.astraChats.turns', { count: item.turn_count }) }}</span>
            </span>
          </button>
        </li>
      </ul>
      <div v-if="chat" class="min-w-0 space-y-2">
        <div class="flex flex-wrap items-center gap-2">
          <span class="tabular-nums">{{ t('admin.accounts.astraChats.expires', { time: formatDateTime(chat.expires_at) }) }}</span>
          <button
            type="button" data-testid="chat-release" class="btn btn-secondary btn-sm ml-auto min-h-9 text-red-600 dark:text-red-400"
            :disabled="!!busy" @click="release"
          >{{ t('admin.accounts.astraChats.release') }}</button>
        </div>
        <ol ref="history" data-testid="chat-history" class="max-h-72 min-w-0 space-y-2 overflow-y-auto" aria-live="polite">
          <li v-for="(turn, index) in chat.turns" :key="index" class="space-y-1 rounded-lg bg-gray-50 p-2 dark:bg-dark-700">
            <div class="flex flex-wrap items-baseline gap-x-3 gap-y-1 text-gray-600 dark:text-gray-300">
              <strong class="min-w-0 break-words">{{ routeLabel(turn.proxy_id) }}</strong>
              <time :datetime="turn.at" class="tabular-nums">{{ formatDateTime(turn.at) }}</time>
              <span>top_p = {{ turn.top_p ?? '—' }}</span>
              <span>safety_buffering = {{ turn.safety_buffering ?? '—' }}</span>
            </div>
            <div class="grid grid-cols-[auto_minmax(0,1fr)] gap-x-2 gap-y-1 text-sm">
              <span class="font-medium text-primary-700 dark:text-primary-300">{{ t('admin.accounts.astraChats.message') }}</span>
              <p dir="auto" class="whitespace-pre-wrap [overflow-wrap:anywhere]">{{ turn.message }}</p>
              <span class="font-medium">{{ t('admin.accounts.astraChats.reply') }}</span>
              <p dir="auto" class="whitespace-pre-wrap [overflow-wrap:anywhere]">{{ turn.reply }}</p>
            </div>
          </li>
        </ol>
        <p v-if="unavailable" aria-live="polite" class="font-medium text-amber-800 dark:text-amber-300">
          {{ t(`admin.accounts.astraChats.${unavailable}`, { maxTurns }) }}
        </p>
        <label class="block min-w-0 space-y-1 font-medium">
          <span>{{ t('admin.accounts.astraChats.route') }}</span>
          <select v-model="egress" data-testid="chat-egress" class="input w-full min-w-0" :disabled="!!busy || saving">
            <option value="" disabled>{{ t('admin.accounts.astraChats.chooseRoute') }}</option>
            <option :value="0">{{ routeLabel(0) }}</option>
            <option v-for="proxy in routes" :key="proxy.id" :value="proxy.id">{{ routeLabel(proxy.id) }}</option>
          </select>
        </label>
        <label class="block space-y-1 font-medium">
          <span>{{ t('admin.accounts.astraChats.message') }}</span>
          <textarea
            v-model="message" data-testid="chat-message" rows="2" autocomplete="off" class="input block w-full resize-y"
            :disabled="busy === 'send' || busy === 'release'" :aria-invalid="bytes > limit"
          />
        </label>
        <div class="flex flex-wrap items-center justify-between gap-2">
          <span class="tabular-nums" :class="{ 'text-red-600 dark:text-red-400': bytes > limit }">
            {{ t('admin.accounts.astraChats.bytes', { count: bytes }) }}
          </span>
          <button type="button" data-testid="chat-send" class="btn btn-primary min-h-9" :disabled="!canSend" @click="send">
            {{ busy === 'send' ? t('admin.accounts.astraChats.sending') : t('admin.accounts.astraChats.send') }}
          </button>
        </div>
      </div>
      <p v-else class="self-center py-3 text-center text-gray-600 dark:text-gray-400" aria-live="polite">
        {{ busy === 'open' ? t('common.loading') : t('admin.accounts.astraChats.choose') }}
      </p>
    </div>
  </section>
</template>

<script setup lang="ts">
import { computed, onBeforeUnmount, ref, shallowRef, watch } from 'vue'
import { useI18n } from 'vue-i18n'
import {
  continueAstraChat, getAstraChat, listAstraChats, releaseAstraChat,
  type AstraChat, type AstraChatSummary
} from '@/api/admin/accounts'
import type { Proxy as AccountProxy } from '@/types'
import { formatDateTime } from '@/utils/format'

const props = defineProps<{
  accountId: number
  affinityEnabled: boolean
  routes: Pick<AccountProxy, 'id' | 'expires_at'>[]
  proxyLabel: (id: number) => string
  saving: boolean
  refresh: number
  now: number
}>()
const { t } = useI18n()
const items = shallowRef<AstraChatSummary[]>([])
const chat = shallowRef<AstraChat>()
const history = ref<HTMLOListElement>()
const egress = ref<number | ''>('')
const message = ref('')
const maxTurns = 8
const limit = 2048
const encoder = new TextEncoder()
const bytes = computed(() => encoder.encode(message.value).length)
const error = ref<'openError' | 'sendError' | 'releaseError'>()
const listFailed = ref(false)
const busy = ref<'list' | 'open' | 'send' | 'release'>()
const unavailable = computed(() => {
  const selected = chat.value
  if (!selected) return null
  if (!(Date.parse(selected.expires_at) > props.now)) return 'expired'
  const summary = items.value.find(item => item.id === selected.id)
  if (Math.max(selected.turn_count, summary?.turn_count ?? 0) >= maxTurns) return 'full'
  if (!props.affinityEnabled) return 'disabled'
  return null
})
const canSend = computed(() => !busy.value && !props.saving && !error.value && !!chat.value && !unavailable.value &&
  message.value.trim().length > 0 && bytes.value <= limit &&
  (egress.value === 0 || props.routes.some(proxy => proxy.id === egress.value)))

function routeLabel(id: number) {
  return id === 0 ? t('admin.accounts.astraProbe.direct') : props.proxyLabel(id)
}

watch(() => props.routes, routes => {
  if (egress.value !== 0 && !routes.some(proxy => proxy.id === egress.value)) egress.value = ''
})
watch(chat, () => {
  if (history.value) history.value.scrollTop = history.value.scrollHeight
}, { flush: 'post' })

function clearChat() {
  chat.value = undefined
  egress.value = ''
  message.value = ''
  error.value = undefined
}

// The dialog keys this component by account and removes it on close. Serialize actions
// so an older list cannot restore a released chat or overwrite a completed turn.
let disposed = false
let refreshPending = false
onBeforeUnmount(() => { disposed = true })

function finish() {
  busy.value = undefined
  if (!disposed && refreshPending) void refreshList()
}

async function refreshList() {
  if (busy.value) {
    refreshPending = true
    return
  }
  refreshPending = false
  busy.value = 'list'
  try {
    const result = await listAstraChats(props.accountId)
    if (disposed) return
    items.value = result.items
    listFailed.value = false
    if (!items.value.some(item => item.id === chat.value?.id)) clearChat()
  } catch {
    if (!disposed) listFailed.value = true
  } finally {
    finish()
  }
}
watch(() => props.refresh, refreshList, { immediate: true })

async function openChat(id: string) {
  if (busy.value) return
  busy.value = 'open'
  clearChat()
  try {
    const result = await getAstraChat(props.accountId, id)
    if (disposed) return
    chat.value = result
    if (props.routes.some(proxy => proxy.id === result.proxy_id)) egress.value = result.proxy_id
  } catch {
    if (!disposed) error.value = 'openError'
  } finally {
    finish()
  }
}

async function send() {
  const selected = chat.value
  const id = egress.value
  if (!selected || !canSend.value || id === '' || Date.parse(selected.expires_at) <= Date.now()) return
  if (id !== 0 && !props.routes.some(proxy => proxy.id === id &&
    (proxy.expires_at == null || Date.parse(proxy.expires_at) > Date.now()))) {
    egress.value = ''
    return
  }
  busy.value = 'send'
  try {
    const result = await continueAstraChat(props.accountId, selected.id, { proxy_id: id, message: message.value })
    if (disposed) return
    chat.value = result
    items.value = [result, ...items.value.filter(item => item.id !== selected.id)]
    message.value = ''
  } catch {
    if (!disposed) error.value = 'sendError'
  } finally {
    finish()
  }
}

async function release() {
  if (!chat.value || busy.value) return
  busy.value = 'release'
  try {
    const result = await releaseAstraChat(props.accountId, chat.value.id)
    if (disposed) return
    items.value = result.items
    listFailed.value = false
    clearChat()
  } catch {
    if (!disposed) error.value = 'releaseError'
  } finally {
    finish()
  }
}
</script>
