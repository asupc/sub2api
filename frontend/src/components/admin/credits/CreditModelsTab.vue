<template>
  <section class="card space-y-4 p-4 sm:p-5">
    <div class="flex flex-wrap items-start justify-between gap-3">
      <div>
        <h2 class="text-base font-semibold text-gray-900 dark:text-gray-100">模型与档位</h2>
        <p class="mt-1 text-sm text-gray-500 dark:text-gray-400">国内版和国际版分别读取模型目录。积分倍率、上下文和输出上限以目录声明为参考。</p>
      </div>
      <button type="button" class="btn btn-secondary btn-sm" :disabled="loading || saving" @click="loadCatalog(true)">
        {{ loading ? '正在获取…' : '重新获取' }}
      </button>
    </div>

    <div v-for="catalog in catalogs" :key="catalog.realm" class="text-xs text-gray-500 dark:text-gray-400">
      {{ realmNames[catalog.realm] }}：{{ sourceLabels[catalog.status] }}（{{ catalog.models.length }} 个模型）
    </div>
    <p v-if="catalogError" role="alert" class="text-sm text-red-600 dark:text-red-400">{{ catalogError }}</p>

    <div class="space-y-2 rounded-lg bg-gray-50 p-3 dark:bg-dark-800">
      <div class="flex flex-wrap items-center gap-2">
        <label for="workbuddy-thinking-mode" class="text-sm font-medium">网关档位策略</label>
        <select id="workbuddy-thinking-mode" v-model="draft.mode" class="input w-auto" :disabled="!saved || saving">
          <option v-for="(label, mode) in modeLabels" :key="mode" :value="mode">{{ label }}</option>
        </select>
        <button type="button" class="btn btn-primary btn-sm" :disabled="!dirty || saving" @click="savePolicy">
          {{ saving ? '正在保存…' : '保存设置' }}
        </button>
        <button v-if="dirty" type="button" class="btn btn-secondary btn-sm" :disabled="saving" @click="restorePolicy">撤销改动</button>
      </div>
      <p class="text-xs text-gray-500 dark:text-gray-400">
        {{ modeHints[draft.mode] }} 未单独设置的模型沿用现有行为；档位按账号所在域和实际发往上游的模型 ID 匹配。
      </p>
      <p v-if="policyError" role="alert" class="text-sm text-red-600 dark:text-red-400">
        {{ policyError }}
        <button v-if="!saved" type="button" class="underline" @click="loadPolicy">重试</button>
      </p>
      <div v-for="key in unlistedOverrides" :key="key" class="flex flex-wrap items-center gap-2 text-xs text-gray-500 dark:text-gray-400">
        <span>{{ key }}（当前目录未列出）</span>
        <button type="button" class="underline" :disabled="saving" @click="setEffort(key, '')">移除档位</button>
      </div>
    </div>

    <div v-if="catalogs.length" class="flex flex-wrap items-center gap-2">
      <input v-model="query" type="search" class="input w-full sm:w-64" placeholder="搜索模型 ID / 名称 / 厂商" aria-label="搜索模型" />
      <select v-model="realm" class="input w-auto" aria-label="按域筛选">
        <option value="">全部域</option>
        <option v-for="(label, key) in realmNames" :key="key" :value="key">{{ label }}</option>
      </select>
      <select v-model="capability" class="input w-auto" aria-label="按能力筛选">
        <option v-for="(label, key) in capabilityLabels" :key="key" :value="key">{{ label }}</option>
      </select>
      <select v-model="effort" class="input w-auto" aria-label="按档位筛选">
        <option value="">全部档位</option>
        <option v-for="value in effortFilters" :key="value" :value="value">{{ effortLabel(value) }}</option>
      </select>
      <select v-model="sort" class="input w-auto" aria-label="排序方式">
        <option value="default">目录顺序</option>
        <option value="id">模型 ID A → Z</option>
        <option value="context">上下文从大到小</option>
        <option value="output">最大输出从大到小</option>
      </select>
      <button type="button" class="btn btn-secondary btn-sm" @click="resetFilters">重置筛选</button>
      <span class="text-xs text-gray-500 dark:text-gray-400">{{ visibleModels.length }} / {{ models.length }} 个模型</span>
    </div>

    <div v-if="visibleModels.length" class="overflow-x-auto">
      <table class="w-full text-left text-sm">
        <thead class="border-b border-gray-200 text-xs text-gray-500 dark:border-dark-700 dark:text-gray-400">
          <tr>
            <th scope="col" class="px-3 py-2">模型</th>
            <th scope="col" class="whitespace-nowrap px-3 py-2">积分倍率</th>
            <th scope="col" class="whitespace-nowrap px-3 py-2">网关档位</th>
            <th scope="col" class="whitespace-nowrap px-3 py-2">目录默认档</th>
            <th scope="col" class="whitespace-nowrap px-3 py-2">支持的思考档位</th>
            <th scope="col" class="whitespace-nowrap px-3 py-2">上下文长度</th>
            <th scope="col" class="whitespace-nowrap px-3 py-2">最大输出</th>
          </tr>
        </thead>
        <tbody class="divide-y divide-gray-100 dark:divide-dark-700">
          <tr v-for="model in visibleModels" :key="model.key">
            <th scope="row" class="min-w-52 px-3 py-2 font-normal" :title="model.description">
              <div class="font-medium">{{ model.display || model.id }}</div>
              <div class="break-all text-xs text-gray-500 dark:text-gray-400">{{ model.id }} · {{ realmNames[model.realm] }}</div>
              <div v-if="badges(model).length" class="mt-1 text-xs text-gray-500 dark:text-gray-400">{{ badges(model).join(' · ') }}</div>
            </th>
            <td class="whitespace-nowrap px-3 py-2">{{ model.credits || '—' }}</td>
            <td class="px-3 py-2">
              <select
                class="input min-w-32"
                :aria-label="`${realmNames[model.realm]} ${model.id} 网关档位`"
                :value="draft.model_defaults[model.key] || ''"
                :disabled="!saved || saving || (!model.options.length && !draft.model_defaults[model.key])"
                @change="setEffort(model.key, ($event.target as HTMLSelectElement).value)"
              >
                <option value="">沿用现有行为</option>
                <option v-if="draft.model_defaults[model.key] && !model.options.includes(draft.model_defaults[model.key])" :value="draft.model_defaults[model.key]" disabled>
                  {{ effortLabel(draft.model_defaults[model.key]) }}（目录未确认）
                </option>
                <option v-for="value in model.options" :key="value" :value="value">{{ effortLabel(value) }}</option>
              </select>
            </td>
            <td class="whitespace-nowrap px-3 py-2">{{ model.default_effort ? effortLabel(model.default_effort) : '—' }}</td>
            <td class="min-w-36 px-3 py-2">{{ model.options.map(effortLabel).join(' / ') || '—' }}</td>
            <td class="whitespace-nowrap px-3 py-2">{{ formatTokens(model.max_input_tokens) }}</td>
            <td class="whitespace-nowrap px-3 py-2">{{ formatTokens(model.max_output_tokens) }}</td>
          </tr>
        </tbody>
      </table>
    </div>
    <p v-else-if="!loading && !catalogError" class="py-4 text-center text-sm text-gray-500 dark:text-gray-400">没有符合条件的模型。</p>
  </section>
