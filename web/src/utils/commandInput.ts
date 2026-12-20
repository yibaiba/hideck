import { t } from '../i18n'
import type { CommandDefinition } from '../types/commands'

export function commandSuggestions(input: string, definitions: CommandDefinition[]) {
  const normalized = input.trimStart().toLowerCase()
  if (!normalized.startsWith('/') || normalized.includes(' ')) return []
  const prefix = normalized.slice(1)
  return definitions.filter((definition) => definition.name.startsWith(prefix)).slice(0, 8)
}

export function commandTemplate(definition: CommandDefinition, selectedDevice = '') {
  if (!definition.device_argument) return `/${definition.name}`
  const device = selectedDevice.trim()
  return device ? `/${definition.name} ${device}` : `/${definition.name} `
}

export function commandTargetDevice(input: string, definitions: CommandDefinition[]): string | null {
  const parts = input.trim().split(/\s+/)
  const name = parts[0]?.startsWith('/') ? parts[0].slice(1).toLowerCase() : ''
  const definition = definitions.find((item) => item.name.toLowerCase() === name)
  if (!definition?.device_argument) return null
  return parts[1] || ''
}

export type DeviceRetargetOptions = {
  selectedDevice: string
  knownDeviceIDs: readonly string[]
  previousDevice?: string
}

export function retargetDeviceCommand(input: string, definitions: CommandDefinition[], options: DeviceRetargetOptions) {
  const device = options.selectedDevice.trim()
  if (!device || commandTargetDevice(input, definitions) === null) return input
  const parts = input.trim().split(/\s+/)
  if (parts.length === 1) return `${parts[0]} ${device}`
  const knownDevices = new Set(options.knownDeviceIDs.map((id) => id.trim()).filter(Boolean))
  if (options.previousDevice?.trim()) knownDevices.add(options.previousDevice.trim())
  const remainingArguments = knownDevices.has(parts[1]) ? parts.slice(2) : parts.slice(1)
  return [parts[0], device, ...remainingArguments].join(' ')
}

export function carrierReplySenderError(responseMode: string, sendersText: string) {
  if (responseMode !== 'sms') return ''
  const hasSender = sendersText.split('\n').some((sender) => sender.trim() !== '')
  return hasSender ? '' : t('commandCenter.input.smsSenderRequired')
}

export type DangerousCommandInput = {
  name: string
  device: string
  target?: string
  phone?: string
  duration?: number
}

export function buildDangerousCommand(input: DangerousCommandInput) {
  const device = input.device.trim()
  if (!device) throw new Error(t('commandCenter.input.selectDevice'))
  if (input.name === 'rotate') return `/rotate ${device}`
  if (input.name === 'switch') {
    const target = input.target?.trim() || ''
    if (!target) throw new Error(t('commandCenter.input.profileRequired'))
    return `/switch ${device} ${target}`
  }
  if (input.name === 'vocall') {
    const phone = input.phone?.trim() || ''
    if (!phone) throw new Error(t('commandCenter.input.phoneRequired'))
    return `/vocall ${device} ${phone} ${input.duration || 15}`
  }
  throw new Error(t('commandCenter.input.unsupportedAction', { name: input.name }))
}
