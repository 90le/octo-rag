# 业问 Octo 微信小程序

秒针（Miaozhen）的业问 Octo 小程序可以在微信中选择知识库、导入网页并针对所选知识库提问。支持中文和英文。

## 配置与使用

1. 在微信开发者工具中打开 `miniprogram/`。核对项目归属和 AppID。使用自己的小程序时，将 `project.private.config.json.example` 复制为 `project.private.config.json` 并填写自己的 AppID。该私有文件已被 Git 忽略。
2. 打开「设置」，填入业问 API 地址（如 `https://octo.example.com`）和租户设置页提供的 API Key。不要把密钥写入源码或项目配置。
3. 点击「保存设置」，回到「知识库」选择目标知识库。
4. 填写网页地址并点击「导入链接」，或在「问答」中输入问题。问答接口返回 SSE，小程序收到完整响应后合并 `answer` 片段。
5. 在「设置」切换语言。页面文案、导航标题和底部标签均随所选语言更新。

## 兼容与开发

- 旧版连接、语言和所选知识库仍从本机的 `weknora_settings` 读取，无需重新输入。设置和接口定义分别位于 `utils/config.js` 与 `utils/request.js`。
- 中英文文案集中在 `utils/i18n.js`，页面首次渲染与切换语言复用同一套文案。首页使用仓库中的业问标志 `frontend/public/brand/yewen-touch.png`。
- 首次启动的默认地址用于开发机调试。手机调试应使用设备可访问的测试域名。上线前应在小程序后台把实际 HTTPS 域名加入合法请求域名列表。
- 在仓库根目录运行 `npm --prefix miniprogram test`。测试使用模拟的微信接口，无需真实 AppID 或租户密钥。
