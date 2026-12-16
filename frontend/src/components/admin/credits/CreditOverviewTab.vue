<template>
  <div class="space-y-4">
    <!-- 顶部 Hero：全池可用积分 + 账号状态 + 分域对照 -->
    <div v-if="overviewLoading" class="card flex items-center justify-center py-12">
      <LoadingSpinner />
    </div>
    <template v-else-if="overview">
      <div class="grid grid-cols-1 gap-4 lg:grid-cols-12">
        <!-- 全池积分主卡 -->
        <div class="card p-5 lg:col-span-5 bg-gradient-to-br from-white via-white to-teal-50/40 dark:from-dark-800 dark:via-dark-800 dark:to-teal-950/20">
          <div class="flex items-center justify-between">
            <span class="text-xs font-semibold text-slate-500 dark:text-slate-400">WorkBuddy 当前可用总积分</span>
            <span
              v-if="overview.total_expiring > 0"
              class="inline-flex items-center rounded-full bg-amber-50 px-2 py-0.5 text-[11px] font-semibold text-amber-700 dark:bg-amber-900/30 dark:text-amber-300"
            >
              48h 内到期 {{ formatInt(overview.total_expiring) }}
            </span>
            <span v-else class="text-[11px] text-slate-400">暂无临期积分</span>
          </div>
          <div class="mt-2 flex items-baseline gap-2">
            <span class="text-3xl font-bold tracking-tight text-slate-900 dark:text-white tabular-nums">
              {{ formatInt(overview.total_remain) }}
            </span>
            <span class="text-xs text-slate-400 tabular-nums">/ {{ formatInt(overview.total_capacity) }} 总额</span>
          </div>
          <div class="mt-4 grid grid-cols-4 gap-2 text-xs">
            <div class="rounded-lg bg-slate-50 px-2.5 py-1.5 dark:bg-dark-700/60">
              <div class="text-[10px] text-slate-400">全部</div>
              <div class="font-bold text-slate-800 dark:text-white tabular-nums">{{ overview.total_accounts }}</div>
            </div>
            <div class="rounded-lg bg-emerald-50/80 px-2.5 py-1.5 dark:bg-emerald-950/30">
              <div class="text-[10px] text-emerald-600 dark:text-emerald-400">可用</div>
              <div class="font-bold text-emerald-700 dark:text-emerald-300 tabular-nums">{{ overview.active_accounts }}</div>
            </div>
            <div class="rounded-lg bg-amber-50/80 px-2.5 py-1.5 dark:bg-amber-950/30">
              <div class="text-[10px] text-amber-600 dark:text-amber-400">暂停</div>
              <div class="font-bold text-amber-700 dark:text-amber-300 tabular-nums">{{ overview.paused_accounts }}</div>
            </div>
            <div class="rounded-lg bg-rose-50/80 px-2.5 py-1.5 dark:bg-rose-950/30">
              <div class="text-[10px] text-rose-600 dark:text-rose-400">禁用</div>
              <div class="font-bold text-rose-700 dark:text-rose-300 tabular-nums">{{ overview.disabled_accounts }}</div>
            </div>
          </div>
        </div>

        <!-- 分域对照卡：CN vs Global -->
        <div class="grid grid-cols-1 gap-4 sm:grid-cols-2 lg:col-span-7">
          <div
            v-for="r in overview.realms"
            :key="r.realm"
            class="card p-5 flex flex-col justify-between"
          >
            <div class="flex items-center justify-between">
              <span
                class="inline-flex items-center rounded-md px-2 py-0.5 text-xs font-semibold"
                :class="r.realm === 'cn'
                  ? 'bg-sky-50 text-sky-700 dark:bg-sky-900/30 dark:text-sky-300'
                  : 'bg-violet-50 text-violet-700 dark:bg-violet-900/30 dark:text-violet-300'"
              >
                {{ r.realm === 'cn' ? '国内版 CN' : '国际版 Global' }}
              </span>
              <span class="text-xs text-slate-400 tabular-nums">{{ r.active_count }} / {{ r.account_count }} 可用</span>
            </div>
            <div class="mt-3">
              <div class="text-2xl font-bold text-slate-900 dark:text-white tabular-nums">
                {{ formatInt(r.remain) }}
              </div>
              <div class="mt-1 flex items-center justify-between text-xs text-slate-400 tabular-nums">
                <span>总额 {{ formatInt(r.total) }}</span>
                <span :class="r.expiring > 0 ? 'text-amber-600 dark:text-amber-400 font-medium' : ''">
                  临期 {{ formatInt(r.expiring) }}
                </span>
              </div>
            </div>
          </div>
        </div>
      </div>

      <!-- 积分到期提醒（可折叠） -->
      <details class="card overflow-hidden" :open="overview.expiry_reminders.length > 0">
        <summary class="flex cursor-pointer list-none items-center justify-between px-5 py-3.5 hover:bg-slate-50/70 dark:hover:bg-dark-700/40">
          <div class="flex flex-wrap items-center gap-2">
            <h3 class="text-sm font-semibold text-slate-900 dark:text-white">积分到期提醒</h3>
            <span class="text-xs text-slate-400">
              日均需耗 = 该日到期积分 ÷ 距到期天数 · 禁用号垫底不计入合计
            </span>
          </div>
          <span class="text-xs font-medium text-slate-500 dark:text-slate-400 tabular-nums">
            {{ overview.expiry_reminders.length }} 个账号有临期积分
          </span>
        </summary>
        <div class="border-t border-slate-100 dark:border-dark-700">
          <div v-if="overview.expiry_reminders.length === 0" class="py-8 text-center text-xs text-slate-400">
            当前暂无 48h 内到期的积分批次
          </div>
          <div v-else class="overflow-x-auto">
            <table class="w-full text-left text-xs">
              <thead class="bg-slate-50 text-slate-500 dark:bg-dark-700/50 dark:text-slate-400">
                <tr>
                  <th class="px-4 py-2.5 font-semibold">账号</th>
                  <th class="px-4 py-2.5 font-semibold">域 / 状态</th>
                  <th class="px-4 py-2.5 font-semibold">最近到期日</th>
                  <th class="px-4 py-2.5 font-semibold text-right">距到期</th>
                  <th class="px-4 py-2.5 font-semibold text-right">该日到期</th>
                  <th class="px-4 py-2.5 font-semibold text-right">日均需耗</th>
                  <th class="px-4 py-2.5 font-semibold text-right">当前余额</th>
                </tr>
              </thead>
              <tbody class="divide-y divide-slate-100 dark:divide-dark-700">
                <tr
                  v-for="item in overview.expiry_reminders"
                  :key="item.account_id"
                  :class="item.status === 'disabled' ? 'opacity-50' : ''"
                >
                  <td class="px-4 py-2.5 font-medium text-slate-800 dark:text-slate-200">{{ item.account_name }}</td>
                  <td class="px-4 py-2.5">
                    <span class="mr-1.5 rounded bg-slate-100 px-1.5 py-0.5 text-[10px] font-mono uppercase dark:bg-dark-700">
                      {{ item.realm }}
                    </span>
                    <span
                      class="rounded px-1.5 py-0.5 text-[10px] font-medium"
                      :class="item.status === 'active'
                        ? 'bg-emerald-50 text-emerald-700 dark:bg-emerald-900/30 dark:text-emerald-300'
                        : item.status === 'paused'
                          ? 'bg-amber-50 text-amber-700 dark:bg-amber-900/30 dark:text-amber-300'
                          : 'bg-slate-100 text-slate-500 dark:bg-dark-700 dark:text-slate-400'"
                    >
                      {{ item.status === 'active' ? '可用' : item.status === 'paused' ? '暂停' : '禁用' }}
                    </span>
                  </td>
                  <td class="px-4 py-2.5 font-mono text-slate-700 dark:text-slate-300">{{ item.expiry_date }}</td>
                  <td class="px-4 py-2.5 text-right tabular-nums">
                    <span :class="item.days_left <= 2 ? 'font-bold text-rose-600 dark:text-rose-400' : 'text-amber-600 dark:text-amber-400'">
                      {{ item.days_left }} 天
                    </span>
                  </td>
                  <td class="px-4 py-2.5 text-right font-mono font-semibold text-slate-800 dark:text-white tabular-nums">
                    {{ formatInt(item.expiring) }}
                  </td>
                  <td class="px-4 py-2.5 text-right font-mono text-amber-600 dark:text-amber-400 tabular-nums">
                    {{ item.daily_burn_needed.toFixed(1) }} / 天
                  </td>
                  <td class="px-4 py-2.5 text-right font-mono text-slate-600 dark:text-slate-300 tabular-nums">
                    {{ formatInt(item.remain) }}
                  </td>
                </tr>
              </tbody>
            </table>
          </div>
          <!-- 跨账号按到期日合计 -->
          <details v-if="overview.expiry_by_date.length > 0" class="border-t border-slate-100 dark:border-dark-700">
            <summary class="cursor-pointer px-4 py-2.5 text-xs font-medium text-slate-600 hover:bg-slate-50 dark:text-slate-300 dark:hover:bg-dark-700/40">
              跨账号合计 · 按到期日（共 {{ overview.expiry_by_date.length }} 个到期日）
            </summary>
            <div class="overflow-x-auto">
              <table class="w-full text-left text-xs">
                <thead class="bg-slate-50 text-slate-500 dark:bg-dark-700/50 dark:text-slate-400">
                  <tr>
                    <th class="px-4 py-2 font-semibold">到期日</th>
                    <th class="px-4 py-2 font-semibold text-right">距到期</th>
                    <th class="px-4 py-2 font-semibold text-right">该日到期合计</th>
                    <th class="px-4 py-2 font-semibold text-right">涉及账号数</th>
                  </tr>
                </thead>
                <tbody class="divide-y divide-slate-100 dark:divide-dark-700">
                  <tr v-for="d in overview.expiry_by_date" :key="d.expiry_date">
                    <td class="px-4 py-2 font-mono">{{ d.expiry_date }}</td>
                    <td class="px-4 py-2 text-right tabular-nums">{{ d.days_left }} 天</td>
                    <td class="px-4 py-2 text-right font-mono font-semibold tabular-nums">{{ formatInt(d.expiring) }}</td>
                    <td class="px-4 py-2 text-right tabular-nums">{{ d.account_count }}</td>
                  </tr>
                </tbody>
              </table>
            </div>
          </details>
        </div>
      </details>
    </template>

    <!-- 逐包积分构成与到期分布 -->
    <div class="card p-5 space-y-4">
      <div class="flex flex-wrap items-center justify-between gap-3">
        <div>
          <h3 class="text-sm font-semibold text-slate-900 dark:text-white">逐包积分构成与到期分布</h3>
          <p class="text-xs text-slate-400">实时查询上游积分包明细（60 秒缓存，并发限流 3，单号失败不影响全局）</p>
        </div>
        <div class="flex items-center gap-2">
          <div class="inline-flex rounded-lg border border-slate-200 bg-slate-50 p-0.5 text-xs dark:border-dark-600 dark:bg-dark-700">
            <button
              v-for="r in realmTabs"
              :key="r.key"
              type="button"
              class="rounded-md px-2.5 py-1 font-medium transition-colors"
              :class="pkgRealm === r.key
                ? 'bg-white text-slate-900 shadow-xs dark:bg-dark-800 dark:text-white'
                : 'text-slate-500 hover:text-slate-700 dark:text-slate-400'"
              @click="pkgRealm = r.key; loadPackages(false)"
            >
              {{ r.label }}
            </button>
          </div>
          <button type="button" class="btn btn-secondary btn-sm" :disabled="pkgLoading" @click="loadPackages(true)">
            {{ pkgLoading ? '查询中…' : '强制刷新' }}
          </button>
        </div>
      </div>

      <div v-if="pkgLoading" class="flex items-center justify-center py-10">
        <LoadingSpinner />
      </div>
      <template v-else-if="packagesData">
        <!-- 到期分布横向堆叠条形图 -->
        <div v-if="packagesData.expiry_days.length > 0" class="rounded-xl border border-slate-200/80 bg-slate-50/50 p-4 dark:border-dark-700 dark:bg-dark-900/30 space-y-2.5">
          <div class="flex items-center justify-between text-xs">
            <span class="font-semibold text-slate-700 dark:text-slate-200">积分到期分布（按批次到期日）</span>
            <span class="text-slate-400">展示最近 {{ Math.min(packagesData.expiry_days.length, 14) }} 个到期日</span>
          </div>
          <div class="space-y-1.5">
            <div
              v-for="day in packagesData.expiry_days.slice(0, 14)"
              :key="day.date"
              class="flex items-center gap-3 text-xs"
            >
              <span class="w-24 shrink-0 font-mono text-slate-600 dark:text-slate-300">{{ day.date }}</span>
              <div class="flex h-4 flex-1 overflow-hidden rounded bg-slate-200/70 dark:bg-dark-700">
                <div
                  v-for="(sl, idx) in day.slices"
                  :key="sl.account_id"
                  class="h-full transition-all"
                  :style="{
                    width: `${Math.max(1, (sl.remain / maxExpiryDayTotal) * 100)}%`,
                    backgroundColor: colorForIndex(sl.account_id + idx)
                  }"
                  :title="`${sl.account_name}: ${formatInt(sl.remain)}`"
                />
              </div>
              <span class="w-16 shrink-0 text-right font-mono font-semibold text-slate-700 dark:text-slate-200 tabular-nums">
                {{ formatInt(day.total) }}
              </span>
            </div>
          </div>
        </div>

        <!-- 账号积分构成对比网格 -->
        <div v-if="packagesData.accounts.length === 0" class="py-8 text-center text-xs text-slate-400">
          暂无 WorkBuddy 账号数据
        </div>
        <div v-else class="grid grid-cols-1 gap-3 md:grid-cols-2 xl:grid-cols-3">
          <div
            v-for="acct in packagesData.accounts"
            :key="acct.account_id"
            class="rounded-xl border border-slate-200/80 p-4 dark:border-dark-700 space-y-2.5"
            :class="acct.status === 'disabled' ? 'opacity-60' : ''"
          >
            <div class="flex items-center justify-between gap-2">
              <div class="min-w-0 flex items-center gap-1.5">
                <span class="truncate text-sm font-semibold text-slate-800 dark:text-white" :title="acct.account_name">
                  {{ acct.account_name }}
                </span>
                <span class="rounded bg-slate-100 px-1.5 py-0.5 text-[10px] font-mono uppercase dark:bg-dark-700">
                  {{ acct.realm }}
                </span>
              </div>
              <span v-if="acct.unlimited" class="rounded bg-emerald-50 px-1.5 py-0.5 text-[10px] font-semibold text-emerald-700 dark:bg-emerald-900/30 dark:text-emerald-300">
                企业不限量
              </span>
              <span v-else-if="acct.enterprise" class="rounded bg-indigo-50 px-1.5 py-0.5 text-[10px] font-semibold text-indigo-700 dark:bg-indigo-900/30 dark:text-indigo-300">
                企业版
              </span>
            </div>

            <div v-if="acct.error" class="rounded-lg bg-rose-50 px-2.5 py-1.5 text-xs text-rose-600 dark:bg-rose-950/30 dark:text-rose-300">
              查询失败：{{ acct.error }}
            </div>
            <template v-else>
              <div class="flex items-baseline justify-between">
                <span class="text-xl font-bold font-mono text-slate-900 dark:text-white tabular-nums">
                  {{ acct.unlimited ? '∞' : formatInt(acct.remain) }}
                </span>
                <span class="text-xs text-slate-400 tabular-nums">
                  {{ acct.unlimited ? '不限量' : `总额 ${formatInt(acct.size)} · ${acct.packages.length} 个包` }}
                </span>
              </div>
              <!-- 构成比例条 mixbar -->
              <div v-if="acct.packages.length > 0 && acct.remain > 0" class="flex h-2 overflow-hidden rounded-full bg-slate-100 dark:bg-dark-700">
                <div
                  v-for="(pk, idx) in acct.packages.filter(p => p.remain > 0)"
                  :key="idx"
                  class="h-full"
                  :style="{
                    width: `${(pk.remain / acct.remain) * 100}%`,
                    backgroundColor: colorForIndex(idx)
                  }"
                  :title="`${pk.name || '未命名包'}: 剩余 ${formatInt(pk.remain)} / ${formatInt(pk.size)}`"
                />
              </div>

              <!-- 展开逐包明细 -->
              <details v-if="acct.packages.length > 0" class="pt-1">
                <summary class="cursor-pointer text-xs font-medium text-primary-600 hover:underline dark:text-primary-400">
                  查看逐包明细（{{ acct.packages.length }}）
                </summary>
                <div class="mt-2 max-h-56 overflow-y-auto rounded-lg border border-slate-100 dark:border-dark-700">
                  <table class="w-full text-left text-[11px]">
                    <thead class="bg-slate-50 text-slate-500 dark:bg-dark-700/60 dark:text-slate-400">
                      <tr>
                        <th class="px-2.5 py-1.5">包名称</th>
                        <th class="px-2.5 py-1.5 text-right">剩余/总额</th>
                        <th class="px-2.5 py-1.5 text-right">到期时间</th>
                      </tr>
                    </thead>
                    <tbody class="divide-y divide-slate-100 dark:divide-dark-700">
                      <tr v-for="(pk, idx) in acct.packages" :key="idx">
                        <td class="px-2.5 py-1.5">
                          <div class="font-medium text-slate-700 dark:text-slate-200">{{ pk.name || '-' }}</div>
                          <div v-if="pk.package_code" class="text-[10px] font-mono text-slate-400">{{ pk.package_code }}</div>
                        </td>
                        <td class="px-2.5 py-1.5 text-right font-mono tabular-nums">
                          <span class="font-semibold text-slate-800 dark:text-white">{{ formatInt(pk.remain) }}</span>
                          <span class="text-slate-400">/{{ formatInt(pk.size) }}</span>
                        </td>
                        <td class="px-2.5 py-1.5 text-right font-mono text-slate-500 dark:text-slate-400">
                          {{ formatShortDate(pk.end_time) }}
                        </td>
                      </tr>
                    </tbody>
                  </table>
                </div>
              </details>
            </template>
          </div>
        </div>
      </template>
    </div>
  </div>
