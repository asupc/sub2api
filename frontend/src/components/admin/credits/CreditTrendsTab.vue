<template>
  <div class="space-y-4">
    <!-- 顶部筛选控制条 -->
    <div class="card p-4">
      <div class="flex flex-wrap items-center justify-between gap-3">
        <div class="flex flex-wrap items-center gap-2">
          <div class="inline-flex rounded-lg border border-slate-200 bg-slate-50 p-0.5 text-xs dark:border-dark-600 dark:bg-dark-700">
            <button
              v-for="r in realmOptions"
              :key="r.key"
              type="button"
              class="rounded-md px-2.5 py-1 font-medium transition-colors"
              :class="realm === r.key
                ? 'bg-white text-slate-900 shadow-xs dark:bg-dark-800 dark:text-white'
                : 'text-slate-500 hover:text-slate-700 dark:text-slate-400'"
              @click="realm = r.key; loadData()"
            >
              {{ r.label }}
              <span v-if="r.count !== undefined" class="ml-1 text-[10px] opacity-70">{{ r.count }}</span>
            </button>
          </div>
          <select
            v-model.number="days"
            class="input py-1.5 text-xs w-32"
            @change="loadData"
          >
            <option :value="1">近 24 小时</option>
            <option :value="7">近 7 天</option>
            <option :value="30">近 30 天</option>
          </select>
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
      <!-- 4 格汇总 KPI -->
      <div class="grid grid-cols-2 gap-3 lg:grid-cols-4">
        <div class="card p-4">
          <div class="text-xs text-slate-400">当前总水位</div>
          <div class="mt-1 text-2xl font-bold font-mono text-slate-900 dark:text-white tabular-nums">
            {{ formatInt(data.total_current) }}
          </div>
        </div>
        <div class="card p-4">
          <div class="text-xs text-slate-400">窗口净变化</div>
          <div
            class="mt-1 text-2xl font-bold font-mono tabular-nums"
            :class="data.total_net > 0 ? 'text-emerald-600 dark:text-emerald-400' : data.total_net < 0 ? 'text-rose-600 dark:text-rose-400' : 'text-slate-700 dark:text-slate-300'"
          >
            {{ formatSigned(data.total_net) }}
          </div>
        </div>
        <div class="card p-4" title="按 30 分钟相邻采样下降量之和估算（下界估计）">
          <div class="text-xs text-slate-400">估算总消耗*</div>
          <div class="mt-1 text-2xl font-bold font-mono text-rose-600 dark:text-rose-400 tabular-nums">
            {{ formatInt(data.total_burn_est) }}
          </div>
        </div>
        <div class="card p-4" title="按 30 分钟相邻采样上升量之和估算（下界估计）">
          <div class="text-xs text-slate-400">估算总到账*</div>
          <div class="mt-1 text-2xl font-bold font-mono text-emerald-600 dark:text-emerald-400 tabular-nums">
            {{ formatInt(data.total_gain_est) }}
          </div>
        </div>
      </div>

      <!-- 积分水位折线图（30 分钟采样） -->
      <div class="card p-5 space-y-3">
        <div class="flex flex-wrap items-center justify-between gap-2">
          <h3 class="text-sm font-semibold text-slate-900 dark:text-white">积分水位曲线（每 30 分钟采样）</h3>
          <div class="flex flex-wrap items-center gap-2 text-xs">
            <button
              v-for="(ser, idx) in data.series"
              :key="ser.account_id"
              type="button"
              class="inline-flex items-center gap-1.5 rounded-full border px-2 py-0.5 text-[11px] transition-opacity"
              :class="hiddenSeries.has(ser.account_id) ? 'opacity-35 border-slate-200 dark:border-dark-600' : 'border-slate-300 dark:border-dark-500'"
              @click="toggleSeries(ser.account_id)"
            >
              <span class="h-2 w-2 rounded-full" :style="{ backgroundColor: colorForIndex(idx) }"></span>
              <span class="max-w-[120px] truncate">{{ ser.account_name }}</span>
            </button>
          </div>
        </div>

        <div v-if="visibleSeries.length === 0 || chartMaxY <= 0" class="py-12 text-center text-xs text-slate-400">
          所选窗口内暂无水位采样点（余额任务每 30 分钟自动采样，也可点击右上角「刷新全部余额」立即落点）
        </div>
        <div v-else class="w-full overflow-x-auto">
          <svg :viewBox="`0 0 ${svgW} ${svgH}`" class="w-full min-w-[600px] h-60">
            <!-- 网格线 -->
            <g v-for="tick in yTicks" :key="tick.y">
              <line
                :x1="padL" :x2="svgW - padR" :y1="tick.y" :y2="tick.y"
                class="stroke-slate-200 dark:stroke-dark-700" stroke-dasharray="3 3" stroke-width="1"
              />
              <text :x="padL - 8" :y="tick.y + 3" text-anchor="end" class="fill-slate-400 text-[10px] font-mono">
                {{ formatInt(tick.val) }}
              </text>
            </g>
            <!-- 折线 -->
            <g v-for="(ser, idx) in visibleSeries" :key="ser.account_id">
              <polyline
                fill="none"
                :stroke="colorForIndex(idx)"
                stroke-width="2"
                stroke-linejoin="round"
                stroke-linecap="round"
                :points="seriesPolyline(ser.points)"
              />
              <circle
                v-for="(pt, pIdx) in ser.points"
                :key="pIdx"
                :cx="scaleX(pt.ts)"
                :cy="scaleY(pt.remain)"
                r="2.5"
                :fill="colorForIndex(idx)"
              >
                <title>{{ ser.account_name }} · {{ formatTS(pt.ts) }} · 余额 {{ formatInt(pt.remain) }}</title>
              </circle>
            </g>
            <!-- X 轴时间刻度 -->
            <text
              v-for="xt in xTicks"
              :key="xt.x"
              :x="xt.x"
              :y="svgH - 6"
              text-anchor="middle"
              class="fill-slate-400 text-[10px] font-mono"
            >
              {{ xt.label }}
            </text>
          </svg>
        </div>
      </div>

      <!-- 每日净变化汇总 -->
      <div class="card p-5 space-y-3">
        <div class="flex flex-wrap items-center justify-between gap-2">
          <h3 class="text-sm font-semibold text-slate-900 dark:text-white">每日净变化</h3>
          <span class="text-xs text-slate-400">绿 = 当日净增，红 = 当日净减；虚线边框 = 该日采样不完整</span>
        </div>
        <div v-if="dailyAggregated.length === 0" class="py-8 text-center text-xs text-slate-400">
          暂无每日变化数据
        </div>
        <div v-else class="grid grid-cols-2 gap-2 sm:grid-cols-4 md:grid-cols-7">
          <div
            v-for="d in dailyAggregated"
            :key="d.date"
            class="rounded-lg border p-2.5 text-xs"
            :class="[
              d.incomplete ? 'border-dashed opacity-75' : 'border-solid',
              d.net > 0
                ? 'border-emerald-200 bg-emerald-50/60 dark:border-emerald-800/60 dark:bg-emerald-950/20'
                : d.net < 0
                  ? 'border-rose-200 bg-rose-50/60 dark:border-rose-800/60 dark:bg-rose-950/20'
                  : 'border-slate-200 bg-slate-50/60 dark:border-dark-700 dark:bg-dark-700/30'
            ]"
          >
            <div class="font-mono text-[11px] text-slate-500 dark:text-slate-400">{{ d.date.slice(5) }}</div>
            <div
              class="mt-1 font-mono text-sm font-bold tabular-nums"
              :class="d.net > 0 ? 'text-emerald-600 dark:text-emerald-400' : d.net < 0 ? 'text-rose-600 dark:text-rose-400' : 'text-slate-600 dark:text-slate-300'"
            >
              {{ formatSigned(d.net) }}
            </div>
            <div class="mt-0.5 text-[10px] text-slate-400 tabular-nums">
              +{{ formatInt(d.gained) }} / -{{ formatInt(d.consumed) }}
            </div>
          </div>
        </div>
      </div>

      <!-- 按账号水位统计表 -->
      <div class="card overflow-hidden">
        <div class="flex items-center justify-between border-b border-slate-100 px-5 py-3.5 dark:border-dark-700">
          <h3 class="text-sm font-semibold text-slate-900 dark:text-white">按账号水位统计</h3>
          <span class="text-xs text-slate-400">净变化 = 窗口末值 − 窗口首值</span>
        </div>
        <div class="overflow-x-auto">
          <table class="w-full text-left text-xs">
            <thead class="bg-slate-50 text-slate-500 dark:bg-dark-700/50 dark:text-slate-400">
              <tr>
                <th class="px-4 py-2.5 font-semibold">账号</th>
                <th class="px-4 py-2.5 font-semibold text-right">当前</th>
                <th class="px-4 py-2.5 font-semibold text-right">最低</th>
                <th class="px-4 py-2.5 font-semibold text-right">最高</th>
                <th class="px-4 py-2.5 font-semibold text-right">净变化</th>
                <th class="px-4 py-2.5 font-semibold text-right">今日</th>
                <th class="px-4 py-2.5 font-semibold text-right">昨日</th>
                <th class="px-4 py-2.5 font-semibold text-right">消耗*</th>
                <th class="px-4 py-2.5 font-semibold text-right">到账*</th>
                <th class="px-4 py-2.5 font-semibold text-right">采样点</th>
              </tr>
            </thead>
            <tbody class="divide-y divide-slate-100 dark:divide-dark-700">
              <tr v-if="data.summary.length === 0">
                <td colspan="10" class="py-8 text-center text-slate-400">暂无采样数据</td>
              </tr>
              <tr
                v-for="row in data.summary"
                :key="row.account_id"
                :class="row.status === 'disabled' ? 'opacity-45 grayscale' : ''"
              >
                <td class="px-4 py-2.5">
                  <span class="font-medium text-slate-800 dark:text-slate-200">{{ row.account_name }}</span>
                  <span class="ml-1.5 rounded bg-slate-100 px-1.5 py-0.5 text-[10px] font-mono uppercase dark:bg-dark-700">
                    {{ row.realm }}
                  </span>
                </td>
                <td class="px-4 py-2.5 text-right font-mono font-semibold tabular-nums">{{ formatInt(row.current) }}</td>
                <td class="px-4 py-2.5 text-right font-mono text-slate-500 tabular-nums">{{ formatInt(row.min) }}</td>
                <td class="px-4 py-2.5 text-right font-mono text-slate-500 tabular-nums">{{ formatInt(row.max) }}</td>
                <td
                  class="px-4 py-2.5 text-right font-mono font-semibold tabular-nums"
                  :class="row.net_change > 0 ? 'text-emerald-600 dark:text-emerald-400' : row.net_change < 0 ? 'text-rose-600 dark:text-rose-400' : 'text-slate-400'"
                >
                  {{ formatSigned(row.net_change) }}
                </td>
                <td class="px-4 py-2.5 text-right font-mono tabular-nums">{{ formatSigned(row.today_net) }}</td>
                <td class="px-4 py-2.5 text-right font-mono tabular-nums">{{ formatSigned(row.yesterday_net) }}</td>
                <td class="px-4 py-2.5 text-right font-mono text-rose-600 dark:text-rose-400 tabular-nums">{{ formatInt(row.consumed_est) }}</td>
                <td class="px-4 py-2.5 text-right font-mono text-emerald-600 dark:text-emerald-400 tabular-nums">{{ formatInt(row.gained_est) }}</td>
                <td class="px-4 py-2.5 text-right font-mono text-slate-400 tabular-nums">{{ row.samples }}</td>
              </tr>
            </tbody>
          </table>
        </div>
      </div>
    </template>
  </div>
