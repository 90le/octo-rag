export default {
  teamActivity: {
    title: 'Team progress',
    finished: '{finished}/{total} subtasks complete',
    pending: '{count} need attention',
    failed: '{count} unsuccessful',
    parent: 'Lead agent',
    refresh: 'Refresh',
    graph: 'Team hierarchy',
    review: 'Review request',
    pendingHint: 'Return to the main conversation to review the pending request.',
    takeoverHint: 'Taking over ends this subtask. Enter the result to send to the lead agent.',
    bytes: '{used}/{max} bytes',
    submit: 'Submit result',
    syncing: 'Syncing',
    files: 'Available files: {count}',
    wait: {
      ask_user: 'Needs input',
      tool_approval: 'Awaiting approval',
      mcp_oauth: 'Sign-in required',
      product_reply: 'Waiting for a product reply'
    },
    status: {
      paused: 'Paused',
      timed_out: 'Timed out',
      taken_over: 'Taken over'
    },
    phase: {
      partial: 'Some subtasks completed',
      active: 'Coordinating',
      summarizing: 'Lead agent is summarizing',
      cancelling: 'Stopping',
      cancelled: 'Stopped',
      completed: 'Collaboration ended'
    },
    action: {
      pause: 'Pause',
      resume: 'Resume',
      retry: 'Retry',
      takeover: 'Take over'
    },
    usage: '{tokens} tokens ({input} in, {output} out)',
    total: '{tokens} tokens across {measured}/{total} subtasks',
    cost: 'Estimated cost {cost}',
    partialCost: 'Excludes subtasks with no pricing',
    loadError: 'Could not load task details. Refresh to try again.',
    controlError: 'Could not confirm the outcome. Refresh the status before trying again.',
    denied: 'This task is unavailable or you do not have access.',
    stale: 'The task changed. Check the refreshed status before trying again.'
  }
}
