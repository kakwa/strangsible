// Small display helpers shared across screens.

import { asArray } from './api'

export function playbookNames(detail) {
  return asArray(detail?.playbooks)
    .map((pb) => (typeof pb === 'string' ? pb : pb?.name || pb?.playbook || ''))
    .filter(Boolean)
}

export function fmtTime(t) {
  if (!t) return '—'
  return new Date(t).toLocaleString()
}

export function fmtAgo(t) {
  if (!t) return '—'
  const diff = Date.now() - new Date(t).getTime()
  const m = Math.floor(diff / 60000)
  if (m < 1) return 'just now'
  if (m < 60) return `${m}m ago`
  const h = Math.floor(m / 60)
  if (h < 24) return `${h}h ago`
  return `${Math.floor(h / 24)}d ago`
}

export function fmtDuration(ms) {
  const value = Number(ms)
  if (!Number.isFinite(value) || value <= 0) return '—'
  if (value < 1000) return `${value} ms`
  return `${(value / 1000).toFixed(2)} s`
}

export function shortRunId(id) {
  if (!id) return ''
  const s = String(id)
  const parts = s.split('-')
  if (parts.length >= 2) return `${parts[0]}-${parts[1]}`
  return s.length > 12 ? s.slice(0, 8) : s
}

export function parseFacts(facts) {
  if (facts === null || facts === undefined || facts === '') return null
  if (typeof facts === 'string') {
    try {
      return JSON.parse(facts)
    } catch {
      return facts
    }
  }
  return facts
}
