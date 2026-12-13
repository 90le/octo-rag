const assert = require("node:assert/strict");
const test = require("node:test");
const { createKnowledgeFromURL, knowledgeChat, listKnowledgeBases } = require("../../miniprogram/utils/request");
const { collectAnswerFromSSE, parseSSE } = require("../../miniprogram/utils/sse");
const { normalizeBaseUrl } = require("../../miniprogram/utils/config");
const { getLocale, normalizeLocale, t } = require("../../miniprogram/utils/i18n");

function mockWx(overrides = {}) {
  return {
    getStorageSync() {
      return {};
    },
    setStorageSync() {},
    setTabBarItem() {},
    setNavigationBarTitle() {},
    showToast() {},
    showModal() {},
    switchTab() {},
    request() {},
    ...overrides
  };
}

test("parseSSE extracts event payloads", () => {
  const events = parseSSE('event: message\ndata: {"content":"hi"}\n\n');

  assert.equal(events.length, 1);
  assert.equal(events[0].event, "message");
  assert.equal(events[0].data, '{"content":"hi"}');
});

test("collectAnswerFromSSE joins answer chunks and skips references", () => {
  const raw = [
    'event: message\ndata: {"response_type":"references","content":"skip","done":false}',
    'event: message\ndata: {"response_type":"answer","content":"Hel","done":false}',
    'event: message\ndata: {"response_type":"answer","content":"lo","done":true}'
  ].join("\n\n");

  assert.equal(collectAnswerFromSSE(raw), "Hello");
});

test("normalizeBaseUrl trims trailing slashes", () => {
  assert.equal(normalizeBaseUrl(" https://example.com/// "), "https://example.com");
});

test("i18n defaults to Chinese and supports English", () => {
  assert.equal(normalizeLocale("zh"), "zh");
  assert.equal(normalizeLocale("en"), "en");
  assert.equal(normalizeLocale("fr"), "zh");
  assert.equal(t("tabKnowledge", {}, "zh"), "知识库");
  assert.equal(t("tabKnowledge", {}, "en"), "Knowledge");
  assert.equal(t("loadedKnowledgeBases", { count: 2 }, "zh"), "已加载 2 个知识库。");
  assert.equal(t("loadedKnowledgeBases", { count: 2 }, "en"), "Loaded 2 knowledge bases.");
});

test("getLocale reads stored language preference", () => {
  const originalWx = global.wx;
  try {
    global.wx = mockWx({
      getStorageSync() {
        return { locale: "en" };
      }
    });
    assert.equal(getLocale(), "en");
  } finally {
    global.wx = originalWx;
  }
});

test("API helpers send Octo auth headers", async () => {
  let capturedRequest;
  global.wx = {
    getStorageSync() {
      return {
        apiKey: "sk-test",
        baseUrl: "https://octo.example.com/",
        selectedKnowledgeBaseId: "kb-1"
      };
    },
    request(options) {
      capturedRequest = options;
      options.success({
        statusCode: 200,
        data: {
          data: []
        }
      });
    }
  };

  await listKnowledgeBases();

  assert.equal(capturedRequest.url, "https://octo.example.com/api/v1/knowledge-bases");
  assert.equal(capturedRequest.header["X-API-Key"], "sk-test");
  assert.match(capturedRequest.header["X-Request-ID"], /^mp-/);
});

test("URL import helper posts the selected URL payload", async () => {
  let capturedRequest;
  global.wx = {
    getStorageSync() {
      return {
        apiKey: "sk-test",
        baseUrl: "https://octo.example.com",
        selectedKnowledgeBaseId: "kb-1"
      };
    },
    request(options) {
      capturedRequest = options;
      options.success({
        statusCode: 201,
        data: {
          success: true
        }
      });
    }
  };

  await createKnowledgeFromURL("kb-1", "https://github.com/90le/octo-weknora", true);

  assert.equal(capturedRequest.method, "POST");
  assert.equal(capturedRequest.url, "https://octo.example.com/api/v1/knowledge-bases/kb-1/knowledge/url");
  assert.deepEqual(capturedRequest.data, {
    url: "https://github.com/90le/octo-weknora",
    enable_multimodel: true
  });
});

