// Login, logs, debug panel, traffic analysis and shared shell components.
export const zhCN = {
  shell: {
    display: {
      modemControl: 'MODEM CONTROL',
      telecomOperations: 'TELECOM OPERATIONS',
      controlPlaneReady: 'CONTROL PLANE READY',
      secureAccess: 'SECURE ACCESS',
      liveStream: 'LIVE STREAM',
      systemOutput: 'SYSTEM OUTPUT',
      trafficAnalysis: 'TRAFFIC ANALYSIS',
      paused: 'PAUSED',
      following: 'FOLLOWING'
    },
    app: {
      deviceTimeSyncFailed: '设备时间同步失败'
    },
    boot: {
      title: '前端异常（Boot Error）',
      continue: '继续使用',
      reload: '刷新页面',
      hint: '建议先尝试刷新；如果仍失败，请把下面内容截图发我（用于定位原因）',
      scriptLoadFailed: '脚本加载失败：{src}'
    },
    localeSwitch: {
      zhMark: '中'
    },
    theme: {
      switchToLight: '切换到浅色模式',
      switchToDark: '切换到深色模式'
    },
    auth: {
      invalidLoginResponse: '登录响应缺少会话或凭证管理状态'
    },
    login: {
      passwordUpdateFailed: '密码更新失败',
      passwordsRequired: '请填写当前密码和新密码',
      passwordMismatch: '两次输入的新密码不一致',
      passwordChangeNotice: '当前密码仍是初始明文凭证或强度不足。建议立即修改。',
      currentPassword: '当前密码',
      newPassword: '新密码',
      newPasswordPlaceholder: '至少 8 位，建议 12 位以上',
      confirmNewPassword: '确认新密码',
      later: '稍后处理',
      updateAndEnter: '更新密码并进入'
    },
    logs: {
      exported: '已导出日志',
      live: '实时连接',
      disconnected: '连接中断',
      cached: '已缓存',
      entriesUnit: '条日志',
      level: '日志级别',
      searchPlaceholder: '搜索日志内容...',
      showing: '显示 {shown} / {total}',
      autoScroll: '自动追尾',
      runtimeOutput: '运行时输出',
      resume: '继续',
      pause: '暂停',
      export: '导出',
      clear: '清空',
      waiting: '等待日志...',
      notConnected: '未连接到日志流'
    },
    debug: {
      title: '诊断面板',
      copied: '已复制诊断信息',
      downloaded: '已下载诊断文件',
      exportFailed: '导出失败',
      cleared: '已清空',
      autoOpen: '错误自动弹出',
      clear: '清空',
      export: '导出',
      copy: '复制',
      recentRoutes: '最近路由',
      recentApiErrors: '最近 API 错误',
      recentJsErrors: '最近前端错误',
      authEvents: '鉴权事件',
      noRecords: '暂无记录',
      apiRequestFailed: 'API 请求失败'
    },
    errorBoundary: {
      title: '页面渲染失败',
      retry: '重试渲染'
    },
    errorState: {
      title: '加载失败',
      lastSuccess: '最后成功：{time}'
    },
    clipboard: {
      copied: '已复制',
      manualCopy: '浏览器限制，已弹出文本，请手动复制',
      promptTitle: '复制以下内容'
    },
    websheet: {
      defaultTitle: 'E911地址',
      loading: '加载中...'
    },
    traffic: {
      title: '流量分析',
      subtitle: '数据每分钟采样一次，按日/周/月聚合',
      chartModuleLoadFailed: '图表模块加载失败',
      range: {
        day: '本日',
        week: '本周',
        month: '本月',
        other: '本周期'
      },
      rangeDownload: '{range}下载',
      rangeUpload: '{range}上传',
      rangeTotal: '{range}合计',
      currentDevice: '当前设备',
      axisName: '流量 ({unit})',
      totalTraffic: '总流量',
      others: '其他（{count}）',
      download: '下载',
      upload: '上传',
      total: '合计',
      time: '时间',
      periodAria: '流量统计周期',
      periodDay: '日',
      periodWeek: '周',
      periodMonth: '月',
      hideDetails: '收起明细',
      showDetails: '查看明细',
      networkDisabled: '网络已禁用，暂无流量分析',
      loadFailed: '流量分析加载失败',
      retry: '重试',
      summaryAria: '周期流量摘要',
      chartLoadFailed: '流量图表加载失败',
      retryChart: '重试图表',
      chartLoading: '流量图表加载中...',
      noChartData: '暂无流量图表数据',
      detailAria: '流量周期明细',
      detailTitle: '周期明细',
      detailSource: '来自真实采样数据',
      recordCount: '{count} 条记录'
    }
  }
}

