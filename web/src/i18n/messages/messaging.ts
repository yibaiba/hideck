// SMS conversations and notifications.
export const zhCN = {
  messaging: {
    estimate: '{encoding} · 预计 {parts} 段 · {length} 字',
    view: {
      unknownDate: '未知日期',
      missingIccidRead: '短信会话缺少 ICCID，无法保存已读状态',
      missingIccidSend: '短信会话缺少 ICCID，无法确定外呼 SIM 卡',
      missingIccidDelete: '短信会话缺少 ICCID，无法确定要删除的会话',
      fillAllFields: '请填写完整信息',
      sendFailed: '发送失败',
      sendFailedWithReason: '发送失败：{reason}',
      submitted: '短信已提交',
      submittedParts: '短信已提交（{parts}段）',
      unknownError: '未知错误',
      deleteFailed: '删除失败',
      deleteFailedWithReason: '删除失败：{reason}',
      deleteMessageBody: '删除后无法恢复。仅删除短信中心历史记录。',
      deleteMessageTitle: '删除这条短信？',
      messageDeleted: '已删除短信',
      deleteThreadBody: '将删除与 {peer} 的全部短信历史，无法恢复。仅删除短信中心历史记录。',
      deleteThreadTitle: '永久删除整个对话？',
      deleteThread: '删除对话',
      deleteMessage: '删除短信',
      threadDeleted: '已删除对话',
      devicesLoadFailed: '设备列表加载失败',
      messagesLoadFailed: '短信加载失败',
      viewingTarget: '正在查看提醒短信',
      backToLatest: '返回最新短信',
      selectThreadTitle: '请选择一个会话',
      selectThreadSubtitle: '从左侧联系人列表进入短信明细',
      actions: '操作'
    },
    sendDialog: {
      title: '发送短信',
      device: '发送设备',
      selectDevice: '选择设备',
      phone: '目标号码',
      pickContact: '从联系人选择',
      contacts: '联系人',
      phoneHint: '号码会原样提交；发送国际号码时请明确输入 + 国家码。',
      content: '短信内容',
      contentPlaceholder: '输入短信内容...',
      send: '发送'
    },
    composer: {
      placeholder: '输入回复',
      ariaLabel: '短信回复内容',
      sending: '发送中',
      send: '发送',
      shortcut: 'Enter 发送 · Shift+Enter 换行'
    },
    header: {
      back: '返回会话列表',
      selectThread: '请选择会话',
      runtimeStatus: '短信运行状态',
      actions: '会话操作',
      refresh: '刷新会话',
      latest: '跳到最新短信',
      latestTitle: '最新',
      deleteThread: '删除当前对话',
      deleteThreadTitle: '删除对话'
    },
    rail: {
      ariaLabel: '短信设备通道',
      devices: '设备'
    },
    timeline: {
      received: '已接收',
      submitted: '已提交',
      failed: '发送失败',
      unconfirmed: '发送状态未确认',
      loading: '正在加载短信历史…',
      emptyTitle: '暂无短信记录',
      emptySubtitle: '当前接口未返回此会话的历史短信',
      loadMore: '加载更多',
      receiver: '接收',
      sender: '发送',
      deleteMessageAria: '删除短信 {id}',
      deleteMessage: '删除短信'
    },
    notifications: {
      unavailable: '短信提醒暂不可用：{error}',
      loadingCount: '短信中心，正在获取未读数量',
      unread: '短信中心，{count} 条未读短信',
      noUnread: '短信中心，无未读短信',
      newMessages: '收到 {count} 条新短信',
      newMessage: '收到新短信',
      dismiss: '关闭短信提示，不标为已读',
      unknownSender: '未知发件人',
      view: '查看短信',
      invalidCount: '短信提醒返回了无效的数量或游标',
      invalidLatest: '短信提醒返回了无效的来信内容'
    },
    threadList: {
      ariaLabel: '短信会话',
      searchPlaceholder: '搜索联系人/内容',
      searchAria: '搜索短信会话',
      newMessage: '新建短信',
      new: '新建',
      emptyTitle: '暂无会话',
      emptySubtitle: '等待设备收到短信或新建短信',
      unknownContact: '未知联系人',
      noContent: '暂无短信内容',
      unknownTime: '时间未知',
      noDevice: '设备未提供',
      unread: '未读消息',
      deleteThreadAria: '删除与 {peer} 的对话',
      deleteThread: '删除对话'
    },
    presentation: {
      onlineCount: '{online}/{total} 在线',
      allDevices: '全部设备',
      deviceCount: '{count} 台设备',
      allDevicesAria: '全部设备，{status}',
      channelAria: '{label}，{status}',
      channelAriaWithOperator: '{label}，{status}，{operator}',
      operatorMissing: '运营商未提供',
      smsSendable: 'VoWiFi · SMS 可发送',
      smsReady: 'VoWiFi · SMS 已就绪',
      imsRegistered: 'IMS 已注册',
      notReady: '{subject} 未就绪',
      statusMissing: '{subject} 状态未提供'
    },
    reception: {
      portClosedAwaiting: '端口已断，等运营商连入',
      imsRegisteredPending: 'IMS 已注册，短信接收待验证',
      verified: '短信接收已验证，复用注册连接',
      portClosedOnDemand: '端口已断，等运营商按需连入'
    },
    target: {
      invalidId: '提醒链接中的短信 ID 无效'
    },
    service: {
      submissionUnconfirmed: '短信提交未完全确认，请勿重发整条'
    }
  }
}

