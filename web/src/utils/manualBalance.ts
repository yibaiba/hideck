import { t } from '../i18n'
import type { ManualBalanceInput } from '../types/commands'

const MANUAL_AMOUNT_PATTERN = /^-?[0-9]+(?:[.,][0-9]+)?$/
const MAX_AMOUNT_LENGTH = 64
const MAX_CURRENCY_LENGTH = 12

export function prepareManualBalanceInput(amount: string, currency: string): ManualBalanceInput {
  const trimmedAmount = amount.trim()
  if (!trimmedAmount || trimmedAmount.length > MAX_AMOUNT_LENGTH || !MANUAL_AMOUNT_PATTERN.test(trimmedAmount)) {
    throw new Error(t('commandCenter.manualBalance.amountInvalid'))
  }
  const trimmedCurrency = currency.trim().toUpperCase()
  if (trimmedCurrency.length > MAX_CURRENCY_LENGTH) {
    throw new Error(t('commandCenter.manualBalance.currencyTooLong', { max: MAX_CURRENCY_LENGTH }))
  }
  return { amount: trimmedAmount.replaceAll(',', '.'), currency: trimmedCurrency }
}
