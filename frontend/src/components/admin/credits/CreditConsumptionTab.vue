<template>
  <div class="space-y-4">
    <!-- 顶部筛选条 -->
    <div class="card p-4">
      <div class="flex flex-wrap items-center justify-between gap-3">
        <div class="flex flex-wrap items-center gap-2.5">
          <DateRangePicker
            v-model:start-date="startDate"
            v-model:end-date="endDate"
            @change="loadData"
          />
          <select v-model="granularity" class="input py-1.5 text-xs w-28" @change="loadData">
            <option value="hour">按小时</option>
            <option value="day">按天</option>
          </select>
          <select v-model="realm" class="input py-1.5 text-xs w-32" @change="loadData">
            <option value="">全部域</option>
            <option value="cn">国内版 CN</option>
            <option value="global">国际版 Global</option>
          </select>
          <input
            v-model.trim="modelFilter"
            type="search"
            placeholder="按模型筛选"
            class="input py-1.5 text-xs w-44"
            @keyup.enter="loadData"
          />
        </div>
        <button type="button" class="btn btn-secondary btn-sm" :disabled="loading" @click="loadData">
          刷新
        </button>
      </div>
    </div>

    <div v-if="loading" class="card flex items-center justify-center py-12">
      <LoadingSpinner />
    </div>
    <template v-else-if="data">
      <!-- 6 格核心 KPI -->
      <div class="grid grid-cols-2 gap-3 md:grid-cols-3 lg:grid-cols-6">
        <div class="card p-4">
          <div class="text-xs text-slate-400">实测消耗积分</div>
          <div class="mt-1 text-xl font-bold font-mono text-teal-600 dark:text-teal-400 tabular-nums">
            {{ formatCredits(data.kpi.total_credits) }}
          </div>
        </div>
        <div class="card p-4">
          <div class="text-xs text-slate-400">计费观测请求</div>
          <div class="mt-1 text-xl font-bold font-mono text-slate-900 dark:text-white tabular-nums">
            {{ data.kpi.credit_samples.toLocaleString() }}
          </div>
          <div class="text-[10px] text-slate-400 tabular-nums">总请求 {{ data.kpi.total_requests.toLocaleString() }}</div>
        </div>
        <div class="card p-4">
          <div class="text-xs text-slate-400">均次积分</div>
          <div class="mt-1 text-xl font-bold font-mono text-slate-900 dark:text-white tabular-nums">
            {{ formatCredits(data.kpi.avg_credits_per_req) }}
          </div>
        </div>
        <div class="card p-4" title="Token ÷ 积分（仅统计同时观测到积分与 Token 的请求）">
          <div class="text-xs text-slate-400">Token / 积分</div>
          <div class="mt-1 text-xl font-bold font-mono text-amber-600 dark:text-amber-400 tabular-nums">
            {{ data.kpi.tokens_per_credit > 0 ? formatTokens(data.kpi.tokens_per_credit) : '-' }}
          </div>
        </div>
        <div class="card p-4">
          <div class="text-xs text-slate-400">总 Token</div>
          <div class="mt-1 text-xl font-bold font-mono text-slate-900 dark:text-white tabular-nums">
            {{ formatTokens(data.kpi.total_tokens) }}
          </div>
        </div>
        <div class="card p-4">
          <div class="text-xs text-slate-400">缓存命中率</div>
          <div class="mt-1 text-xl font-bold font-mono text-cyan-600 dark:text-cyan-400 tabular-nums">
            {{ data.kpi.cache_hit_rate.toFixed(1) }}%
          </div>
        </div>
      </div>

      <!-- 双轴趋势图：Token 堆叠柱 + 积分折线 -->
      <div class="card p-5 space-y-3">
        <div class="flex flex-wrap items-center justify-between gap-2">
          <h3 class="text-sm font-semibold text-slate-900 dark:text-white">
            Token 与积分消耗趋势（{{ granularity === 'hour' ? '按小时' : '按天' }}）
          </h3>
          <div class="flex items-center gap-3 text-xs text-slate-500 dark:text-slate-400">
            <span class="inline-flex items-center gap-1"><i class="inline-block h-2.5 w-2.5 rounded-xs bg-sky-500"></i>Prompt</span>
            <span class="inline-flex items-center gap-1"><i class="inline-block h-2.5 w-2.5 rounded-xs bg-violet-500"></i>Completion</span>
            <span class="inline-flex items-center gap-1"><i class="inline-block h-2.5 w-2.5 rounded-full bg-amber-500"></i>积分消耗</span>
          </div>
        </div>
        <div v-if="data.periods.length === 0" class="py-12 text-center text-xs text-slate-400">
          所选时间范围内暂无 WorkBuddy 请求数据
        </div>
        <div v-else class="w-full overflow-x-auto">
          <svg :viewBox="`0 0 ${svgW} ${svgH}`" class="w-full min-w-[600px] h-56">
            <!-- Token 堆叠柱 -->
            <g v-for="(p, idx) in data.periods" :key="p.period">
              <rect
                :x="barX(idx)"
                :y="tokenBarY(p.prompt_tokens + p.completion_tokens)"
                :width="barW"
                :height="Math.max(1, tokenBarH(p.prompt_tokens))"
                class="fill-sky-500/80"
                rx="1.5"
              >
                <title>{{ p.period }} · Prompt {{ formatTokens(p.prompt_tokens) }} · Completion {{ formatTokens(p.completion_tokens) }} · 积分 {{ formatCredits(p.credits) }}</title>
              </rect>
              <rect
                :x="barX(idx)"
                :y="tokenBarY(p.completion_tokens)"
                :width="barW"
                :height="Math.max(0, tokenBarH(p.completion_tokens))"
                class="fill-violet-500/85"
                rx="1.5"
              />
            </g>
            <!-- 积分消耗右轴折线 -->
            <polyline
              v-if="maxCredits > 0"
              fill="none"
              stroke="#f59e0b"
              stroke-width="2"
              stroke-linejoin="round"
              :points="creditPolyline"
            />
            <circle
              v-for="(p, idx) in data.periods"
              :key="`pt-${p.period}`"
              v-show="maxCredits > 0"
              :cx="barX(idx) + barW / 2"
              :cy="creditY(p.credits)"
              r="2.5"
              fill="#f59e0b"
            >
              <title>{{ p.period }} · 实测积分 {{ formatCredits(p.credits) }}</title>
            </circle>
          </svg>
        </div>
      </div>

      <!-- 积分与 Token 按时段明细表 -->
      <div class="card overflow-hidden">
        <div class="flex flex-wrap items-center justify-between gap-2 border-b border-slate-100 px-5 py-3.5 dark:border-dark-700">
          <h3 class="text-sm font-semibold text-slate-900 dark:text-white">积分与 Token 按时段</h3>
          <span class="text-xs text-slate-400">积分取上游 usage.credit（未观测到的请求不计）；兑换率 = token ÷ 积分</span>
        </div>
        <div class="max-h-80 overflow-auto">
          <table class="w-full text-left text-xs">
            <thead class="sticky top-0 bg-slate-50 text-slate-500 dark:bg-dark-700/80 dark:text-slate-400">
              <tr>
                <th class="px-4 py-2.5 font-semibold">时段</th>
                <th class="px-4 py-2.5 font-semibold text-right">请求</th>
                <th class="px-4 py-2.5 font-semibold text-right">Prompt</th>
                <th class="px-4 py-2.5 font-semibold text-right">Completion</th>
                <th class="px-4 py-2.5 font-semibold text-right">合计 Token</th>
                <th class="px-4 py-2.5 font-semibold text-right">积分</th>
                <th class="px-4 py-2.5 font-semibold text-right">token / 积分</th>
                <th class="px-4 py-2.5 font-semibold text-right">缓存命中</th>
              </tr>
            </thead>
            <tbody class="divide-y divide-slate-100 dark:divide-dark-700">
              <tr v-if="data.periods.length === 0">
                <td colspan="8" class="py-8 text-center text-slate-400">暂无时段数据</td>
              </tr>
              <tr v-for="p in [...data.periods].reverse()" :key="p.period">
                <td class="px-4 py-2 font-mono text-slate-700 dark:text-slate-300">{{ p.period }}</td>
                <td class="px-4 py-2 text-right font-mono tabular-nums">{{ p.requests.toLocaleString() }}</td>
                <td class="px-4 py-2 text-right font-mono text-slate-500 tabular-nums">{{ formatTokens(p.prompt_tokens) }}</td>
                <td class="px-4 py-2 text-right font-mono text-slate-500 tabular-nums">{{ formatTokens(p.completion_tokens) }}</td>
                <td class="px-4 py-2 text-right font-mono font-semibold tabular-nums">{{ formatTokens(p.total_tokens) }}</td>
                <td class="px-4 py-2 text-right font-mono font-semibold text-teal-600 dark:text-teal-400 tabular-nums">{{ formatCredits(p.credits) }}</td>
                <td class="px-4 py-2 text-right font-mono text-amber-600 dark:text-amber-400 tabular-nums">
                  {{ p.tokens_per_credit > 0 ? formatTokens(p.tokens_per_credit) : '-' }}
                </td>
                <td class="px-4 py-2 text-right font-mono text-cyan-600 dark:text-cyan-400 tabular-nums">{{ p.cache_hit_rate.toFixed(1) }}%</td>
              </tr>
            </tbody>
          </table>
        </div>
      </div>

      <!-- 积分扣除历史多维表：按账号 / 按模型 -->
      <div class="card overflow-hidden">
        <div class="flex flex-wrap items-center justify-between gap-3 border-b border-slate-100 px-5 py-3.5 dark:border-dark-700">
          <div class="flex items-center gap-3">
            <h3 class="text-sm font-semibold text-slate-900 dark:text-white">积分扣除聚合</h3>
            <div class="inline-flex rounded-lg border border-slate-200 bg-slate-50 p-0.5 text-xs dark:border-dark-600 dark:bg-dark-700">
              <button
                type="button"
                class="rounded-md px-2.5 py-1 font-medium"
                :class="dimTab === 'account' ? 'bg-white text-slate-900 shadow-xs dark:bg-dark-800 dark:text-white' : 'text-slate-500 dark:text-slate-400'"
                @click="dimTab = 'account'"
              >
                按账号 ({{ data.by_account.length }})
              </button>
              <button
                type="button"
                class="rounded-md px-2.5 py-1 font-medium"
                :class="dimTab === 'model' ? 'bg-white text-slate-900 shadow-xs dark:bg-dark-800 dark:text-white' : 'text-slate-500 dark:text-slate-400'"
                @click="dimTab = 'model'"
              >
                按模型 ({{ data.by_model.length }})
              </button>
            </div>
          </div>
          <select v-model="sortKey" class="input py-1 text-xs w-36">
            <option value="credits">按消耗积分排序</option>
            <option value="tokens">按总 Token 排序</option>
            <option value="requests">按请求数排序</option>
            <option value="tpc">按 token/积分排序</option>
          </select>
        </div>
        <div class="overflow-x-auto">
          <table class="w-full text-left text-xs">
            <thead class="bg-slate-50 text-slate-500 dark:bg-dark-700/50 dark:text-slate-400">
              <tr>
                <th class="px-4 py-2.5 font-semibold">{{ dimTab === 'account' ? '账号' : '模型' }}</th>
                <th class="px-4 py-2.5 font-semibold text-right">请求</th>
                <th class="px-4 py-2.5 font-semibold text-right">计费样本</th>
                <th class="px-4 py-2.5 font-semibold text-right">合计 Token</th>
                <th class="px-4 py-2.5 font-semibold text-right">消耗积分</th>
                <th class="px-4 py-2.5 font-semibold text-right">均次积分</th>
                <th class="px-4 py-2.5 font-semibold text-right">token / 积分</th>
                <th class="px-4 py-2.5 font-semibold text-right">缓存命中</th>
              </tr>
            </thead>
            <tbody class="divide-y divide-slate-100 dark:divide-dark-700">
              <tr v-if="sortedDimRows.length === 0">
                <td colspan="8" class="py-8 text-center text-slate-400">暂无数据</td>
              </tr>
              <tr v-for="row in sortedDimRows" :key="row.key">
                <td class="px-4 py-2.5 font-medium text-slate-800 dark:text-slate-200">
                  {{ row.label }}
                  <span v-if="row.realm" class="ml-1.5 rounded bg-slate-100 px-1.5 py-0.5 text-[10px] font-mono uppercase dark:bg-dark-700">
                    {{ row.realm }}
                  </span>
                </td>
                <td class="px-4 py-2.5 text-right font-mono tabular-nums">{{ row.requests.toLocaleString() }}</td>
                <td class="px-4 py-2.5 text-right font-mono text-slate-500 tabular-nums">{{ row.credit_samples.toLocaleString() }}</td>
                <td class="px-4 py-2.5 text-right font-mono tabular-nums">{{ formatTokens(row.total_tokens) }}</td>
                <td class="px-4 py-2.5 text-right font-mono font-semibold text-teal-600 dark:text-teal-400 tabular-nums">{{ formatCredits(row.credits) }}</td>
                <td class="px-4 py-2.5 text-right font-mono tabular-nums">{{ formatCredits(row.avg_credits_per_req) }}</td>
                <td class="px-4 py-2.5 text-right font-mono text-amber-600 dark:text-amber-400 tabular-nums">
                  {{ row.tokens_per_credit > 0 ? formatTokens(row.tokens_per_credit) : '-' }}
                </td>
                <td class="px-4 py-2.5 text-right font-mono text-cyan-600 dark:text-cyan-400 tabular-nums">{{ row.cache_hit_rate.toFixed(1) }}%</td>
              </tr>
            </tbody>
          </table>
        </div>
      </div>
    </template>
  </div>
