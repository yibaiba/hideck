import type {
  AutomaticTask,
  AutomaticTaskRun,
  AutomaticTaskRunStatus
} from '../types/automation'
import { intlLocale, t } from '../i18n'

export type AutomaticTaskTone = 'neutral' | 'info' | 'warning' | 'success' | 'danger'

export type AutomaticTaskStatusPresentation = Readonly<{
  label: string
  tone: AutomaticTaskTone
}>

const STATUS_TONES: Readonly<Record<AutomaticTaskRunStatus, AutomaticTaskTone>> = {
  queued: 'info',
  running: 'warning',
  success: 'success',
  failed: 'danger'
}

export function automaticTaskStatus(status?: string): AutomaticTaskStatusPresentation {
  if (!status) return { label: t('automation.status.never'), tone: 'neutral' }
  if (!Object.prototype.hasOwnProperty.call(STATUS_TONES, status)) return { label: t('automation.status.unavailable'), tone: 'neutral' }
  return { label: t(`automation.status.${status}`), tone: STATUS_TONES[status as AutomaticTaskRunStatus] }
}

export function automaticTaskTypeLabel(task: Readonly<AutomaticTask>): string {
  if (task.task_type === 'sms') return t('automation.type.sms')
  if (task.task_type === 'public_ip') return t('automation.type.publicIp')
  if (task.task_type === 'call') {
    const seconds = task.payload.hold_seconds
    return seconds ? t('automation.type.callSeconds', { seconds }) : t('automation.type.call')
  }
  return t('automation.type.unavailable')
}

export function automaticTaskEnvironmentLabel(task: Readonly<AutomaticTask>): string {
  if (task.environment === 'vowifi') return 'VoWiFi'
  if (task.environment === 'cellular') return t('automation.environment.cellular')
  return t('automation.environment.unavailable')
}

export function automaticTaskScheduleLabel(task: Readonly<AutomaticTask>): string {
  const interval = Number.isFinite(task.interval_days) && task.interval_days > 0
    ? t('automation.schedule.everyDays', { days: task.interval_days })
    : t('automation.schedule.intervalMissing')
  return `${interval} ${task.run_time || t('automation.schedule.timeMissing')}`
}

export function automaticTaskPayloadSummary(task: Readonly<AutomaticTask>): string {
  const phone = task.payload.phone?.trim()
  const message = task.payload.message?.trim()
  if (task.task_type === 'call') return phone || t('automation.payload.callPhoneMissing')
  if (task.task_type === 'public_ip') return t('automation.payload.publicIp')
  if (task.task_type !== 'sms') return t('automation.payload.unavailable')
  if (phone && message) return `${message} → ${phone}`
  return message || phone || t('automation.payload.smsMissing')
}

export function automaticTaskNextRun(
  task: Readonly<AutomaticTask>,
  formatter: (value: string) => string = formatAutomaticTaskDate
): string {
  if (!task.enabled) return t('automation.nextRun.disabled')
  return task.next_run_at ? formatter(task.next_run_at) : t('automation.nextRun.unscheduled')
}

export function automaticTaskSummary(tasks: readonly AutomaticTask[]) {
  const enabled = tasks.filter((task) => task.enabled)
  const running = tasks.filter((task) => task.last_status === 'running')
  const nextTask = enabled
    .filter((task) => validTimestamp(task.next_run_at))
    .sort((left, right) => Date.parse(left.next_run_at) - Date.parse(right.next_run_at))[0]
  return Object.freeze({
    total: tasks.length,
    enabled: enabled.length,
    running: running.length,
    nextRunAt: nextTask?.next_run_at || ''
  })
}

export function automaticTaskRunResult(run: Readonly<AutomaticTaskRun>): string {
  return run.error?.trim() || run.output?.trim() || t('automation.runResultMissing')
}

export function formatAutomaticTaskDate(value?: string): string {
  if (!value) return t('automation.date.missing')
  const date = new Date(value)
  if (Number.isNaN(date.getTime())) return t('automation.date.invalid')
  return date.toLocaleString(intlLocale())
}

function validTimestamp(value?: string): boolean {
  return Boolean(value) && !Number.isNaN(Date.parse(value || ''))
}
