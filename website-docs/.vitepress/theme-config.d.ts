import 'vitepress'

declare module 'vitepress/dist/client/theme-default/config' {
  export interface ThemeConfig {
    /** 文档站点展示的 Octo 版本（来自 website-docs/VERSION） */
    octoVersion?: string
  }
}