</template>

<script setup lang="ts">
import { computed, onMounted, ref } from 'vue'
import { getModelCatalog, getThinkingPolicy, saveThinkingPolicy } from '@/api/admin/credits'
import type { WorkbuddyCatalogModel, WorkbuddyModelCatalog, WorkbuddyThinkingPolicy } from '@/api/admin/credits'
import { useAppStore } from '@/stores/app'

const appStore = useAppStore()
const realmNames = { cn: '国内版 CN', global: '国际版 Global' }
const sourceLabels = { live: '上游目录', no_account: '无可用账号，显示静态参考', unavailable: '上游目录不可用，显示静态参考' }
const modeLabels = { disabled: '关闭策略', client: '客户端优先', level: '网关优先（仅档位）', all: '网关优先（含开关）' }
const modeHints = {
  disabled: '已保存的档位不会应用到请求。',
  client: '仅在客户端未传档位、也未关闭思考时补档。',
  level: '可覆盖客户端档位，但尊重显式关闭；网关设为关闭时，不覆盖客户端已传的档位。',
  all: '可覆盖客户端档位，也可重新开启或关闭思考。',
}
const capabilityLabels = { '': '全部能力', reasoning: '支持思考', vision: '支持视觉', tools: '支持工具调用', default: '上游默认模型' }
const effortFilters = ['off', 'minimal', 'low', 'medium', 'high', 'xhigh', 'max']
const effortLabel = (value: string) => value === 'off' ? '关闭思考' : value
const formatTokens = (value?: number) => value && value > 0 ? value.toLocaleString() : '—'
const badges = (model: WorkbuddyCatalogModel) => [
  model.vendor, model.is_default && '默认模型', (model.supports_reasoning || model.efforts?.length) && '思考',
  model.supports_vision && '视觉', model.supports_tools && '工具调用',
].filter(Boolean)