</template>

<script setup lang="ts">
import { computed, onMounted, reactive, ref, watch } from 'vue'
import LoadingSpinner from '@/components/common/LoadingSpinner.vue'
import { creditsAPI, type WorkbuddyBalanceHistoryResponse, type WorkbuddyBalancePoint } from '@/api/admin/credits'

const props = defineProps<{ reloadKey: number }>()

const loading = ref(false)
const days = ref(30)
const realm = ref('')
const data = ref<WorkbuddyBalanceHistoryResponse | null>(null)
const hiddenSeries = reactive<Set<number>>(new Set())

const palette = ['#0ea5e9', '#14b8a6', '#8b5cf6', '#f59e0b', '#ec4899', '#10b981', '#6366f1', '#f97316']
const colorForIndex = (i: number) => palette[Math.abs(i) % palette.length]

const realmOptions = computed(() => {
  const counts = data.value?.realm_counts || {}
  const allCount = (counts.cn || 0) + (counts.global || 0)
  return [
    { key: '', label: '全部', count: allCount },
    { key: 'cn', label: '国内 CN', count: counts.cn || 0 },
    { key: 'global', label: '国际 Global', count: counts.global || 0 },
  ]
})

const toggleSeries = (id: number) => {
  if (hiddenSeries.has(id)) hiddenSeries.delete(id)
  else hiddenSeries.add(id)
}

