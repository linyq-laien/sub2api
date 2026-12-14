import type { OpsAccountTraffic, OpsTrafficMetrics } from '@/api/admin/ops'

export const gatewayCodes = [502, 503] as const

export function percent(count: number, total: number): string {
  if (!total) return '—'
  const rate = count * 100 / total
  if (count > 0 && rate < 0.01) return '<0.01%'
  if (count < total && rate > 99.99) return '>99.99%'
  return `${rate.toFixed(2)}%`
}

// Evaluate only attributable request outcomes. Upstream attempts can outnumber
// requests, so flag them separately instead of dividing by final volume.
export function trafficHealth(row: OpsTrafficMetrics, threshold?: number | null) {
  const count = row.success + row.sla_failed
  const rate = count ? row.sla_failed * 100 / count : null
  if (row.sla_failed && rate !== null && (rate === 100 || (threshold != null && rate >= threshold))) return 'critical'
  if (row.upstream_502 || row.upstream_503 || row.final_502 || row.final_503 || row.sla_failed) return 'warning'
  if (row.failed) return 'limited'
  return row.success ? 'healthy' : 'idle'
}

export function trafficSummary(rows: OpsAccountTraffic[]) {
  const summary = {
    total: 0, success: 0, paused: 0,
    502: { final: 0, upstream: 0, accounts: 0 },
    503: { final: 0, upstream: 0, accounts: 0 }
  }
  for (const row of rows) {
    summary.total += row.success + row.failed
    summary.success += row.success
    if (row.state === 'paused_503') summary.paused++
    for (const code of gatewayCodes) {
      const final = row[`final_${code}`]
      const upstream = row[`upstream_${code}`]
      summary[code].final += final
      summary[code].upstream += upstream
      if (final || upstream) summary[code].accounts++
    }
  }
  return summary
}
