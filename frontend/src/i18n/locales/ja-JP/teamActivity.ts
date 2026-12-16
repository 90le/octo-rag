export default {
  teamActivity: {
    title: 'チームの進捗',
    finished: 'サブタスク {finished}/{total} 件完了',
    pending: '要対応 {count} 件',
    failed: '未成功 {count} 件',
    parent: '主担当エージェント',
    refresh: '更新',
    graph: 'チームの構成',
    review: '依頼を確認',
    pendingHint: 'メインの会話に戻り、保留中の依頼を確認してください。',
    takeoverHint: '引き継ぐと、このサブタスクは終了します。主担当に渡す結果を入力してください。',
    bytes: '{used}/{max} バイト',
    submit: '結果を送信',
    syncing: '同期中',
    files: '利用可能なファイル {count} 件',
    wait: {
      ask_user: '追加情報待ち',
      tool_approval: '承認待ち',
      mcp_oauth: '認証待ち',
      product_reply: '製品担当の回答待ち'
    },
    status: {
      paused: '一時停止中',
      timed_out: 'タイムアウト',
      taken_over: '引き継ぎ済み'
    },
    phase: {
      partial: '一部のサブタスクが完了',
      active: '調整中',
      summarizing: '主担当が結果をまとめています',
      cancelling: '停止中',
      cancelled: '停止済み',
      completed: '連携終了'
    },
    action: {
      pause: '一時停止',
      resume: '再開',
      retry: '再試行',
      takeover: '引き継ぐ'
    },
    usage: '{tokens} トークン（入力 {input}、出力 {output}）',
    total: '{measured}/{total} 件のサブタスクで計 {tokens} トークン',
    cost: '推定費用 {cost}',
    partialCost: '単価が未設定のサブタスクは除外しています',
    loadError: '詳細を読み込めません。更新して再試行してください。',
    controlError: '操作結果を確認できません。再試行する前に状態を更新してください。',
    denied: 'このタスクは利用できないか、閲覧権限がありません。',
    stale: 'タスクに変更がありました。更新後の状態を確認してから操作してください。'
  }
}
