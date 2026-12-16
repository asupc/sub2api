import { mount } from '@vue/test-utils'
import { describe, expect, it, vi } from 'vitest'
import AccountActionMenu from '../AccountActionMenu.vue'
import type { Account } from '@/types'

vi.mock('vue-i18n', async () => {
  const actual = await vi.importActual<typeof import('vue-i18n')>('vue-i18n')
  return {
    ...actual,
    useI18n: () => ({ t: (key: string) => key })
  }
})

function makeAccount(overrides: Partial<Account>): Account {
  return {
    id: 1,
    name: 'test-account',
    platform: 'workbuddy',
    type: 'oauth',
    proxy_id: null,
    concurrency: 3,
    priority: 50,
    status: 'error',
    error_message: 'wb_refresh_revoked',
    last_used_at: null,
    expires_at: null,
    auto_pause_on_expired: false,
    created_at: '2026-01-01T00:00:00Z',
    updated_at: '2026-01-01T00:00:00Z',
    schedulable: false,
    rate_limited_at: null,
    rate_limit_reset_at: null,
    overload_until: null,
    temp_unschedulable_until: null,
    temp_unschedulable_reason: null,
    session_window_start: null,
    session_window_end: null,
    session_window_status: null,
    ...overrides
  }
}

const anchorRect = new DOMRect(100, 100, 24, 24)

const getBodyButton = (testId: string) =>
  document.body.querySelector<HTMLButtonElement>(`[data-testid="${testId}"]`)

describe('AccountActionMenu — WorkBuddy 重新授权入口', () => {
  it('WorkBuddy OAuth 账号显示重新授权按钮并通知父组件', async () => {
    document.body.innerHTML = ''
    const account = makeAccount({})
    const wrapper = mount(AccountActionMenu, {
      props: { show: true, account, anchorRect },
      attachTo: document.body
    })
    const button = getBodyButton('workbuddy-reauth-entry')
    expect(button).toBeTruthy()
    expect(button!.textContent).toContain('admin.accounts.reAuthorize')

    button!.click()
    await wrapper.vm.$nextTick()
    expect(wrapper.emitted('reauth')?.[0]?.[0]).toMatchObject({ id: 1, platform: 'workbuddy' })
    expect(wrapper.emitted('close')).toBeTruthy()
    wrapper.unmount()
  })

  it('WorkBuddy 影子账号不显示重新授权按钮', () => {
    document.body.innerHTML = ''
    const wrapper = mount(AccountActionMenu, {
      props: { show: true, account: makeAccount({ parent_account_id: 7 }), anchorRect },
      attachTo: document.body
    })
    expect(getBodyButton('workbuddy-reauth-entry')).toBeNull()
    wrapper.unmount()
  })

  it.each(['qoder', 'trae'] as const)('%s 账号仍不显示通用重新授权入口', (platform) => {
    document.body.innerHTML = ''
    const wrapper = mount(AccountActionMenu, {
      props: { show: true, account: makeAccount({ platform }), anchorRect },
      attachTo: document.body
    })
    expect(getBodyButton('workbuddy-reauth-entry')).toBeNull()
    expect(document.body.textContent).not.toContain('admin.accounts.reAuthorize')
    wrapper.unmount()
  })
})
