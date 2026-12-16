/**
 * WorkBuddy 积分中心管理端 API 模块
 */

import { apiClient } from '../client'

export interface WorkbuddyRealmSummary {
  realm: string
  account_count: number
  active_count: number
  remain: number
  total: number
  expiring: number
}

export interface WorkbuddyExpiryReminderItem {
  account_id: number
  account_name: string
  realm: string
  status: 'active' | 'paused' | 'disabled'
  schedulable: boolean
  remain: number
  expiring: number
  expiring_at: string
  expiry_date: string
  days_left: number
  daily_burn_needed: number
  updated_at: string
}

export interface WorkbuddyExpiryDateTotal {
  expiry_date: string
  days_left: number
  expiring: number
  account_count: number
}

export interface WorkbuddyCreditOverviewResponse {
  total_accounts: number
  active_accounts: number
  paused_accounts: number
  disabled_accounts: number
  total_remain: number
  total_capacity: number
  total_expiring: number
  realms: WorkbuddyRealmSummary[]
  expiry_reminders: WorkbuddyExpiryReminderItem[]
  expiry_by_date: WorkbuddyExpiryDateTotal[]
  updated_at: string
}

export interface WorkbuddyCreditPackage {
  name: string
  remain: number
  used: number
  size: number
  end_time?: string
  expires_at?: number
  created_at?: string
  package_code?: string
  sub_product_code?: string
  sub_product_name?: string
  cycle?: boolean
}

export interface WorkbuddyAccountPackagesRow {
  account_id: number
  account_name: string
  realm: string
  status: string
  enterprise?: boolean
  unlimited?: boolean
  remain: number
  size: number
  packages: WorkbuddyCreditPackage[]
  error?: string
}

export interface WorkbuddyPackageExpirySlice {
  account_id: number
  account_name: string
  remain: number
}

export interface WorkbuddyPackageExpiryDay {
  date: string
  total: number
  slices: WorkbuddyPackageExpirySlice[]
}

export interface WorkbuddyCreditPackagesResponse {
  accounts: WorkbuddyAccountPackagesRow[]
  expiry_days: WorkbuddyPackageExpiryDay[]
  cached_at: string
}

export interface WorkbuddyBalancePoint {
  ts: number
  remain: number
}

export interface WorkbuddyBalanceSeries {
  account_id: number
  account_name: string
  realm: string
  status: string
  points: WorkbuddyBalancePoint[]
}

export interface WorkbuddyBalanceDailyItem {
  date: string
  account_id: number
  account_name: string
  realm: string
  net_delta: number
  consumed_est: number
  gained_est: number
  samples: number
  incomplete: boolean
}

export interface WorkbuddyBalanceAccountSummary {
  account_id: number
  account_name: string
  realm: string
  status: string
  current: number
  min: number
  max: number
  net_change: number
  today_net: number
  yesterday_net: number
  consumed_est: number
  gained_est: number
  samples: number
}

export interface WorkbuddyBalanceHistoryResponse {
  days: number
  realm: string
  total_current: number
  total_net: number
  total_burn_est: number
  total_gain_est: number
  realm_counts: Record<string, number>
  series: WorkbuddyBalanceSeries[]
  daily: WorkbuddyBalanceDailyItem[]
  summary: WorkbuddyBalanceAccountSummary[]
  generated_at: string
}

export interface WorkbuddyConsumptionKPI {
  total_requests: number
  total_tokens: number
  prompt_tokens: number
  completion_tokens: number
  cache_read_tokens: number
  cache_hit_rate: number
  total_credits: number
  credit_samples: number
  avg_credits_per_req: number
  tokens_per_credit: number
}

export interface WorkbuddyConsumptionPeriodRow {
  period: string
  requests: number
  prompt_tokens: number
  completion_tokens: number
  cache_read_tokens: number
  total_tokens: number
  credits: number
  credit_samples: number
  tokens_per_credit: number
  cache_hit_rate: number
}

export interface WorkbuddyConsumptionDimRow {
  key: string
  label: string
  realm?: string
  requests: number
  prompt_tokens: number
  completion_tokens: number
  cache_read_tokens: number
  total_tokens: number
  credits: number
  credit_samples: number
  avg_credits_per_req: number
  tokens_per_credit: number
  cache_hit_rate: number
}

export interface WorkbuddyConsumptionResponse {
  granularity: 'hour' | 'day'
  kpi: WorkbuddyConsumptionKPI
  periods: WorkbuddyConsumptionPeriodRow[]
  by_account: WorkbuddyConsumptionDimRow[]
  by_model: WorkbuddyConsumptionDimRow[]
}

