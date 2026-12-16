<template>
  <BaseDialog
    :show="show"
    :title="t('admin.accounts.oauth.workbuddy.reauthTitle')"
    width="normal"
    @close="handleClose"
  >
    <div v-if="account" class="space-y-4">
      <div
        class="rounded-lg border border-gray-200 bg-gray-50 p-4 dark:border-dark-600 dark:bg-dark-700"
      >
        <div class="flex items-center gap-3">
          <div
            class="flex h-10 w-10 items-center justify-center rounded-lg bg-gradient-to-br from-sky-500 to-blue-600"
          >
            <Icon name="sparkles" size="md" class="text-white" />
          </div>
          <div>
            <span class="block font-semibold text-gray-900 dark:text-white">{{ account.name }}</span>
            <span class="text-sm text-gray-500 dark:text-gray-400">
              {{ t('admin.accounts.oauth.workbuddy.reauthDesc') }}
            </span>
          </div>
        </div>
      </div>

      <!-- 导入方式 -->
      <div class="flex gap-4">
        <label class="flex cursor-pointer items-center gap-2">
          <input v-model="importMode" type="radio" value="device" class="text-primary-600 focus:ring-primary-500" />
          <span class="text-sm text-gray-700 dark:text-gray-300">{{ t('admin.accounts.oauth.workbuddy.deviceAuth') }}</span>
        </label>
        <label class="flex cursor-pointer items-center gap-2">
          <input v-model="importMode" type="radio" value="json" class="text-primary-600 focus:ring-primary-500" />
          <span class="text-sm text-gray-700 dark:text-gray-300">{{ t('admin.accounts.oauth.workbuddy.jsonImport') }}</span>
        </label>
      </div>

      <!-- 设备授权流 -->
      <DeviceAuthFlow
        v-if="importMode === 'device'"
        :title="t('admin.accounts.oauth.workbuddy.flowTitle')"
        :description="t('admin.accounts.oauth.workbuddy.reauthFlowDesc')"
        :start="startLogin"
        :poll="pollLogin"
        :success-hint="authorizedHint"
        @success="handleAuthSuccess"
      />

      <!-- JSON 凭据手动导入 -->
      <div v-else class="rounded-lg border border-blue-200 bg-blue-50 p-4 dark:border-blue-700 dark:bg-blue-900/30">
        <h4 class="mb-1 font-semibold text-blue-900 dark:text-blue-200">
          {{ t('admin.accounts.oauth.workbuddy.jsonTitle') }}
        </h4>
        <p class="mb-3 text-sm text-blue-700 dark:text-blue-300">
          {{ t('admin.accounts.oauth.workbuddy.reauthJsonDesc') }}
        </p>
        <textarea
          v-model="jsonInput"
          rows="6"
          class="input w-full resize-y font-mono text-xs"
          :placeholder="t('admin.accounts.oauth.workbuddy.jsonPlaceholder')"
          spellcheck="false"
        ></textarea>
        <p v-if="jsonParseError" class="mt-1 text-xs text-red-600 dark:text-red-400">{{ jsonParseError }}</p>
      </div>

      <p v-if="errorMessage" class="text-xs text-red-600 dark:text-red-400">{{ errorMessage }}</p>
    </div>

    <template #footer>
      <div class="flex justify-end gap-3">
        <button type="button" class="btn btn-secondary" @click="handleClose">
          {{ t('common.cancel') }}
        </button>
        <button
          type="button"
          :disabled="!canSubmit || submitting"
          class="btn btn-primary"
          data-testid="workbuddy-reauth-submit"
          @click="handleSubmit"
        >
          <span v-if="submitting" class="mr-2 inline-block h-4 w-4 animate-spin rounded-full border-2 border-white/40 border-t-white"></span>
          <Icon v-else name="check" size="sm" class="mr-2" />
          {{ submitting ? t('admin.accounts.oauth.workbuddy.reauthorizing') : t('admin.accounts.oauth.workbuddy.reauthorize') }}
        </button>
      </div>
    </template>
  </BaseDialog>
