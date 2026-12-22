import { t } from '../i18n'
export type ATTemplateItem = {
  label: string
  value: string
}

export type ATTemplateGroup = {
  label: string
  items: ATTemplateItem[]
}

export function getAtTemplates(): ATTemplateGroup[] {
  return [
    {
      label: t('deviceOps.atTemplates.basic'),
      items: [
        { label: t('deviceOps.atTemplates.connectivityAt'), value: 'AT' },
        { label: t('deviceOps.atTemplates.modemInformationAti'), value: 'ATI' },
        { label: 'IMEI (AT+CGSN)', value: 'AT+CGSN' },
        { label: 'ICCID (AT+QCCID)', value: 'AT+QCCID' },
        { label: 'IMSI (AT+CIMI)', value: 'AT+CIMI' },
        { label: t('deviceOps.atTemplates.signalAtCsq'), value: 'AT+CSQ' },
        { label: t('deviceOps.atTemplates.carrierAtCops'), value: 'AT+COPS?' },
        { label: t('deviceOps.atTemplates.networkModeAtQnwinfo'), value: 'AT+QNWINFO' },
        { label: t('deviceOps.atTemplates.registrationStatusAtCreg'), value: 'AT+CREG?' },
        { label: t('deviceOps.atTemplates.firmwareVersionAtCgmr'), value: 'AT+CGMR' },
        { label: 'APN (AT+CGDCONT?)', value: 'AT+CGDCONT?' },
        { label: t('deviceOps.atTemplates.allSignalMetricsAtQeng'), value: 'AT+QENG="servingcell"' }
      ]
    },
    {
      label: t('deviceOps.atTemplates.networkControl'),
      items: [
        { label: t('deviceOps.atTemplates.turnOnAirplaneModeAt'), value: 'AT+CFUN=0' },
        { label: t('deviceOps.atTemplates.turnOffAirplaneModeAt'), value: 'AT+CFUN=1' },
        { label: t('deviceOps.atTemplates.restartModemAtCfun1'), value: 'AT+CFUN=1,1' },
        { label: t('deviceOps.atTemplates.attachStatusAtCgatt'), value: 'AT+CGATT?' },
        { label: t('deviceOps.atTemplates.detachAtCgatt0'), value: 'AT+CGATT=0' },
        { label: t('deviceOps.atTemplates.attachAtCgatt1'), value: 'AT+CGATT=1' }
      ]
    },
    {
      label: t('deviceOps.atTemplates.roamingService'),
      items: [
        { label: t('deviceOps.atTemplates.disableRoamingAtQcfgRoamservice'), value: 'AT+QCFG="roamservice",1,1' },
        { label: t('deviceOps.atTemplates.restoreAutomaticModeAtQcfg'), value: 'AT+QCFG="roamservice",255,1' }
      ]
    },
    {
      label: t('deviceOps.atTemplates.usbnetMode'),
      items: [
        { label: t('deviceOps.atTemplates.queryModeAtQcfgUsbnet'), value: 'AT+QCFG="usbnet"?' },
        { label: t('deviceOps.atTemplates.setQmiAtQcfgUsbnet'), value: 'AT+QCFG="usbnet",0' },
        { label: t('deviceOps.atTemplates.setEcmAtQcfgUsbnet'), value: 'AT+QCFG="usbnet",1' }
      ]
    },
    {
      label: t('deviceOps.atTemplates.smsUssd'),
      items: [
        { label: t('deviceOps.atTemplates.listMessagesAtCmgl4'), value: 'AT+CMGL=4' },
        { label: t('deviceOps.atTemplates.readAMessageAtCmgr'), value: 'AT+CMGR=1' },
        { label: t('deviceOps.atTemplates.deleteAllMessagesAtCmgd'), value: 'AT+CMGD=1,4' },
        { label: t('deviceOps.atTemplates.ussdExampleAtCusd1'), value: 'AT+CUSD=1,"*100#",15' }
      ]
    }
  ]
}
