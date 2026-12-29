import { t } from '../i18n'
import type { DiscoveredDevice } from '../types/api'

type ReaderIdentity = Pick<DiscoveredDevice, 'reader_name' | 'control_path' | 'stable_usb_path' | 'usb_path'>

/** The binding to save for a discovered reader. The stable path survives host reboots. */
export function pcscBinding(reader: ReaderIdentity) {
  return {
    pcsc_reader_name: reader.reader_name || reader.control_path || '',
    pcsc_usb_path: reader.stable_usb_path || reader.usb_path || ''
  }
}

/** Readers this device may be bound to: those no other device uses. */
export function rebindableReaders(discovered: DiscoveredDevice[], deviceId: string): DiscoveredDevice[] {
  return discovered.filter((item) => item.hardware_kind === 'pcsc' && (!item.configured || item.configured_id === deviceId))
}

/** Shows a binding by reader name and port number; the full path means nothing to most users. */
export function bindingLabel(readerName: string | undefined, usbPath: string | undefined): string {
  // "pcsc:<name>" stands for a reader without a known port.
  const port = usbPath?.startsWith('pcsc:') ? '' : usbPath?.match(/[^/-]+$/)?.[0]
  return [readerName, port && t('deviceOps.configTab.readerPort', { port })].filter(Boolean).join(' · ')
}

/** Puts the card first: two readers of one model differ only by their card and port. */
export function readerLabel(reader: DiscoveredDevice): string {
  const { pcsc_reader_name, pcsc_usb_path } = pcscBinding(reader)
  return [cardLabel(reader), bindingLabel(pcsc_reader_name, pcsc_usb_path)].filter(Boolean).join(' · ')
}

function cardLabel(reader: DiscoveredDevice): string {
  if (!reader.card_present) return t('deviceOps.configTab.noCard')
  const number = reader.phone_tail
    ? t('deviceOps.configTab.phoneTail', { digits: reader.phone_tail })
    : reader.iccid_tail && t('deviceOps.configTab.iccidTail', { digits: reader.iccid_tail })
  return [reader.card_operator, number].filter(Boolean).join(' · ') || t('deviceOps.configTab.cardUnreadable')
}
