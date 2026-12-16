<template>
  <AppLayout>
    <div class="space-y-4">
      <!-- 顶部导航栏：独立菜单页内 Tab + 批量刷新余额 -->
      <div class="card">
        <div class="flex flex-wrap items-center justify-between gap-3 border-b border-gray-200 px-3 dark:border-dark-700 sm:px-5">
          <div class="flex flex-wrap items-center gap-1">
            <button
              v-for="tab in tabs"
              :key="tab.key"
              type="button"
              class="-mb-px inline-flex items-center gap-1.5 border-b-2 px-3 py-3 text-sm font-medium transition-colors sm:px-4"
              :class="activeTab === tab.key
                ? 'border-primary-500 text-primary-600 dark:text-primary-400'
                : 'border-transparent text-gray-500 hover:border-gray-300 hover:text-gray-700 dark:text-gray-400 dark:hover:border-dark-500 dark:hover:text-gray-200'"
              @click="switchTab(tab.key)"
            >
              <span>{{ tab.label }}</span>
            </button>
          </div>
          <div v-if="activeTab !== 'models'" class="flex items-center gap-2 py-2">
            <button
              type="button"
              class="btn btn-secondary btn-sm"
              :disabled="refreshingAll"
              @click="handleRefreshAllBalances"
            >
              {{ refreshingAll ? '正在刷新余额…' : '刷新全部余额' }}
            </button>
          </div>
        </div>
      </div>

      <!-- Tab 内容区 -->
      <CreditOverviewTab v-if="activeTab === 'overview'" :reload-key="reloadKey" />
      <CreditTrendsTab v-else-if="activeTab === 'trends'" :reload-key="reloadKey" />
      <CreditConsumptionTab v-else-if="activeTab === 'consumption'" :reload-key="reloadKey" />
      <CreditModelsTab v-else-if="activeTab === 'models'" />
      <CreditLedgerTab v-else :reload-key="reloadKey" />
    </div>
  </AppLayout>
</template>

<script setup lang="ts">
import { ref, watch } from 'vue'
import { useRoute, useRouter } from 'vue-router'
import AppLayout from '@/components/layout/AppLayout.vue'
import { creditsAPI } from '@/api/admin/credits'
import { useAppStore } from '@/stores/app'
import CreditOverviewTab from '@/components/admin/credits/CreditOverviewTab.vue'
import CreditTrendsTab from '@/components/admin/credits/CreditTrendsTab.vue'
import CreditConsumptionTab from '@/components/admin/credits/CreditConsumptionTab.vue'
import CreditLedgerTab from '@/components/admin/credits/CreditLedgerTab.vue'
import CreditModelsTab from '@/components/admin/credits/CreditModelsTab.vue'

type CreditTabKey = 'overview' | 'trends' | 'consumption' | 'ledger' | 'models'

const tabs: { key: CreditTabKey; label: string }[] = [
  { key: 'overview', label: '概览与构成' },
  { key: 'trends', label: '余额趋势' },
  { key: 'consumption', label: '消耗分析' },
  { key: 'ledger', label: '变动流水' },
  { key: 'models', label: '模型与档位' },
]

const route = useRoute()
const router = useRouter()
const appStore = useAppStore()

const resolveTab = (raw: unknown): CreditTabKey => {
  const s = String(raw || '').toLowerCase()
  if (s === 'trends' || s === 'consumption' || s === 'ledger' || s === 'models') return s
  return 'overview'
}

const activeTab = ref<CreditTabKey>(resolveTab(route.query.tab))
const reloadKey = ref(0)
const refreshingAll = ref(false)

watch(
  () => route.query.tab,
  (val) => {
    activeTab.value = resolveTab(val)
  }
)

const switchTab = (key: CreditTabKey) => {
  activeTab.value = key
  if (route.query.tab !== key) {
    void router.replace({ query: { ...route.query, tab: key } })
  }
}

const handleRefreshAllBalances = async () => {
  if (refreshingAll.value) return
  refreshingAll.value = true
  try {
    const res = await creditsAPI.refreshAllBalances()
    const firstFail = res.items?.find((item) => !item.success)
    const failDetail = firstFail?.error ? `（${firstFail.account_name || `#${firstFail.account_id}`}：${firstFail.error.slice(0, 80)}）` : ''
    appStore.showSuccess(`余额刷新完成：成功 ${res.succeeded} 个，失败 ${res.failed} 个${failDetail}`)
    reloadKey.value++
  } catch (err: any) {
    appStore.showError(err?.message || '刷新余额失败')
  } finally {
    refreshingAll.value = false
  }
}
</script>