</template>

<script setup lang="ts">
import { computed, ref, watch } from 'vue'
import { useI18n } from 'vue-i18n'
import { useAppStore } from '@/stores/app'
import { adminAPI } from '@/api/admin'
import type { DeviceLoginPollResponse } from '@/api/admin/platformOps'
import type { Account } from '@/types'
import BaseDialog from '@/components/common/BaseDialog.vue'
import DeviceAuthFlow from '@/components/account/DeviceAuthFlow.vue'
import Icon from '@/components/icons/Icon.vue'

/**
 * WorkBuddy 重新授权弹窗：对已有账号重新走设备授权（或粘贴 JSON 凭据），
 * 原地更新认证凭据并清除错误/恢复调度，保留模型映射等运营配置。
 */
const props = defineProps<{
  show: boolean
  account: Account | null
}>()

const emit = defineEmits<{
  close: []
  reauthorized: [account: Account]
}>()

const { t } = useI18n()
const appStore = useAppStore()

const importMode = ref<'device' | 'json'>('device')
const jsonInput = ref('')
const deviceState = ref<{ state: string; credentials?: Record<string, unknown> } | null>(null)
const submitting = ref(false)
const errorMessage = ref('')

const realm = computed<'cn' | 'global'>(() => {
  const creds = (props.account?.credentials || {}) as Record<string, unknown>
  const value = typeof creds.realm === 'string' ? creds.realm.trim().toLowerCase() : ''
  return value === 'global' ? 'global' : 'cn'
})

const parsedJson = computed<Record<string, unknown> | null>(() => {
  const raw = jsonInput.value.trim()
  if (!raw) return null
  try {
    const parsed = JSON.parse(raw)
    if (parsed && typeof parsed === 'object' && !Array.isArray(parsed)) {
      return parsed as Record<string, unknown>
    }
    return null
  } catch {
    return null
  }
})

const jsonParseError = computed(() => {
  const raw = jsonInput.value.trim()
  if (!raw || parsedJson.value) return ''
  return t('admin.accounts.oauth.workbuddy.jsonInvalid')
})

const canSubmit = computed(() => {
  if (submitting.value) return false
  if (importMode.value === 'json') return !!parsedJson.value
  return !!deviceState.value
})

const authorizedHint = computed(() =>
  deviceState.value ? t('admin.accounts.oauth.workbuddy.reauthorizedHint') : ''
)

const resetState = () => {
  importMode.value = 'device'
  jsonInput.value = ''
  deviceState.value = null
  submitting.value = false
  errorMessage.value = ''
}

watch(
  () => props.show,
  (visible) => {
    if (visible) {
      resetState()
    }
  }
)

const startLogin = () => adminAPI.platformOps.workbuddyLoginStart(realm.value)
const pollLogin = (state: string): Promise<DeviceLoginPollResponse> =>
  adminAPI.platformOps.workbuddyLoginPoll(state)

const handleAuthSuccess = (payload: { state: string; credentials?: Record<string, unknown> }) => {
  deviceState.value = { state: payload.state, credentials: payload.credentials }
}

const handleClose = () => {
  emit('close')
}

const handleSubmit = async () => {
  if (!props.account || !canSubmit.value) return
  submitting.value = true
  errorMessage.value = ''
  try {
    let payload: { state?: string; credentials?: Record<string, unknown> } = {}
    if (importMode.value === 'json' && parsedJson.value) {
      payload.credentials = parsedJson.value
    } else if (deviceState.value) {
      payload.state = deviceState.value.state
    }
    const updated = await adminAPI.platformOps.workbuddyReauthorizeAccount(props.account.id, payload)
    appStore.showSuccess(t('admin.accounts.oauth.workbuddy.reauthSuccess'))
    emit('reauthorized', updated)
    handleClose()
  } catch (err) {
    errorMessage.value = (err as { message?: string })?.message || t('admin.accounts.oauth.workbuddy.reauthFailed')
    appStore.showError(errorMessage.value)
  } finally {
    submitting.value = false
  }
}
</script>
