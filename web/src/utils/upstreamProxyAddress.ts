import { t } from '../i18n'

export function upstreamProxyIPv6AddressHint(): string {
  return t('proxyOps.upstreamEditor.ipv6Hint')
}

export function upstreamProxyAddressWarning(addr: string): string {
  const value = String(addr || '').trim()
  if (!value || value.startsWith('[')) {
    return ''
  }
  if ((value.match(/:/g) || []).length > 1) {
    return upstreamProxyIPv6AddressHint()
  }
  return ''
}
