import { flushPromises, mount } from '@vue/test-utils'
import { describe, expect, it, vi } from 'vitest'
import CreditModelsTab from '../CreditModelsTab.vue'
import { getModelCatalog, getThinkingPolicy, saveThinkingPolicy } from '@/api/admin/credits'

vi.mock('@/api/admin/credits', () => ({
  getModelCatalog: vi.fn(),
  getThinkingPolicy: vi.fn(),
  saveThinkingPolicy: vi.fn(),
}))
vi.mock('@/stores/app', () => ({ useAppStore: () => ({ showSuccess: vi.fn() }) }))

describe('WorkBuddy 模型与档位', () => {
  it('按域展示允许的档位，强制刷新不丢编辑，保存时按域分开提交', async () => {
    vi.mocked(getModelCatalog).mockResolvedValue([
      { realm: 'cn', status: 'live', models: [{ id: 'demo', display: 'Demo CN', efforts: ['low', 'high'], can_disable_thinking: true }] },
      { realm: 'global', status: 'unavailable', models: [{ id: 'demo', display: 'Demo Global', efforts: ['high'] }] },
    ])
    vi.mocked(getThinkingPolicy).mockResolvedValue({ mode: 'disabled', model_defaults: {} })
    vi.mocked(saveThinkingPolicy).mockResolvedValue(undefined)
    const wrapper = mount(CreditModelsTab)
    await flushPromises()

    expect(wrapper.get('select[aria-label="国内版 CN demo 网关档位"]').text()).toContain('关闭思考')
    expect(wrapper.get('select[aria-label="国际版 Global demo 网关档位"]').text()).not.toContain('关闭思考')
    expect(wrapper.text()).toContain('上游目录不可用，显示静态参考')
    await wrapper.get('select[aria-label="按域筛选"]').setValue('cn')
    expect(wrapper.text()).not.toContain('Demo Global')
    await wrapper.get('#workbuddy-thinking-mode').setValue('client')
    await wrapper.get('select[aria-label="国内版 CN demo 网关档位"]').setValue('off')
    await wrapper.findAll('button').find(button => button.text() === '重新获取')!.trigger('click')
    await flushPromises()
    expect(getModelCatalog).toHaveBeenLastCalledWith(true)
    await wrapper.findAll('button').find(button => button.text() === '保存设置')!.trigger('click')
    await flushPromises()
    expect(saveThinkingPolicy).toHaveBeenCalledWith({ mode: 'client', model_defaults: { 'cn:demo': 'off' } })
    wrapper.unmount()
  })
})
