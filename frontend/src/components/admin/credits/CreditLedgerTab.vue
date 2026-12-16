<template>
  <div class="space-y-4">
    <!-- 筛选条 -->
    <div class="card p-4">
      <div class="flex flex-wrap items-center justify-between gap-3">
        <div class="flex flex-wrap items-center gap-2.5">
          <DateRangePicker
            v-model:start-date="startDate"
            v-model:end-date="endDate"
            @change="resetAndLoad"
          />
          <select v-model="realm" class="input py-1.5 text-xs w-28" @change="resetAndLoad">
            <option value="">全部域</option>
            <option value="cn">国内 CN</option>
            <option value="global">国际 Global</option>
          </select>
          <select v-model="direction" class="input py-1.5 text-xs w-28" @change="resetAndLoad">
            <option value="all">全部方向</option>
            <option value="in">仅获取 (+)</option>
            <option value="out">仅消耗 (-)</option>
          </select>
          <select v-model="source" class="input py-1.5 text-xs w-36" @change="resetAndLoad">
            <option value="">全部来源</option>
            <option value="balance_sync">定时余额刷新</option>
            <option value="checkin">每日签到</option>
            <option value="compensation">补偿领取</option>
            <option value="manual_query">手动查询</option>
          </select>
        </div>
        <div class="flex items-center gap-2">
          <button type="button" class="btn btn-secondary btn-sm" :disabled="!data?.items.length" @click="exportCSV">
            导出 CSV
          </button>
          <button type="button" class="btn btn-secondary btn-sm" :disabled="loading" @click="loadData">
            刷新
          </button>
        </div>
      </div>
    </div>

    <!-- 区间净增/净减汇总 -->
    <div v-if="data" class="grid grid-cols-3 gap-3">
      <div class="card p-4">
        <div class="text-xs text-slate-400">区间累计到账 (+)</div>
        <div class="mt-1 text-xl font-bold font-mono text-emerald-600 dark:text-emerald-400 tabular-nums">
          +{{ data.summary.total_in.toLocaleString() }}
        </div>
      </div>
      <div class="card p-4">
        <div class="text-xs text-slate-400">区间累计消耗 (-)</div>
        <div class="mt-1 text-xl font-bold font-mono text-rose-600 dark:text-rose-400 tabular-nums">
          -{{ data.summary.total_out.toLocaleString() }}
        </div>
      </div>
      <div class="card p-4">
        <div class="text-xs text-slate-400">区间净变动</div>
        <div
          class="mt-1 text-xl font-bold font-mono tabular-nums"
          :class="data.summary.net > 0 ? 'text-emerald-600 dark:text-emerald-400' : data.summary.net < 0 ? 'text-rose-600 dark:text-rose-400' : 'text-slate-700 dark:text-slate-300'"
        >
          {{ data.summary.net > 0 ? `+${data.summary.net.toLocaleString()}` : data.summary.net.toLocaleString() }}
        </div>
      </div>
    </div>

    <!-- 流水表格 -->
    <div class="card overflow-hidden">
      <div class="flex items-center justify-between border-b border-slate-100 px-5 py-3.5 dark:border-dark-700">
        <h3 class="text-sm font-semibold text-slate-900 dark:text-white">积分变动流水</h3>
        <span class="text-xs text-slate-400">每次真实查到余额与上次比对，变动即留痕</span>
      </div>
      <div v-if="loading" class="flex items-center justify-center py-12">
        <LoadingSpinner />
      </div>
      <div v-else class="overflow-x-auto">
        <table class="w-full text-left text-xs">
          <thead class="bg-slate-50 text-slate-500 dark:bg-dark-700/50 dark:text-slate-400">
            <tr>
              <th class="px-4 py-2.5 font-semibold">时间</th>
              <th class="px-4 py-2.5 font-semibold">账号</th>
              <th class="px-4 py-2.5 font-semibold text-right">变动</th>
              <th class="px-4 py-2.5 font-semibold text-right">窗口实测消耗</th>
              <th class="px-4 py-2.5 font-semibold text-right">变动前</th>
              <th class="px-4 py-2.5 font-semibold text-right">变动后余额</th>
              <th class="px-4 py-2.5 font-semibold">来源</th>
              <th class="px-4 py-2.5 font-semibold">说明</th>
            </tr>
          </thead>
          <tbody class="divide-y divide-slate-100 dark:divide-dark-700">
            <tr v-if="!data || data.items.length === 0">
              <td colspan="8" class="py-10 text-center text-slate-400">暂无积分变动记录</td>
            </tr>
            <tr v-for="item in data?.items || []" :key="item.id">
              <td class="px-4 py-2.5 font-mono text-slate-500 dark:text-slate-400 whitespace-nowrap">
                {{ formatTime(item.created_at) }}
              </td>
              <td class="px-4 py-2.5">
                <span class="font-medium text-slate-800 dark:text-slate-200">{{ item.account_name || `#${item.account_id}` }}</span>
                <span class="ml-1.5 rounded bg-slate-100 px-1.5 py-0.5 text-[10px] font-mono uppercase dark:bg-dark-700">
                  {{ item.realm }}
                </span>
              </td>
              <td
                class="px-4 py-2.5 text-right font-mono font-bold tabular-nums"
                :class="item.delta > 0 ? 'text-emerald-600 dark:text-emerald-400' : 'text-rose-600 dark:text-rose-400'"
              >
                {{ item.delta > 0 ? `+${item.delta.toLocaleString()}` : item.delta.toLocaleString() }}
              </td>
              <td class="px-4 py-2.5 text-right font-mono text-cyan-600 dark:text-cyan-400 tabular-nums">
                {{ item.measured_credits > 0 ? item.measured_credits.toFixed(2) : '-' }}
              </td>
              <td class="px-4 py-2.5 text-right font-mono text-slate-500 tabular-nums">
                {{ item.before_credits.toLocaleString() }}
              </td>
              <td class="px-4 py-2.5 text-right font-mono font-semibold text-slate-800 dark:text-white tabular-nums">
                {{ item.after_credits.toLocaleString() }}
              </td>
              <td class="px-4 py-2.5">
                <span class="rounded bg-slate-100 px-2 py-0.5 text-[10px] font-medium text-slate-600 dark:bg-dark-700 dark:text-slate-300">
                  {{ sourceLabel(item.source) }}
                </span>
              </td>
              <td class="px-4 py-2.5 text-slate-500 dark:text-slate-400">{{ item.note || '-' }}</td>
            </tr>
          </tbody>
        </table>
      </div>
      <Pagination
        v-if="data && data.total > 0"
        :dense="true"
        :page="page"
        :page-size="pageSize"
        :total="data.total"
        @update:page="(p) => { page = p; loadData() }"
        @update:page-size="(s) => { pageSize = s; page = 1; loadData() }"
      />
    </div>
  </div>