export interface WorkbuddyCreditLedgerRow {
  id: number
  account_id: number
  account_name: string
  realm: string
  before_credits: number
  after_credits: number
  delta: number
  source: string
  note: string
  // 该观测窗口内按请求上报累计的实测积分消耗
  measured_credits: number
  created_at: string
}

export interface WorkbuddyLedgerSummary {
  total_in: number
  total_out: number
  net: number
}

export interface WorkbuddyLedgerResponse {
  items: WorkbuddyCreditLedgerRow[]
  total: number
  page: number
  page_size: number
  summary: WorkbuddyLedgerSummary
}

export async function getOverview(): Promise<WorkbuddyCreditOverviewResponse> {
  const { data } = await apiClient.get<WorkbuddyCreditOverviewResponse>('/admin/credits/overview')
  return data
}

export async function getPackages(params?: {
  realm?: string
  account_id?: number
  refresh?: boolean
}): Promise<WorkbuddyCreditPackagesResponse> {
  const { data } = await apiClient.get<WorkbuddyCreditPackagesResponse>('/admin/credits/packages', { params })
  return data
}

export async function getBalanceHistory(params?: {
  days?: number
  realm?: string
  account_id?: number
}): Promise<WorkbuddyBalanceHistoryResponse> {
  const { data } = await apiClient.get<WorkbuddyBalanceHistoryResponse>('/admin/credits/balance-history', { params })
  return data
}

export async function getConsumption(params?: {
  start_date?: string
  end_date?: string
  granularity?: 'hour' | 'day'
  realm?: string
  account_id?: number
  model?: string
  timezone?: string
}): Promise<WorkbuddyConsumptionResponse> {
  const { data } = await apiClient.get<WorkbuddyConsumptionResponse>('/admin/credits/consumption', { params })
  return data
}

export async function getLedger(params?: {
  page?: number
  page_size?: number
  account_id?: number
  realm?: string
  direction?: 'all' | 'in' | 'out'
  source?: string
  start_date?: string
  end_date?: string
  timezone?: string
}): Promise<WorkbuddyLedgerResponse> {
  const { data } = await apiClient.get<WorkbuddyLedgerResponse>('/admin/credits/ledger', { params })
  return data
}

export interface WorkbuddyRefreshItem {
  account_id: number
  account_name: string
  success: boolean
  error?: string
}

export interface WorkbuddyRefreshAllResult {
  total: number
  succeeded: number
  failed: number
  items?: WorkbuddyRefreshItem[]
}

export async function refreshAllBalances(): Promise<WorkbuddyRefreshAllResult> {
  const { data } = await apiClient.post<WorkbuddyRefreshAllResult>('/admin/credits/refresh-all')
  return data
}

export interface WorkbuddyCatalogModel {
  id: string
  display: string
  efforts?: string[]
  default_effort?: string
  can_disable_thinking?: boolean
  description?: string
  vendor?: string
  credits?: string
  max_input_tokens?: number
  max_output_tokens?: number
  supports_vision?: boolean
  supports_tools?: boolean
  supports_reasoning?: boolean
  is_default?: boolean
}

export interface WorkbuddyModelCatalog {
  realm: 'cn' | 'global'
  status: 'live' | 'no_account' | 'unavailable'
  models: WorkbuddyCatalogModel[]
}

export interface WorkbuddyThinkingPolicy {
  mode: 'disabled' | 'client' | 'level' | 'all'
  model_defaults: Record<string, string>
}

export async function getModelCatalog(refresh = false): Promise<WorkbuddyModelCatalog[]> {
  const { data } = await apiClient.get<WorkbuddyModelCatalog[]>('/admin/credits/models', { params: refresh ? { refresh: 1 } : {} })
  return data
}

export async function getThinkingPolicy(): Promise<WorkbuddyThinkingPolicy> {
  const { data } = await apiClient.get<WorkbuddyThinkingPolicy>('/admin/credits/thinking-policy')
  return data
}

export async function saveThinkingPolicy(policy: WorkbuddyThinkingPolicy): Promise<void> {
  await apiClient.put('/admin/credits/thinking-policy', policy)
}

export const creditsAPI = {
  getOverview,
  getPackages,
  getBalanceHistory,
  getConsumption,
  getLedger,
  refreshAllBalances,
  getModelCatalog,
  getThinkingPolicy,
  saveThinkingPolicy,
}

export default creditsAPI