test("chat helper includes selected knowledge base ids", async () => {
  let capturedRequest;
  global.wx = {
    getStorageSync() {
      return {
        apiKey: "sk-test",
        baseUrl: "https://octo.example.com"
      };
    },
    request(options) {
      capturedRequest = options;
      options.success({
        statusCode: 200,
        data: "event: message\ndata: {}\n\n"
      });
    }
  };

  await knowledgeChat("session-1", "hello", "kb-1");

  assert.equal(capturedRequest.method, "POST");
  assert.equal(capturedRequest.url, "https://octo.example.com/api/v1/knowledge-chat/session-1");
  assert.deepEqual(capturedRequest.data, {
    query: "hello",
    knowledge_base_ids: ["kb-1"]
  });
});

test("knowledge page skips API loading until settings are configured", async () => {
  const calls = [];
  const pageDefinitions = [];
  const originalPage = global.Page;
  const originalWx = global.wx;

  try {
    global.Page = (definition) => {
      pageDefinitions.push(definition);
    };
    global.wx = mockWx({
      getStorageSync() {
        return {};
      },
      request() {
        calls.push("request");
      }
    });

    delete require.cache[require.resolve("../../miniprogram/utils/i18n.js")];
    delete require.cache[require.resolve("../../miniprogram/utils/config.js")];
    delete require.cache[require.resolve("../../miniprogram/pages/index/index.js")];
    require("../../miniprogram/pages/index/index.js");
    const page = {
      data: { ...pageDefinitions[0].data },
      setData(nextData) {
        this.data = { ...this.data, ...nextData };
      }
    };

    await pageDefinitions[0].onShow.call(page);

    assert.equal(page.data.needsSettings, true);
    assert.equal(page.data.knowledgeTitle, "业问 Octo 知识库");
    assert.deepEqual(calls, []);
  } finally {
    global.Page = originalPage;
    global.wx = originalWx;
  }
});

test("knowledge page maps API results to picker labels", async () => {
  const pageDefinitions = [];
  const originalPage = global.Page;
  const originalWx = global.wx;
  let savedSettings;

  try {
    global.Page = (definition) => {
      pageDefinitions.push(definition);
    };
    global.wx = mockWx({
      getStorageSync() {
        return {
          apiKey: "sk-test",
          baseUrl: "https://octo.example.com",
          locale: "en"
        };
      },
      request(options) {
        options.success({
          statusCode: 200,
          data: {
            data: [
              { id: "kb-1", name: "Compliance KB" },
              { id: "kb-2", name: "Docs KB" }
            ]
          }
        });
      },
      setStorageSync(key, value) {
        savedSettings = { key, value };
      }
    });

    delete require.cache[require.resolve("../../miniprogram/utils/i18n.js")];
    delete require.cache[require.resolve("../../miniprogram/utils/config.js")];
    delete require.cache[require.resolve("../../miniprogram/pages/index/index.js")];
    require("../../miniprogram/pages/index/index.js");
    const page = {
      data: { ...pageDefinitions[0].data },
      setData(nextData) {
        this.data = { ...this.data, ...nextData };
      }
    };

    await pageDefinitions[0].loadKnowledgeBases.call(page);

    assert.deepEqual(page.data.knowledgeBaseNames, ["Compliance KB", "Docs KB"]);
    assert.equal(page.data.selectedKnowledgeBaseId, "kb-1");
    assert.equal(page.data.selectedKnowledgeBaseName, "Compliance KB");
    assert.equal(page.data.statusMessage, "Loaded 2 knowledge bases.");
    assert.equal(savedSettings.value.selectedKnowledgeBaseId, "kb-1");
  } finally {
    global.Page = originalPage;
    global.wx = originalWx;
  }
});