</template>

<script setup lang="ts">
import { computed, onMounted, ref, watch } from 'vue'
import DateRangePicker from '@/components/common/DateRangePicker.vue'
import LoadingSpinner from '@/components/common/LoadingSpinner.vue'
import { creditsAPI, type WorkbuddyConsumptionResponse } from '@/api/admin/credits'

const props = defineProps<{ reloadKey: number }>()

const formatDateStr = (d: Date) =>
  `${d.getFullYear()}-${String(d.getMonth() + 1).padStart(2, '0')}-${String(d.getDate()).padStart(2, '0')}`

const today = new Date()
const weekAgo = new Date(today)
weekAgo.setDate(today.getDate() - 6)

const startDate = ref(formatDateStr(weekAgo))
const endDate = ref(formatDateStr(today))
const granularity = ref<'hour' | 'day'>('hour')
const realm = ref('')
const modelFilter = ref('')
const loading = ref(false)
const data = ref<WorkbuddyConsumptionResponse | null>(null)
const dimTab = ref<'account' | 'model'>('account')
const sortKey = ref<'credits' | 'tokens' | 'requests' | 'tpc'>('credits')

const sortedDimRows = computed(() => {
  const list = [...(dimTab.value === 'account' ? data.value?.by_account || [] : data.value?.by_model || [])]
  list.sort((a, b) => {
    if (sortKey.value === 'tokens') return b.total_tokens - a.total_tokens
    if (sortKey.value === 'requests') return b.requests - a.requests
    if (sortKey.value === 'tpc') return b.tokens_per_credit - a.tokens_per_credit
    return b.credits - a.credits
  })
  return list
})

