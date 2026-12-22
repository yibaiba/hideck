import * as telegramCall from './telegramCall'
import * as deviceOps from './deviceOps'
import * as esimOps from './esimOps'
import * as calls from './calls'
import * as settingsPage from './settingsPage'
import * as voiceOps from './voiceOps'
import * as commandCenter from './commandCenter'
import * as automation from './automation'
import * as messaging from './messaging'
import * as proxyOps from './proxyOps'
import * as shell from './shell'

type Catalog = Record<string, unknown>

const groups = [telegramCall, deviceOps, esimOps, calls, settingsPage, voiceOps, commandCenter, automation, messaging, proxyOps, shell]

// Each feature group owns exactly one top-level namespace. Merging throws on a
// collision so a group can never silently shadow another group's keys.
function merge(pick: (group: (typeof groups)[number]) => Catalog): Catalog {
  const merged: Catalog = {}
  for (const group of groups) {
    for (const [namespace, value] of Object.entries(pick(group))) {
      if (namespace in merged) throw new Error(`duplicate i18n namespace: ${namespace}`)
      merged[namespace] = value
    }
  }
  return merged
}

export const messagesZhCN = merge((group) => group.zhCN)
export const messagesEn = merge((group) => group.en)