</template>

<script setup lang="ts">
import { computed, onMounted, ref, watch } from 'vue'
import LoadingSpinner from '@/components/common/LoadingSpinner.vue'
import {
  creditsAPI,
  type WorkbuddyCreditOverviewResponse,
  type WorkbuddyCreditPackagesResponse,
} from '@/api/admin/credits'

const props = defineProps<{ reloadKey: number }>()

const overviewLoading = ref(false)
const overview = ref<WorkbuddyCreditOverviewResponse | null>(null)

const pkgLoading = ref(false)
const pkgRealm = ref('')
const packagesData = ref<WorkbuddyCreditPackagesResponse | null>(null)

const realmTabs = [
  { key: '', label: '全部' },
  { key: 'cn', label: '国内 CN' },
  { key: 'global', label: '国际 Global' },
]

const palette = ['#0ea5e9', '#14b8a6', '#8b5cf6', '#f59e0b', '#ec4899', '#10b981', '#6366f1', '#f97316']
const colorForIndex = (i: number) => palette[Math.abs(i) % palette.length]

const maxExpiryDayTotal = computed(() => {
  const days = packagesData.value?.expiry_days || []
  return Math.max(1, ...days.map((d) => d.total))
})

const formatInt = (v?: number | null) => Math.round(v || 0).toLocaleString()

const formatShortDate = (raw?: string) => {
  if (!raw) return '-'
  return raw.slice(0, 10)
}

const loadOverview = async () => {
  overviewLoading.value = true
  try {
    overview.value = await creditsAPI.getOverview()
  } finally {
    overviewLoading.value = false
  }
}

const loadPackages = async (forceRefresh: boolean) => {
  pkgLoading.value = true
  try {
    packagesData.value = await creditsAPI.getPackages({
      realm: pkgRealm.value || undefined,
      refresh: forceRefresh || undefined,
    })
  } finally {
    pkgLoading.value = false
  }
}

onMounted(() => {
  void loadOverview()
  void loadPackages(false)
})

watch(
  () => props.reloadKey,
  () => {
    void loadOverview()
    void loadPackages(true)
  }
)
</script>