const visibleSeries = computed(() =>
  (data.value?.series || []).filter((s) => !hiddenSeries.has(s.account_id) && s.points.length > 0)
)

// SVG 折线图坐标映射
const svgW = 860
const svgH = 220
const padL = 56
const padR = 16
const padT = 14
const padB = 26

const chartBounds = computed(() => {
  let minTS = Infinity
  let maxTS = -Infinity
  let maxY = 0
  for (const s of visibleSeries.value) {
    for (const p of s.points) {
      if (p.ts < minTS) minTS = p.ts
      if (p.ts > maxTS) maxTS = p.ts
      if (p.remain > maxY) maxY = p.remain
    }
  }
  if (!Number.isFinite(minTS)) {
    return { minTS: 0, maxTS: 1, maxY: 0 }
  }
  if (maxTS === minTS) maxTS = minTS + 1
  return { minTS, maxTS, maxY: Math.max(10, Math.ceil(maxY * 1.1)) }
})

const chartMaxY = computed(() => chartBounds.value.maxY)

const scaleX = (ts: number) => {
  const { minTS, maxTS } = chartBounds.value
  return padL + ((ts - minTS) / (maxTS - minTS)) * (svgW - padL - padR)
}

const scaleY = (v: number) => {
  const { maxY } = chartBounds.value
  return padT + (1 - v / maxY) * (svgH - padT - padB)
}

