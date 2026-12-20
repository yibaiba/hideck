import { ElMessage } from 'element-plus'
import { t } from '../i18n'

export async function copyToClipboard(text: unknown, successMessage?: string): Promise<boolean> {
  const message = successMessage ?? t('shell.clipboard.copied')
  const val = String(text ?? '').trim()
  if (!val) return false

  try {
    if (navigator.clipboard?.writeText) {
      await navigator.clipboard.writeText(val)
      ElMessage.closeAll()
      ElMessage.success(message)
      return true
    }
  } catch {
    // Fallback to legacy copy path when clipboard API is blocked.
  }

  try {
    const ta = document.createElement('textarea')
    ta.value = val
    ta.setAttribute('readonly', 'true')
    ta.style.position = 'fixed'
    ta.style.left = '0'
    ta.style.top = '0'
    ta.style.opacity = '0'
    ta.style.pointerEvents = 'none'
    ta.style.width = '1px'
    ta.style.height = '1px'
    document.body.appendChild(ta)
    ta.focus()
    ta.select()
    ta.setSelectionRange(0, ta.value.length)
    const ok = document.execCommand('copy')
    document.body.removeChild(ta)
    if (ok) {
      ElMessage.closeAll()
      ElMessage.success(message)
      return true
    }
  } catch {
    // Ignore and fallback to manual prompt.
  }

  ElMessage.closeAll()
  ElMessage.warning(t('shell.clipboard.manualCopy'))
  try {
    window.prompt(t('shell.clipboard.promptTitle'), val)
  } catch {
    // Ignore prompt failures.
  }
  return false
}
