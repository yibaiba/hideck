import { t } from '../i18n'
export const PHONE_CONTACT_NUMBER_PATTERN = /^\+?[0-9]{1,32}$/

export function normalizePhoneContactNumber(value: unknown) {
  return String(value || '').trim()
}

export function isPhoneContactNumberValid(value: unknown) {
  return PHONE_CONTACT_NUMBER_PATTERN.test(normalizePhoneContactNumber(value))
}

export function phoneContactNumberError(values: readonly string[]) {
  const hasInvalidNumber = values.some((value) => {
    const normalized = normalizePhoneContactNumber(value)
    return normalized !== '' && !PHONE_CONTACT_NUMBER_PATTERN.test(normalized)
  })
  return hasInvalidNumber ? t('calls.contacts.invalidNumber') : ''
}

export function validPhoneContactNumbers(primary: string, extras: readonly string[]) {
  if (!isPhoneContactNumberValid(primary) || phoneContactNumberError([primary, ...extras])) return []
  const numbers = [primary, ...extras]
    .map(normalizePhoneContactNumber)
    .filter(Boolean)
  return Array.from(new Set(numbers))
}