const seriesPolyline = (pts: WorkbuddyBalancePoint[]) =>
  pts.map((p) => `${scaleX(p.ts).toFixed(1)},${scaleY(p.remain).toFixed(1)}`).join(' ')

const yTicks = computed(() => {
  const max = chartBounds.value.maxY
  return [0, 0.25, 0.5, 0.75, 1].map((ratio) => {
    const val = Math.round(max * ratio)
    return { val, y: scaleY(val) }
  })
})

const xTicks = computed(() => {
  const { minTS, maxTS } = chartBounds.value
  if (minTS === 0) return []
  const count = 5
  return Array.from({ length: count }, (_, idx) => {
    const ts = minTS + ((maxTS - minTS) * idx) / (count - 1)
    const d = new Date(ts * 1000)
    const label = `${String(d.getMonth() + 1).padStart(2, '0')}-${String(d.getDate()).padStart(2, '0')} ${String(d.getHours()).padStart(2, '0')}:${String(d.getMinutes()).padStart(2, '0')}`
    return { x: scaleX(ts), label }
  })
})

const dailyAggregated = computed(() => {
  const map = new Map<string, { date: string; net: number; consumed: number; gained: number; incomplete: boolean }>()
  for (const item of data.value?.daily || []) {
    const prev = map.get(item.date) || { date: item.date, net: 0, consumed: 0, gained: 0, incomplete: false }
    prev.net += item.net_delta
    prev.consumed += item.consumed_est
    prev.gained += item.gained_est
    if (item.incomplete) prev.incomplete = true
    map.set(item.date, prev)
  }
  return Array.from(map.values()).slice(-14)
})

const formatInt = (v?: number | null) => Math.round(v || 0).toLocaleString()
const formatSigned = (v?: number | null) => {
  const n = Math.round(v || 0)
  return n > 0 ? `+${n.toLocaleString()}` : n.toLocaleString()
}
const formatTS = (ts: number) => new Date(ts * 1000).toLocaleString()

const loadData = async () => {
  loading.value = true
  try {
    data.value = await creditsAPI.getBalanceHistory({
      days: days.value,
      realm: realm.value || undefined,
    })
  } finally {
    loading.value = false
  }
}

onMounted(() => { void loadData() })
watch(() => props.reloadKey, () => { void loadData() })
</script>