export const en: typeof zhCN = {
  shell: {
    display: {
      modemControl: 'Modem control',
      telecomOperations: 'Telecom operations',
      controlPlaneReady: 'Control plane ready',
      secureAccess: 'Secure access',
      liveStream: 'Live stream',
      systemOutput: 'System output',
      trafficAnalysis: 'Traffic analysis',
      paused: 'Paused',
      following: 'Following'
    },
    app: {
      deviceTimeSyncFailed: 'Failed to sync device time'
    },
    boot: {
      title: 'Frontend error (Boot Error)',
      continue: 'Continue anyway',
      reload: 'Reload page',
      hint: 'Try reloading first. If it still fails, send a screenshot of the details below so the cause can be traced.',
      scriptLoadFailed: 'Failed to load script: {src}'
    },
    localeSwitch: {
      zhMark: '中'
    },
    theme: {
      switchToLight: 'Switch to light mode',
      switchToDark: 'Switch to dark mode'
    },
    auth: {
      invalidLoginResponse: 'Login response is missing the session or credential management status'
    },
    login: {
      passwordUpdateFailed: 'Failed to update password',
      passwordsRequired: 'Enter your current password and a new password',
      passwordMismatch: 'The new passwords do not match',
      passwordChangeNotice: 'The current password is still the initial plain-text credential or is too weak. Change it now.',
      currentPassword: 'Current password',
      newPassword: 'New password',
      newPasswordPlaceholder: 'At least 8 characters; 12 or more recommended',
      confirmNewPassword: 'Confirm new password',
      later: 'Later',
      updateAndEnter: 'Update password and continue'
    },
    logs: {
      exported: 'Logs exported',
      live: 'Live',
      disconnected: 'Disconnected',
      cached: 'Buffered',
      entriesUnit: 'log entries',
      level: 'Log level',
      searchPlaceholder: 'Search logs...',
      showing: 'Showing {shown} / {total}',
      autoScroll: 'Follow tail',
      runtimeOutput: 'Runtime output',
      resume: 'Resume',
      pause: 'Pause',
      export: 'Export',
      clear: 'Clear',
      waiting: 'Waiting for logs...',
      notConnected: 'Not connected to the log stream'
    },
    debug: {
      title: 'Diagnostics',
      copied: 'Diagnostics copied',
      downloaded: 'Diagnostics file downloaded',
      exportFailed: 'Export failed',
      cleared: 'Cleared',
      autoOpen: 'Open on error',
      clear: 'Clear',
      export: 'Export',
      copy: 'Copy',
      recentRoutes: 'Recent routes',
      recentApiErrors: 'Recent API errors',
      recentJsErrors: 'Recent frontend errors',
      authEvents: 'Auth events',
      noRecords: 'No records',
      apiRequestFailed: 'API request failed'
    },
    errorBoundary: {
      title: 'Page failed to render',
      retry: 'Retry render'
    },
    errorState: {
      title: 'Failed to load',
      lastSuccess: 'Last success: {time}'
    },
    clipboard: {
      copied: 'Copied',
      manualCopy: 'Clipboard blocked by the browser. The text is shown; copy it manually.',
      promptTitle: 'Copy the text below'
    },
    websheet: {
      defaultTitle: 'E911 address',
      loading: 'Loading...'
    },
    traffic: {
      title: 'Traffic analysis',
      subtitle: 'Sampled every minute, aggregated by day/week/month',
      chartModuleLoadFailed: 'Failed to load the chart module',
      range: {
        day: 'today',
        week: 'this week',
        month: 'this month',
        other: 'this period'
      },
      rangeDownload: 'Download ({range})',
      rangeUpload: 'Upload ({range})',
      rangeTotal: 'Total ({range})',
      currentDevice: 'Current device',
      axisName: 'Traffic ({unit})',
      totalTraffic: 'Total traffic',
      others: 'Others ({count})',
      download: 'Download',
      upload: 'Upload',
      total: 'Total',
      time: 'Time',
      periodAria: 'Traffic period',
      periodDay: 'Day',
      periodWeek: 'Week',
      periodMonth: 'Month',
      hideDetails: 'Hide details',
      showDetails: 'Show details',
      networkDisabled: 'Network is disabled; no traffic analysis available',
      loadFailed: 'Failed to load traffic analysis',
      retry: 'Retry',
      summaryAria: 'Period traffic summary',
      chartLoadFailed: 'Failed to load traffic chart',
      retryChart: 'Retry chart',
      chartLoading: 'Loading traffic chart...',
      noChartData: 'No traffic chart data yet',
      detailAria: 'Traffic period details',
      detailTitle: 'Period details',
      detailSource: 'From real sampled data',
      recordCount: '{count} records'
    }
  }
}
