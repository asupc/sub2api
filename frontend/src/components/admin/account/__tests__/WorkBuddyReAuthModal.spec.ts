import { flushPromises, mount } from '@vue/test-utils'
import { beforeEach, describe, expect, it, vi } from 'vitest'
import WorkBuddyReAuthModal from '../WorkBuddyReAuthModal.vue'
import DeviceAuthFlow from '@/components/account/DeviceAuthFlow.vue'
import type { Account } from '@/types'

const { workbuddyReauthorizeAccount, workbuddyLoginStart, workbuddyLoginPoll, showSuccess, showError } =
  vi.hoisted(() => ({
    workbuddyReauthorizeAccount: vi.fn(),
    workbuddyLoginStart: vi.fn(),
    workbuddyLoginPoll: vi.fn(),
    showSuccess: vi.fn(),
    showError: vi.fn()
  }))

vi.mock('@/api/admin', () => ({
  adminAPI: {
    platformOps: {
      workbuddyReauthorizeAccount,
      workbuddyLoginStart,
      workbuddyLoginPoll
    }
  }
}))

vi.mock('@/stores/app', () => ({
  useAppStore: () => ({ showSuccess, showError })
}))

vi.mock('vue-i18n', async () => {
  const actual = await vi.importActual<typeof import('vue-i18n')>('vue-i18n')
  return {
    ...actual,
    useI18n: () => ({ t: (key: string) => key })
  }
})

vi.mock('@/composables/useClipboard', () => ({
  useClipboard: () => ({ copied: false, copyToClipboard: vi.fn() })
}))

const baseAccount = {
  id: 9,
  name: 'wb-1',
  platform: 'workbuddy',
  type: 'oauth',
  credentials: { realm: 'global' },
  credentials_status: {}
} as unknown as Account

const mountModal = (account: Account = baseAccount) =>
  mount(WorkBuddyReAuthModal, { props: { show: true, account }, attachTo: document.body })

const getSubmitButton = () =>
  document.body.querySelector<HTMLButtonElement>('[data-testid="workbuddy-reauth-submit"]')!

describe('WorkBuddyReAuthModal', () => {
  beforeEach(() => {
    document.body.innerHTML = ''
    workbuddyReauthorizeAccount.mockReset().mockResolvedValue({ ...baseAccount, status: 'active' })
    workbuddyLoginStart.mockReset()
    workbuddyLoginPoll.mockReset()
    showSuccess.mockReset()
    showError.mockReset()
  })

  it('设备授权成功后以 state 调重新授权接口并回传更新后的账号', async () => {
    const wrapper = mountModal()
    const flow = wrapper.findComponent(DeviceAuthFlow)
    expect(flow.exists()).toBe(true)
    flow.vm.$emit('success', { state: 'st-1', credentials: { access_token: 'at' } })
    await flushPromises()

    const submit = getSubmitButton()
    expect(submit.disabled).toBe(false)
    submit.click()
    await flushPromises()

    expect(workbuddyReauthorizeAccount).toHaveBeenCalledWith(9, { state: 'st-1' })
    expect(showSuccess).toHaveBeenCalledWith('admin.accounts.oauth.workbuddy.reauthSuccess')
    expect(wrapper.emitted('reauthorized')).toHaveLength(1)
    expect(wrapper.emitted('close')).toHaveLength(1)
    wrapper.unmount()
  })

  it('JSON 凭据模式：无效 JSON 禁用提交，有效 JSON 以 credentials 调重新授权', async () => {
    const wrapper = mountModal()
    const jsonRadio = Array.from(document.body.querySelectorAll<HTMLInputElement>('input[type="radio"]')).find(
      (r) => r.value === 'json'
    )!
    jsonRadio.click()
    await flushPromises()

    const textarea = document.body.querySelector<HTMLTextAreaElement>('textarea')!
    textarea.value = 'not-json'
    textarea.dispatchEvent(new Event('input'))
    await flushPromises()
    expect(document.body.textContent).toContain('admin.accounts.oauth.workbuddy.jsonInvalid')
    expect(getSubmitButton().disabled).toBe(true)

    textarea.value = '{"access_token":"at2","refresh_token":"rt2","uid":"u1","realm":"cn"}'
    textarea.dispatchEvent(new Event('input'))
    await flushPromises()
    getSubmitButton().click()
    await flushPromises()

    expect(workbuddyReauthorizeAccount).toHaveBeenCalledWith(9, {
      credentials: { access_token: 'at2', refresh_token: 'rt2', uid: 'u1', realm: 'cn' }
    })
    wrapper.unmount()
  })

  it('重新授权失败时展示错误且不触发 reauthorized', async () => {
    workbuddyReauthorizeAccount.mockRejectedValue(new Error('WORKBUDDY_OAUTH_ACCOUNT_MISMATCH'))
    const wrapper = mountModal()
    wrapper.findComponent(DeviceAuthFlow).vm.$emit('success', { state: 'st-2' })
    await flushPromises()
    getSubmitButton().click()
    await flushPromises()

    expect(showError).toHaveBeenCalledWith('WORKBUDDY_OAUTH_ACCOUNT_MISMATCH')
    expect(document.body.textContent).toContain('WORKBUDDY_OAUTH_ACCOUNT_MISMATCH')
    expect(wrapper.emitted('reauthorized')).toBeUndefined()
    wrapper.unmount()
  })
})