test("a client upgrade keeps the existing WeChat settings intact", () => {
  const previous = { App: global.App, wx: global.wx };
  const stored = { apiKey: "fixture", baseUrl: "https://octo.example.com", locale: "en", selectedKnowledgeBaseId: "kb-1" };
  try {
    let app;
    global.App = (definition) => { app = definition; };
    global.wx = mockWx({
      getStorageSync(key) {
        assert.equal(key, "weknora_settings");
        return stored;
      },
      setStorageSync() {
        assert.fail("opening the branded app must preserve the existing connection");
      }
    });
    delete require.cache[require.resolve("../../miniprogram/app.js")];
    require("../../miniprogram/app.js");
    app.onLaunch();
    assert.deepEqual(require("../../miniprogram/utils/config").getSettings(), stored);
  } finally {
    Object.assign(global, previous);
  }
});

test("Octo page defaults, runtime language switch and native navigation stay in sync", () => {
  const previous = { Page: global.Page, wx: global.wx };
  try {
    const { MESSAGES } = require("../../miniprogram/utils/i18n");
    const manifest = require("../../miniprogram/app.json");
    assert.equal(manifest.window.navigationBarTitleText, "业问 Octo");
    assert.deepEqual(Object.keys(MESSAGES.zh).sort(), Object.keys(MESSAGES.en).sort());
    assert.equal(MESSAGES.zh.urlPlaceholder, "https://github.com/90le/octo-weknora");
    assert.equal(MESSAGES.en.urlPlaceholder, MESSAGES.zh.urlPlaceholder);
    assert.equal(MESSAGES.en.apiBaseUrlPlaceholder, "https://octo.example.com");

    let stored = { locale: "zh" };
    let title;
    const tabLabels = [];
    global.wx = mockWx({
      getStorageSync() { return stored; },
      setStorageSync(key, value) { stored = value; },
      setNavigationBarTitle(options) { title = options.title; },
      setTabBarItem(item) { tabLabels[item.index] = item.text; },
      request() { assert.fail("no API access during a locale change"); }
    });

    const pages = {};
    for (const [page, nav, label, key] of [
      ["index", "navKnowledge", "knowledgeTitle", "knowledgeTitle"],
      ["chat", "navChat", "askText", "askOcto"],
      ["settings", "navSettings", "settingsTitle", "settingsTitle"]
    ]) {
      const path = "../../miniprogram/pages/"+page+"/"+page;
      const config = require(path + ".json");
      assert.equal(config.navigationBarTitleText, MESSAGES.zh[nav]);
      global.Page = (definition) => {
        pages[page] = {
          ...definition,
          data: { ...definition.data },
          setData(values) { Object.assign(this.data, values); }
        };
      };
      delete require.cache[require.resolve(path+".js")];
      require(path+".js");
      assert.equal(pages[page].data[label], MESSAGES.zh[key]);
      pages[page].onLoad();
      pages[page].onShow();
      assert.equal(title, MESSAGES.zh[nav]);
      assert.equal(pages[page].data[label], MESSAGES.zh[key]);
    }
    assert.deepEqual(tabLabels, ["知识库","问答","设置"]);

    pages.settings.onLanguageChange({ detail: { value: "1" } });
    assert.equal(stored.locale, "en");
    assert.equal(title,"Octo · Settings");
    assert.equal(pages.settings.data.settingsTitle,"Connect to Octo");
    pages.chat.onShow();
    assert.equal(title, "Octo · Chat");
    assert.equal(pages.chat.data.askText, "Ask Octo");
    pages.index.onShow();
    assert.equal(title, "Octo · Knowledge");
    assert.equal(pages.index.data.knowledgeTitle,"Octo Knowledge Bases");
    assert.deepEqual(tabLabels, ["Knowledge","Chat","Settings"]);
  } finally {
    Object.assign(global,previous);
  }
});

test("the Mini Program uses the same official mark as the web client", () => {
  const fs = require("node:fs");
  const path = require("node:path");
  const read = (name) => fs.readFileSync(path.join(__dirname, "../..", name));
  assert.deepEqual(read("miniprogram/assets/yewen-touch.png"),read("frontend/public/brand/yewen-touch.png"));
});
