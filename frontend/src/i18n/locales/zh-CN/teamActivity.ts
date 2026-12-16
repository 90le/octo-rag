export default {
  teamActivity: {
    title: '协作进度',
    finished: '子任务已完成 {finished}/{total}',
    pending: '{count} 项待处理',
    failed: '{count} 项未成功',
    parent: '主智能体',
    refresh: '刷新',
    graph: '协作关系图',
    review: '处理待办',
    pendingHint: '请回到主对话处理待办。',
    takeoverHint: '接管将结束当前子任务。请填写交给主智能体的结果。',
    bytes: '{used}/{max} 字节',
    submit: '提交结果',
    syncing: '同步中',
    files: '可用文件 {count} 份',
    wait: {
      ask_user: '待补充信息',
      tool_approval: '待审批',
      mcp_oauth: '待认证',
      product_reply: '等待产品答复'
    },
    status: {
      paused: '已暂停',
      timed_out: '已超时',
      taken_over: '已接管'
    },
    phase: {
      partial: '部分子任务完成',
      active: '正在协调',
      summarizing: '主智能体正在汇总',
      cancelling: '正在停止',
      cancelled: '已停止',
      completed: '协作已结束'
    },
    action: {
      pause: '暂停',
      resume: '继续',
      retry: '重试',
      takeover: '接管'
    },
    usage: '{tokens} Token（输入 {input}，输出 {output}）',
    total: '已统计 {measured}/{total} 个子任务，共 {tokens} Token',
    cost: '估算费用 {cost}',
    partialCost: '未设置单价的子任务不计入估算',
    loadError: '暂时无法加载任务详情，请刷新重试。',
    controlError: '无法确认操作结果，请先刷新状态再决定是否重试。',
    denied: '任务不可用或你无权查看。',
    stale: '任务已变化，已刷新状态。请核对后再操作。'
  }
}