const catalogs = ref<WorkbuddyModelCatalog[]>([])
const loading = ref(false)
const saving = ref(false)
const catalogError = ref('')
const policyError = ref('')
const saved = ref<WorkbuddyThinkingPolicy>()
const draft = ref<WorkbuddyThinkingPolicy>({ mode: 'disabled', model_defaults: {} })
const query = ref('')
const realm = ref('')
const capability = ref<keyof typeof capabilityLabels>('')
const effort = ref('')
const sort = ref('default')

const models = computed(() => catalogs.value.flatMap(catalog => catalog.models.map(model => {
  const supported = new Set(model.efforts?.map(value => value.trim().toLowerCase()))
  const options = effortFilters.filter(value => value === 'off' ? model.can_disable_thinking : supported.has(value))
  return { ...model, realm: catalog.realm, key: `${catalog.realm}:${model.id}`, options }
})))
const visibleModels = computed(() => {
  const search = query.value.trim().toLowerCase()
  const result = models.value.filter(model => {
    if (realm.value && model.realm !== realm.value) return false
    if (search && ![model.id, model.display, model.vendor, model.description].some(value => value?.toLowerCase().includes(search))) return false
    if (effort.value && !model.options.includes(effort.value)) return false
    return (capability.value !== 'reasoning' || model.supports_reasoning || !!model.efforts?.length)
      && (capability.value !== 'vision' || model.supports_vision)
      && (capability.value !== 'tools' || model.supports_tools)
      && (capability.value !== 'default' || model.is_default)
  })
  if (sort.value === 'id') return result.sort((a, b) => a.id.localeCompare(b.id))
  if (sort.value === 'context') return result.sort((a, b) => (b.max_input_tokens || 0) - (a.max_input_tokens || 0))
  if (sort.value === 'output') return result.sort((a, b) => (b.max_output_tokens || 0) - (a.max_output_tokens || 0))
  return result
})
const unlistedOverrides = computed(() => {
  if (!catalogs.value.length) return []
  const keys = new Set(models.value.map(model => model.key))
  return Object.keys(draft.value.model_defaults).filter(key => !keys.has(key))
})
const dirty = computed(() => {
  if (!saved.value) return false
  const before = saved.value.model_defaults
  const after = draft.value.model_defaults
  return saved.value.mode !== draft.value.mode || Object.keys(before).length !== Object.keys(after).length
    || Object.entries(after).some(([key, value]) => before[key] !== value)
})

function resetFilters() {
  query.value = realm.value = effort.value = ''
  capability.value = ''
  sort.value = 'default'
}

function setEffort(key: string, value: string) {
  if (value) draft.value.model_defaults[key] = value
  else delete draft.value.model_defaults[key]
}

function restorePolicy() {
  if (saved.value) draft.value = { mode: saved.value.mode, model_defaults: { ...saved.value.model_defaults } }
}

async function loadCatalog(refresh = false) {
  if (loading.value) return
  loading.value = true
  catalogError.value = ''
  try {
    catalogs.value = await getModelCatalog(refresh)
  } catch {
    catalogError.value = '获取模型目录失败，请重试。'
  } finally {
    loading.value = false
  }
}

async function loadPolicy() {
  policyError.value = ''
  try {
    saved.value = await getThinkingPolicy()
    restorePolicy()
  } catch {
    policyError.value = '读取网关档位设置失败。'
  }
}

async function savePolicy() {
  if (!dirty.value || saving.value) return
  saving.value = true
  policyError.value = ''
  const policy = { mode: draft.value.mode, model_defaults: { ...draft.value.model_defaults } }
  try {
    await saveThinkingPolicy(policy)
    saved.value = policy
    appStore.showSuccess('WorkBuddy 网关档位已保存')
  } catch {
    policyError.value = '保存网关档位失败；如目录已变更，请重新获取后检查所选档位。'
  } finally {
    saving.value = false
  }
}

onMounted(() => {
  void loadCatalog()
  void loadPolicy()
})
</script>
