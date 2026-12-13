import common from './zh-TW/common.ts'
import auth from './zh-TW/auth.ts'
import chat from './zh-TW/chat.ts'
import agent from './zh-TW/agent.ts'
import knowledge from './zh-TW/knowledge.ts'
import datasource from './zh-TW/datasource.ts'
import model from './zh-TW/model.ts'
import settings from './zh-TW/settings.ts'
import system from './zh-TW/system.ts'
import octo from './zh-TW/octo.ts'
import agentTeam from './zh-TW/agentTeam.ts'
import channelTeam from './zh-TW/channelTeam.ts'
import teamActivity from './zh-TW/teamActivity.ts'

export default {
  ...common,
  ...auth,
  ...chat,
  ...agent,
  ...knowledge,
  ...datasource,
  ...model,
  ...settings,
  ...system,
  ...octo,
  ...agentTeam,
  ...channelTeam,
  ...teamActivity,
}