// 双轴 SVG 图计算
const svgW = 860
const svgH = 200
const padX = 24
const padY = 16

const maxTokenSum = computed(() =>
  Math.max(1, ...(data.value?.periods || []).map((p) => p.prompt_tokens + p.completion_tokens))
)
const maxCredits = computed(() =>
  Math.max(0, ...(data.value?.periods || []).map((p) => p.credits))
)

const barStep = computed(() => {
  const n = Math.max(1, data.value?.periods.length || 1)
  return (svgW - padX * 2) / n
})
const barW = computed(() => Math.max(4, Math.min(26, barStep.value * 0.65)))
const barX = (idx: number) => padX + idx * barStep.value + (barStep.value - barW.value) / 2
const tokenBarH = (v: number) => (v / maxTokenSum.value) * (svgH - padY * 2)
const tokenBarY = (v: number) => svgH - padY - tokenBarH(v)
const creditY = (v: number) => {
  if (maxCredits.value <= 0) return svgH - padY
  return svgH - padY - (v / maxCredits.value) * (svgH - padY * 2)
}
const creditPolyline = computed(() =>
  (data.value?.periods || [])
    .map((p, idx) => `${(barX(idx) + barW.value / 2).toFixed(1)},${creditY(p.credits).toFixed(1)}`)
    .join(' ')
)

const formatCredits = (v?: number | null) => {
  const n = v || 0
  if (n === 0) return '0'
  return n >= 100 ? n.toFixed(1) : n.toFixed(2)
}

const formatTokens = (v?: number | null) => {
  const n = v || 0
  if (n >= 1_000_000) return `${(n / 1_000_000).toFixed(2)}M`
  if (n >= 1_000) return `${(n / 1_000).toFixed(1)}K`
  return Math.round(n).toLocaleString()
}

const loadData = async () => {
  loading.value = true
  try {
    data.value = await creditsAPI.getConsumption({
      start_date: startDate.value,
      end_date: endDate.value,
      granularity: granularity.value,
      realm: realm.value || undefined,
      model: modelFilter.value || undefined,
      timezone: Intl.DateTimeFormat().resolvedOptions().timeZone,
    })
  } finally {
    loading.value = false
  }
}

onMounted(() => { void loadData() })
watch(() => props.reloadKey, () => { void loadData() })
</script>
