const { STORAGE_KEY } = require("./utils/config");

App({
  onLaunch() {
    const settings = wx.getStorageSync(STORAGE_KEY);
    if (!settings) {
      wx.setStorageSync(STORAGE_KEY, {
        baseUrl: "http://localhost:8080",
        apiKey: "",
        selectedKnowledgeBaseId: "",
        locale: "zh"
      });
    }
  }
});
