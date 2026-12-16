export default {
  teamActivity: {
    title: '協作進度',
    finished: '子任務已完成 {finished}/{total}',
    pending: '{count} 項待處理',
    failed: '{count} 項未成功',
    parent: '主智慧體',
    refresh: '重新整理',
    graph: '協作關係圖',
    review: '處理待辦',
    pendingHint: '請回到主對話處理待辦。',
    takeoverHint: '接管會結束目前的子任務。請填寫要交給主智慧體的結果。',
    bytes: '{used}/{max} 位元組',
    submit: '提交結果',
    syncing: '同步中',
    files: '可用檔案 {count} 份',
    wait: {
      ask_user: '待補充資訊',
      tool_approval: '待審批',
      mcp_oauth: '待驗證身分',
      product_reply: '等待產品回覆'
    },
    status: {
      paused: '已暫停',
      timed_out: '已逾時',
      taken_over: '已接管'
    },
    phase: {
      partial: '部分子任務完成',
      active: '正在協調',
      summarizing: '主智慧體正在彙整',
      cancelling: '正在停止',
      cancelled: '已停止',
      completed: '協作已結束'
    },
    action: {
      pause: '暫停',
      resume: '繼續',
      retry: '重試',
      takeover: '接管'
    },
    usage: '{tokens} Token（輸入 {input}，輸出 {output}）',
    total: '已統計 {measured}/{total} 個子任務，共 {tokens} Token',
    cost: '估算費用 {cost}',
    partialCost: '未設定單價的子任務未納入估算',
    loadError: '暫時無法載入任務詳情，請重新整理。',
    controlError: '無法確認操作結果，請先重新整理狀態再決定是否重試。',
    denied: '任務無法使用或你沒有檢視權限。',
    stale: '任務狀態已變更並重新整理，請確認後再操作。'
  }
}
