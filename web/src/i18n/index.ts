import { computed, ref } from 'vue'
import { applyDocumentLocale, persistLocale, readStoredLocale, type AppLocale } from '../utils/locale'
import { en } from './en'
import { messagesEn, messagesZhCN } from './messages'
import { zhCN } from './zh-CN'

function withMessages(core: Record<string, unknown>, messages: Record<string, unknown>): Record<string, unknown> {
  for (const namespace of Object.keys(messages)) {
    if (namespace in core) throw new Error(`i18n namespace ${namespace} is already defined in the core catalog`)
  }
  return { ...core, ...messages }
}

export const catalogs = {
  'zh-CN': withMessages(zhCN, messagesZhCN),
  en: withMessages(en, messagesEn)
} as const

export const locale = ref<AppLocale>(readStoredLocale())
applyDocumentLocale(locale.value)

function lookup(tree: unknown, path: string): string | undefined {
  let current: unknown = tree
  for (const part of path.split('.')) {
    if (current == null || typeof current !== 'object') return undefined
    current = (current as Record<string, unknown>)[part]
  }
  return typeof current === 'string' ? current : undefined
}

export function t(key: string, params?: Record<string, string | number>): string {
  const table = catalogs[locale.value]
  let text = lookup(table, key) ?? lookup(catalogs['zh-CN'], key) ?? key
  if (params) {
    text = text.replace(/\{(\w+)\}/g, (placeholder, name: string) =>
      Object.hasOwn(params, name) ? String(params[name]) : placeholder
    )
  }
  return text
}

// BCP 47 tag for Intl formatters (dates, numbers, region names) in the current UI language.
export function intlLocale(): string {
  return locale.value === 'en' ? 'en-US' : 'zh-CN'
}

export function setLocale(next: AppLocale): void {
  locale.value = next
  persistLocale(next)
  applyDocumentLocale(next)
}

export function useLocale() {
  return {
    locale,
    t,
    setLocale,
    isEnglish: computed(() => locale.value === 'en')
  }
}
