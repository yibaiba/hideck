import type { DiscoveredDevice } from '../types/api'

type ReaderIdentity = Pick<DiscoveredDevice, 'reader_name' | 'control_path' | 'stable_usb_path' | 'usb_path'>

/** The binding to save for a discovered reader. The stable path survives host reboots. */
export function pcscBinding(reader: ReaderIdentity) {
  return {
    pcsc_reader_name: reader.reader_name || reader.control_path || '',
    pcsc_usb_path: reader.stable_usb_path || reader.usb_path || ''
  }
}
