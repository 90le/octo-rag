export default {
  teamActivity: {
    title: '협업 진행 상황',
    finished: '하위 작업 {finished}/{total}개 완료',
    pending: '처리 필요 {count}개',
    failed: '완료하지 못한 작업 {count}개',
    parent: '주 에이전트',
    refresh: '새로 고침',
    graph: '에이전트 구성도',
    review: '요청 검토',
    pendingHint: '기본 대화로 돌아가서 대기 중인 요청을 검토하세요.',
    takeoverHint: '직접 처리하면 현재 하위 작업이 종료됩니다. 주 에이전트에 전달할 결과를 입력하세요.',
    bytes: '{used}/{max}바이트',
    submit: '결과 제출',
    syncing: '동기화 중',
    files: '사용 가능한 파일 {count}개',
    wait: {
      ask_user: '추가 정보 필요',
      tool_approval: '승인 대기 중',
      mcp_oauth: '인증 필요',
      product_reply: '제품 답변 대기 중'
    },
    status: {
      paused: '일시 중지됨',
      timed_out: '시간 초과',
      taken_over: '직접 처리됨'
    },
    phase: {
      partial: '일부 하위 작업 완료',
      active: '조율 중',
      summarizing: '주 에이전트가 결과를 종합하고 있습니다',
      cancelling: '중지 중',
      cancelled: '중지됨',
      completed: '협업 종료'
    },
    action: {
      pause: '일시 중지',
      resume: '계속',
      retry: '다시 시도',
      takeover: '직접 처리'
    },
    usage: '토큰 {tokens}개(입력 {input}, 출력 {output})',
    total: '하위 작업 {measured}/{total}개에서 토큰 총 {tokens}개',
    cost: '예상 비용 {cost}',
    partialCost: '단가가 없는 하위 작업은 제외됨',
    loadError: '작업 세부 정보를 불러오지 못했습니다. 새로 고침하세요.',
    controlError: '처리 결과를 확인할 수 없습니다. 다시 시도하기 전에 상태를 새로 고치세요.',
    denied: '작업을 사용할 수 없거나 조회 권한이 없습니다.',
    stale: '작업이 변경되었습니다. 새로 고친 상태를 확인한 후 진행하세요.'
  }
}