export const en: typeof zhCN = {
  messaging: {
    estimate: '{encoding} · {parts} part(s) estimated · {length} chars',
    view: {
      unknownDate: 'Unknown date',
      missingIccidRead: 'This SMS conversation has no ICCID, so its read state cannot be saved',
      missingIccidSend: 'This SMS conversation has no ICCID, so the sending SIM cannot be determined',
      missingIccidDelete: 'This SMS conversation has no ICCID, so the conversation to delete cannot be determined',
      fillAllFields: 'Fill in all fields',
      sendFailed: 'Send failed',
      sendFailedWithReason: 'Send failed: {reason}',
      submitted: 'SMS submitted',
      submittedParts: 'SMS submitted ({parts} parts)',
      unknownError: 'Unknown error',
      deleteFailed: 'Delete failed',
      deleteFailedWithReason: 'Delete failed: {reason}',
      deleteMessageBody: 'This cannot be undone. Only the SMS center history is deleted.',
      deleteMessageTitle: 'Delete this SMS?',
      messageDeleted: 'SMS deleted',
      deleteThreadBody: 'All SMS history with {peer} will be deleted and cannot be recovered. Only the SMS center history is deleted.',
      deleteThreadTitle: 'Permanently delete the whole conversation?',
      deleteThread: 'Delete conversation',
      deleteMessage: 'Delete SMS',
      threadDeleted: 'Conversation deleted',
      devicesLoadFailed: 'Failed to load devices',
      messagesLoadFailed: 'Failed to load SMS',
      viewingTarget: 'Viewing the notified SMS',
      backToLatest: 'Back to latest SMS',
      selectThreadTitle: 'Select a conversation',
      selectThreadSubtitle: 'Pick a contact on the left to see its messages',
      actions: 'Actions'
    },
    sendDialog: {
      title: 'Send SMS',
      device: 'Sending device',
      selectDevice: 'Select device',
      phone: 'Recipient number',
      pickContact: 'Choose from contacts',
      contacts: 'Contacts',
      phoneHint: 'The number is submitted as entered; include + and the country code for international numbers.',
      content: 'Message',
      contentPlaceholder: 'Enter message...',
      send: 'Send'
    },
    composer: {
      placeholder: 'Type a reply',
      ariaLabel: 'SMS reply',
      sending: 'Sending',
      send: 'Send',
      shortcut: 'Enter to send · Shift+Enter for new line'
    },
    header: {
      back: 'Back to conversations',
      selectThread: 'Select a conversation',
      runtimeStatus: 'SMS runtime status',
      actions: 'Conversation actions',
      refresh: 'Refresh conversation',
      latest: 'Jump to latest SMS',
      latestTitle: 'Latest',
      deleteThread: 'Delete this conversation',
      deleteThreadTitle: 'Delete conversation'
    },
    rail: {
      ariaLabel: 'SMS device channels',
      devices: 'Devices'
    },
    timeline: {
      received: 'Received',
      submitted: 'Submitted',
      failed: 'Send failed',
      unconfirmed: 'Delivery status unconfirmed',
      loading: 'Loading SMS history…',
      emptyTitle: 'No SMS yet',
      emptySubtitle: 'The API returned no history for this conversation',
      loadMore: 'Load more',
      receiver: 'Received',
      sender: 'Sent',
      deleteMessageAria: 'Delete SMS {id}',
      deleteMessage: 'Delete SMS'
    },
    notifications: {
      unavailable: 'SMS notifications unavailable: {error}',
      loadingCount: 'SMS center, loading unread count',
      unread: 'SMS center, {count} unread SMS',
      noUnread: 'SMS center, no unread SMS',
      newMessages: '{count} new SMS received',
      newMessage: 'New SMS received',
      dismiss: 'Close SMS notice without marking it read',
      unknownSender: 'Unknown sender',
      view: 'View SMS',
      invalidCount: 'SMS notifications returned an invalid count or cursor',
      invalidLatest: 'SMS notifications returned an invalid incoming message'
    },
    threadList: {
      ariaLabel: 'SMS conversations',
      searchPlaceholder: 'Search contacts/content',
      searchAria: 'Search SMS conversations',
      newMessage: 'New SMS',
      new: 'New',
      emptyTitle: 'No conversations yet',
      emptySubtitle: 'Waiting for a device to receive SMS, or start a new one',
      unknownContact: 'Unknown contact',
      noContent: 'No SMS content',
      unknownTime: 'Unknown time',
      noDevice: 'Device not reported',
      unread: 'Unread messages',
      deleteThreadAria: 'Delete conversation with {peer}',
      deleteThread: 'Delete conversation'
    },
    presentation: {
      onlineCount: '{online}/{total} online',
      allDevices: 'All devices',
      deviceCount: '{count} devices',
      allDevicesAria: 'All devices, {status}',
      channelAria: '{label}, {status}',
      channelAriaWithOperator: '{label}, {status}, {operator}',
      operatorMissing: 'Carrier not reported',
      smsSendable: 'VoWiFi · SMS can send',
      smsReady: 'VoWiFi · SMS ready',
      imsRegistered: 'IMS registered',
      notReady: '{subject} not ready',
      statusMissing: '{subject} status not reported'
    },
    reception: {
      portClosedAwaiting: 'Port closed, waiting for the carrier to connect',
      imsRegisteredPending: 'IMS registered, SMS reception not yet verified',
      verified: 'SMS reception verified, reusing the registration connection',
      portClosedOnDemand: 'Port closed, carrier connects on demand'
    },
    target: {
      invalidId: 'Invalid SMS ID in the notification link'
    },
    service: {
      submissionUnconfirmed: 'SMS submission not fully confirmed; do not resend the whole message'
    }
  }
}
