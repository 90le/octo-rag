import test from 'node:test'
import assert from 'node:assert/strict'
import { createI18n } from 'vue-i18n'
import zh from '../../i18n/locales/zh-CN/channelTeam'
import en from '../../i18n/locales/en-US/channelTeam'
import type { OctoScope } from '@/api/octo'
import { filterScopeKnowledgeRows, groupScopes, scopeKnowledgeRows, scopeQueryNote } from './octoScopeDisplay'

const scope = (id:string, group_id:string, subarea_id='', account_id='bot', display_name=id):OctoScope => ({id,group_id,subarea_id,account_id,display_name,name_source:'octo',sync_status:'verified',sync_error:'',checked_at:null,verified_at:null,inherit_parent:false,allow_knowledge_creation:false,aggregate_child_issues:false,allow_public_web:false})

test('group hierarchy keeps exact account and parent identity, including search',()=>{
  const records=[scope('parent','g'),scope('child','g','1','bot','产品子区'),scope('other-account','g','','another'),scope('other-child','g','2','another')]
  const all=groupScopes(records)
  assert.deepEqual(all.map(group=>[group.scope.id,group.children.map(child=>child.id)]),[['parent',['child']],['other-account',['other-child']]])
  const found=groupScopes(records,'产品')
  assert.equal(found.length,1);assert.equal(found[0]!.scope.id,'parent');assert.equal(found[0]!.children[0]!.id,'child')
})

test('query and independent management are merged without inventing grants',()=>{
  const rows=scopeKnowledgeRows([
    {knowledge_base_id:'a',from_scope_id:'parent',inherited:true,can_manage:true},
    {knowledge_base_id:'b',from_scope_id:'current',inherited:false,can_manage:false},
  ],['b','c'],[{id:'a',name:'Inherited'},{id:'b',name:'Both'},{id:'c',name:'Manage only'}])
  assert.deepEqual(rows.map(row=>[row.knowledgeBaseId,row.query,row.managed]),[['a','inherited',false],['b','direct',true],['c','none',true]])
  assert.equal(rows[0]!.name,'Inherited')
})

test('direct binding wins once and missing names never become a fake group name',()=>{
  const rows=scopeKnowledgeRows([
    {knowledge_base_id:'a',from_scope_id:'current',inherited:false,can_manage:false},
    {knowledge_base_id:'a',from_scope_id:'parent',inherited:true,can_manage:false},
  ],[],[])
  assert.equal(rows.length,1);assert.equal(rows[0]!.query,'direct');assert.equal(rows[0]!.sourceScopeId,'current')
  assert.equal(rows[0]!.name,'知识库名称暂不可用')
})

test('scope knowledge filtering searches names and IDs while keeping a stable name order',()=>{
  const rows=scopeKnowledgeRows([],['kb-z','kb-a','kb-b'],[{id:'kb-z',name:'产品乙'},{id:'kb-a',name:'产品甲'},{id:'kb-b',name:'产品丙'}])
  const sorted=filterScopeKnowledgeRows(rows)
  assert.deepEqual(sorted.map(row=>row.name),['产品丙','产品甲','产品乙'])
  assert.deepEqual(filterScopeKnowledgeRows(rows,'kb-z').map(row=>row.knowledgeBaseId),['kb-z'])
  assert.deepEqual(filterScopeKnowledgeRows(rows,'产品甲').map(row=>row.knowledgeBaseId),['kb-a'])
})

test('show a source breakdown only for mixed grants outside edit mode', () => {
  const { global } = createI18n({ legacy: false, locale: 'zh-CN', messages: { 'zh-CN': zh, 'en-US': en } })
  const translate = (key: string, params: Record<string, number> = {}) => global.t('channelTeam.area.' + key, params)
  assert.equal(scopeQueryNote(['a', 'a'], 3, false, translate), '本区直接绑定 1 个知识库，另有 2 个来自主群。')
  for (const [ids, total, editing] of [[[], 2, false], [['a'], 1, false], [['a'], 3, true]] as const) {
    assert.equal(scopeQueryNote(ids, total, editing, translate), '直接绑定优先显示。')
  }
  global.locale.value = 'en-US'
  assert.equal(scopeQueryNote(['a', 'a'], 3, false, translate), 'Direct knowledge bases: 1. From the parent group: 2.')
})
