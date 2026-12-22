import { afterEach, describe, expect, it, vi } from 'vitest'
import { enableAutoUnmount, mount } from '@vue/test-utils'
import VersionBadge from '../VersionBadge.vue'

const { fetchVersion, performUpdate, store } = vi.hoisted(() => ({
  fetchVersion: vi.fn(),
  performUpdate: vi.fn(),
  store: {
    versionLoading: false,
    currentVersion: '0.2.29',
    latestVersion: '0.2.30',
    hasUpdate: true,
    releaseInfo: { html_url: 'https://example.com/release' },
    buildType: 'release'
  }
}))
vi.mock('@/stores', () => ({
  useAuthStore: () => ({ isAdmin: true }),
  useAppStore: () => ({ ...store, fetchVersion })
}))
vi.mock('@/api/admin/system', () => ({
  performUpdate,
  restartService: vi.fn(),
  getRollbackVersions: vi.fn(),
  rollback: vi.fn()
}))
vi.mock('@/composables/useClipboard', () => ({ useClipboard: () => ({ copied: false, copyToClipboard: vi.fn() }) }))
vi.mock('vue-i18n', () => ({ useI18n: () => ({ t: (key: string) => key }) }))

enableAutoUnmount(afterEach)
describe('VersionBadge', () => {
  it('shows a release update as information only and keeps the refresh and release links', async () => {
    const wrapper = mount(VersionBadge, { global: { stubs: { Icon: true } } })
    await wrapper.get('button').trigger('click')
    expect(wrapper.text()).toContain('version.updateAvailable')
    expect(wrapper.text()).toContain('v0.2.30')
    expect(wrapper.get('a[href="https://example.com/release"]').text()).toContain('version.viewChangelog')
    expect(wrapper.findAll('button').map(button => button.text())).not.toContain('version.updateNow')
    expect(wrapper.findAll('button')).toHaveLength(2)
    await wrapper.get('button[title="version.refresh"]').trigger('click')
    expect(fetchVersion).toHaveBeenCalledWith(true)
    expect(performUpdate).not.toHaveBeenCalled()
  })
})
