<template>
  <div class="tool-event">
    <ToolApprovalCard
      v-if="kind === 'tool_approval' && !readOnly"
      :pending-id="event.pending_id"
      :delegated-task="event.delegated_task"
      :service-name="event.service_name || ''"
      :mcp-tool-name="event.mcp_tool_name || ''"
      :description="event.description"
      :args-json="event.args_json"
      :grant-scope="event.grant_scope"
      :grant-lapsed="event.grant_lapsed"
      :timeout-seconds="event.timeout_seconds"
      :requested-at="event.requested_at"
      :resolved="event.resolved"
      :approved="event.approved"
      :canceled="event.canceled"
      :resolve-reason="event.resolve_reason"
      :suspendable="event.suspendable"
      :hot-wait-seconds="event.hot_wait_seconds"
      :suspended="event.suspended"
      :expires-at="event.expires_at"
      :abandoned="event.abandoned"
      v-bind="embedAuthProps"
    />

    <AskUserCard
      v-else-if="kind === 'ask_user'"
      :pending-id="event.pending_id"
      :request="event.request"
      :timeout-seconds="event.timeout_seconds"
      :hot-wait-seconds="event.hot_wait_seconds"
      :suspendable="event.suspendable"
      :suspended="event.suspended"
      :expires-at="event.expires_at"
      :requested-at="event.requested_at"
      :resolved="event.resolved"
      :answered="event.answered"
      :response="event.response"
      :resolve-reason="event.resolve_reason"
      :timed-out="event.timed_out"
      :canceled="event.canceled"
      :abandoned="event.abandoned"
      v-bind="embedAuthProps"
    />

    <McpOAuthCard
      v-else-if="kind === 'mcp_oauth' && !readOnly"
      :pending-id="event.pending_id"
      :service-id="event.service_id || ''"
      :service-name="event.service_name || ''"
      :mcp-tool-name="event.mcp_tool_name || ''"
      :timeout-seconds="event.timeout_seconds"
      :requested-at="event.requested_at"
      :resolved="event.resolved"
      :authorized="event.authorized"
      :resolve-reason="event.resolve_reason"
      :timed-out="event.timed_out"
      :canceled="event.canceled"
      v-bind="embedAuthProps"
    />

    <HostReviewRecord
      v-else-if="kind === 'host_review'"
      :host="event.host"
      :resolved="event.resolved"
      :approved="event.approved"
      :resolve-reason="event.resolve_reason"
    />

    <HostApprovalCard
      v-else-if="kind === 'host_approval'"
      :pending-id="event.pending_id"
      :host="event.host || { reason: event.kind === 'host_command' ? 'delete' : '' }"
      :timeout-seconds="event.timeout_seconds"
      :requested-at="event.requested_at"
      :resolved="event.resolved"
      :approved="event.approved"
      :resolve-reason="event.resolve_reason"
      :resolve-scope="event.resolve_scope"
    />
  </div>
</template>

<script setup lang="ts">
import ToolApprovalCard from '../ToolApprovalCard.vue'
import AskUserCard from '../AskUserCard.vue'
import McpOAuthCard from '../McpOAuthCard.vue'
import HostReviewRecord from '../HostReviewRecord.vue'
import HostApprovalCard from '../HostApprovalCard.vue'
import type { InteractionCardKind } from './interactionCardRegistry'

defineProps<{
  kind: InteractionCardKind
  event: any
  readOnly: boolean
  embedAuthProps?: Record<string, any>
}>()
</script>
