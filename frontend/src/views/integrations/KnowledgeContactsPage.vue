<template>
  <KnowledgeOperationsLayout :title="`${knowledgeBase?.name || '知识库'} · 联系人`" description="按产品主题配置负责解答的人。Bot 仅提供联系指引，不会自动通知或催办。">
    <template #breadcrumb>
      <router-link class="back-link" :to="{ name: 'knowledgeBaseDetail', params: { kbId } }">返回知识库</router-link>
    </template>
    <t-alert v-if="error" theme="error" class="panel-alert">
      {{ error }} <t-button variant="text" @click="load">重试</t-button>
    </t-alert>
    <t-loading :loading="loading">
      <section v-if="knowledgeBase">
        <div class="contact-heading">
          <div><h3>资料维护联系人</h3><p>按主题配置负责人，Bot 只提供联系指引，不自动通知或催办。</p></div>
          <t-button :disabled="!canEdit" @click="editContact()">添加联系人</t-button>
        </div>
        <t-empty v-if="!loading && !contacts.length && !error" description="尚未配置联系人。可以按主题添加多位负责人，并设置默认联系人。" />
        <div class="contact-grid">
          <article v-for="contact in contacts" :key="contact.id">
            <div class="row">
              <strong>{{ contact.name }}</strong>
              <t-tag v-if="contact.is_default" size="small" theme="primary">默认联系人</t-tag>
            </div>
            <p>{{ contact.topic || '通用问题' }}</p>
            <p class="prewrap">{{ contact.details || '暂无联系方式或补充说明' }}</p>
            <small>原生 UID：{{ contact.uid }}</small>
            <div class="contact-actions">
              <t-button variant="text" :disabled="!canEdit" @click="editContact(contact)">编辑</t-button>
              <t-popconfirm content="删除后 Bot 不再推荐此联系人。不会删除用户或发出通知。" @confirm="removeContact(contact)">
                <t-button theme="danger" variant="text" :disabled="!canEdit">删除</t-button>
              </t-popconfirm>
            </div>
          </article>
        </div>
      </section>
    </t-loading>
    <t-dialog
      v-if="knowledgeBase"
      v-model:visible="editing"
      attach="body"
      :header="draft.id ? '编辑联系人' : '添加联系人'"
      :confirm-loading="saving"
      @confirm="submitContact"
    >
      <div class="contact-form">
        <p class="hint">当前知识库：{{ knowledgeBase.name }}</p>
        <label>姓名<t-input v-model="draft.name" :maxlength="256" /></label>
        <label>原生 UID<t-input v-model="draft.uid" :maxlength="128" placeholder="用于 Octo 原生用户名片" /></label>
        <label>负责主题<t-input v-model="draft.topic" :maxlength="256" placeholder="例如合同、计费、产品使用" /></label>
        <label>联系方式与备注<t-textarea v-model="draft.details" :maxlength="2000" placeholder="电话、邮箱、办公时间或联系说明" /></label>
        <label class="row"><t-switch v-model="draft.is_default" />设为默认联系人</label>
        <p class="hint">默认联系人用于没有匹配主题的问题；更换默认不会删除其他联系人。</p>
      </div>
    </t-dialog>
  </KnowledgeOperationsLayout>
</template>

<script setup lang="ts">
import { computed } from 'vue'
import { useRoute } from 'vue-router'
import { MessagePlugin } from 'tdesign-vue-next'
import { useAuthStore } from '@/stores/auth'
import { getKnowledgeBaseById } from '@/api/knowledge-base'
import { listContacts, saveContact, deleteContact } from '@/api/octo-business'
import KnowledgeOperationsLayout from './KnowledgeOperationsLayout.vue'
import { useKnowledgeContacts } from './useKnowledgeContacts'

const route = useRoute()
const auth = useAuthStore()
const kbId = computed(() => typeof route.params.kbId === 'string' ? route.params.kbId : '')
const workspaceKey = computed(() => String(auth.effectiveTenantId || ''))
const { knowledgeBase, contacts, loading, error, saving, editing, draft, canEdit, load, editContact, submitContact, removeContact } =
  useKnowledgeContacts(kbId, workspaceKey, { getKnowledgeBaseById, listContacts, saveContact, deleteContact }, MessagePlugin)
</script>

<style scoped>
.back-link { display: inline-block; color: var(--td-text-color-secondary); margin-bottom: 12px; text-decoration: none; }
.back-link:hover { color: var(--td-brand-color); }
.panel-alert { margin: 16px 0; }
.contact-heading { display: flex; justify-content: space-between; align-items: center; gap: 16px; flex-wrap: wrap; margin-bottom: 24px; }
.contact-heading h3 { margin: 0 0 8px; font-size: 17px; }
.contact-heading p, .hint { margin: 0; font-size: 13px; color: var(--td-text-color-secondary); line-height: 1.7; }
.contact-grid { display: grid; grid-template-columns: repeat(auto-fill, minmax(min(270px, 100%), 1fr)); gap: 16px; }
.contact-grid article { min-width: 0; padding: 20px; border: 1px solid var(--td-component-border); border-radius: 8px; overflow-wrap: anywhere; }
.contact-grid article > p { font-size: 13px; line-height: 1.65; }
.row { display: flex; align-items: center; gap: 10px; flex-wrap: wrap; }
.prewrap { white-space: pre-wrap; margin: 8px 0; }
small { display: block; margin-top: 5px; color: var(--td-text-color-secondary); font-size: 12px; }
.contact-actions { display: flex; justify-content: flex-end; gap: 8px; margin-top: 12px; }
.contact-form { max-height: 65vh; overflow-y: auto; padding-right: 4px; }
label { display: flex; flex-direction: column; gap: 8px; margin: 16px 0; font-size: 13px; }
label.row { flex-direction: row; }
</style>