</template>

<script setup lang="ts">
import { onMounted, ref, watch } from 'vue'
import DateRangePicker from '@/components/common/DateRangePicker.vue'
import LoadingSpinner from '@/components/common/LoadingSpinner.vue'
import Pagination from '@/components/common/Pagination.vue'
import { creditsAPI, type WorkbuddyLedgerResponse } from '@/api/admin/credits'

const props = defineProps<{ reloadKey: number }>()

const formatDateStr = (d: Date) =>
  `${d.getFullYear()}-${String(d.getMonth() + 1).padStart(2, '0')}-${String(d.getDate()).padStart(2, '0')}`

const today = new Date()
const monthAgo = new Date(today)
monthAgo.setDate(today.getDate() - 29)

const startDate = ref(formatDateStr(monthAgo))
const endDate = ref(formatDateStr(today))
const realm = ref('')
const direction = ref<'all' | 'in' | 'out'>('all')
const source = ref('')
const page = ref(1)
const pageSize = ref(50)
const loading = ref(false)
const data = ref<WorkbuddyLedgerResponse | null>(null)

const sourceLabel = (s: string) => {
  switch (s) {
    case 'balance_sync': return '定时刷新'
    case 'checkin': return '每日签到'
    case 'compensation': return '补偿领取'
    case 'manual_query': return '手动查询'
    default: return s || '-'
  }
}

const formatTime = (raw: string) => {
  const d = new Date(raw)
  return Number.isNaN(d.getTime()) ? raw : d.toLocaleString()
}

const resetAndLoad = () => {
  page.value = 1
  void loadData()
}

const loadData = async () => {
  loading.value = true
  try {
    data.value = await creditsAPI.getLedger({
      page: page.value,
      page_size: pageSize.value,
      realm: realm.value || undefined,
      direction: direction.value,
      source: source.value || undefined,
      start_date: startDate.value,
      end_date: endDate.value,
      timezone: Intl.DateTimeFormat().resolvedOptions().timeZone,
    })
  } finally {
    loading.value = false
  }
}

const exportCSV = () => {
  const items = data.value?.items || []
  if (!items.length) return
  const headers = ['时间', '账号', '域', '变动', '窗口实测消耗', '变动前', '变动后', '来源', '说明']
  const rows = items.map((i) => [
    formatTime(i.created_at),
    i.account_name || `#${i.account_id}`,
    i.realm,
    String(i.delta),
    i.measured_credits > 0 ? i.measured_credits.toFixed(2) : '',
    String(i.before_credits),
    String(i.after_credits),
    sourceLabel(i.source),
    (i.note || '').replace(/"/g, '""'),
  ])
  const csv = '\uFEFF' + [headers, ...rows].map((r) => r.map((c) => `"${c}"`).join(',')).join('\n')
  const blob = new Blob([csv], { type: 'text/csv;charset=utf-8;' })
  const url = URL.createObjectURL(blob)
  const a = document.createElement('a')
  a.href = url
  a.download = `workbuddy-credit-ledger-${startDate.value}_${endDate.value}.csv`
  a.click()
  URL.revokeObjectURL(url)
}

onMounted(() => { void loadData() })
watch(() => props.reloadKey, () => { void loadData() })
</script>
