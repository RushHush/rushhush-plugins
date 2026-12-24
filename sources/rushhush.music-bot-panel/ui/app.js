(function () {
  "use strict";

  const PARSER = window.MusicBotParser;
  const BRIDGE = window.RushHushPluginBridge || null;

  const FAVORITES_KEY = "favorites.v1";
  const HISTORY_KEY = "history.v1";
  const MAX_FAVORITES = 60;
  const MAX_HISTORY = 20;
  const MAX_KEY_VALUE_BYTES = 64 * 1024;
  const MAX_LOGS = 40;
  const RATE_LIMIT_MAX = 5;
  const RATE_LIMIT_WINDOW_MS = 10000;
  const SLOT_ID = "VoiceDockAction";

  const STATE_META = Object.freeze({
    playing: Object.freeze({ label: "播放中", badgeClass: "mb-badge mb-badge-live" }),
    paused: Object.freeze({ label: "已暂停", badgeClass: "mb-badge mb-badge-preview" }),
    stopped: Object.freeze({ label: "已停止", badgeClass: "mb-badge mb-badge-neutral" })
  });

  const DEMO_FAVORITES = Object.freeze([
    Object.freeze({ title: "Night Drive (演示)", source: "demo/night-drive.opus", addedAt: "" }),
    Object.freeze({ title: "Boss Theme Loop (演示)", source: "demo/boss-theme.opus", addedAt: "" })
  ]);

  const encoder = typeof TextEncoder === "function" ? new TextEncoder() : null;

  const state = {
    bridgeReady: false,
    previewMode: false,
    granted: new Set(),
    currentChannel: null,
    voiceState: null,
    bot: PARSER.createEmptyBotState(),
    favorites: [],
    history: [],
    activeTab: "favorites",
    logs: [],
    sendTimestamps: [],
    lastSlotBadge: undefined,
    toastTimer: null,
    feedbackTimer: null
  };

  const els = {
    badgeEnv: document.getElementById("badge-env"),
    badgeChannel: document.getElementById("badge-channel"),
    badgeBotState: document.getElementById("badge-bot-state"),
    banner: document.getElementById("banner"),
    toast: document.getElementById("toast"),
    eqBars: document.getElementById("eq-bars"),
    badgeLoop: document.getElementById("badge-loop"),
    syncMeta: document.getElementById("sync-meta"),
    nowTitle: document.getElementById("now-title"),
    btnRefreshQueue: document.getElementById("btn-refresh-queue"),
    btnPause: document.getElementById("btn-pause"),
    btnResume: document.getElementById("btn-resume"),
    btnSkip: document.getElementById("btn-skip"),
    btnStop: document.getElementById("btn-stop"),
    loopBtns: Array.from(document.querySelectorAll(".mb-seg-btn")),
    playForm: document.getElementById("play-form"),
    inputSource: document.getElementById("input-source"),
    inputTitle: document.getElementById("input-title"),
    btnPlay: document.getElementById("btn-play"),
    btnSaveFav: document.getElementById("btn-save-fav"),
    formFeedback: document.getElementById("form-feedback"),
    queueCount: document.getElementById("queue-count"),
    queueList: document.getElementById("queue-list"),
    queueEmpty: document.getElementById("queue-empty"),
    tabFavorites: document.getElementById("tab-favorites"),
    tabHistory: document.getElementById("tab-history"),
    favCount: document.getElementById("fav-count"),
    histCount: document.getElementById("hist-count"),
    storageHint: document.getElementById("storage-hint"),
    savedList: document.getElementById("saved-list"),
    savedEmpty: document.getElementById("saved-empty"),
    logList: document.getElementById("log-list"),
    logEmpty: document.getElementById("log-empty"),
    btnClearLog: document.getElementById("btn-clear-log")
  };

  function utf8ByteLength(str) {
    if (encoder) {
      return encoder.encode(str).length;
    }
    return unescape(encodeURIComponent(str)).length;
  }

  function formatTime(date) {
    const pad = function (n) { return String(n).padStart(2, "0"); };
    return pad(date.getHours()) + ":" + pad(date.getMinutes()) + ":" + pad(date.getSeconds());
  }

  function hasPerm(perm) {
    return state.bridgeReady && state.granted.has(perm);
  }

  function bridgeCall(method, params) {
    if (!BRIDGE || typeof BRIDGE.call !== "function") {
      return Promise.reject(new Error("BRIDGE_UNAVAILABLE"));
    }
    return BRIDGE.call(method, params || {});
  }

  function applyThemeVariables(variables) {
    if (!variables || typeof variables !== "object") return;
    const root = document.documentElement;
    Object.keys(variables).forEach(function (name) {
      if (name.startsWith("--rh-") && typeof variables[name] === "string") {
        root.style.setProperty(name, variables[name]);
      }
    });
  }

  function showToast(text, kind, durationMs) {
    if (!els.toast) return;
    if (state.toastTimer !== null) {
      window.clearTimeout(state.toastTimer);
      state.toastTimer = null;
    }
    if (!text) {
      els.toast.hidden = true;
      els.toast.textContent = "";
      els.toast.classList.remove("is-ok", "is-warn", "is-error");
      return;
    }
    els.toast.hidden = false;
    els.toast.textContent = text;
    els.toast.classList.remove("is-ok", "is-warn", "is-error");
    if (kind) {
      els.toast.classList.add("is-" + kind);
    }
    state.toastTimer = window.setTimeout(function () {
      els.toast.hidden = true;
      state.toastTimer = null;
    }, durationMs || 3200);
  }

  function showFormFeedback(text, kind) {
    if (state.feedbackTimer !== null) {
      window.clearTimeout(state.feedbackTimer);
      state.feedbackTimer = null;
    }
    els.formFeedback.textContent = text || "";
    els.formFeedback.classList.remove("is-ok", "is-error");
    if (kind) {
      els.formFeedback.classList.add("is-" + kind);
    }
    if (text) {
      state.feedbackTimer = window.setTimeout(function () {
        els.formFeedback.textContent = "";
        els.formFeedback.classList.remove("is-ok", "is-error");
        state.feedbackTimer = null;
      }, 3600);
    }
  }

  function pushLog(kind, text) {
    state.logs.unshift({
      time: formatTime(new Date()),
      kind: kind,
      text: String(text || "")
    });
    if (state.logs.length > MAX_LOGS) {
      state.logs.length = MAX_LOGS;
    }
    renderLogs();
  }

  function updateHostSlotBadge() {
    if (!hasPerm("ui.slots")) return;
    let badge = "";
    if (state.bot.state === "playing") {
      badge = "播放中";
    } else if (state.bot.state === "paused") {
      badge = "已暂停";
    }
    if (badge === state.lastSlotBadge) return;
    state.lastSlotBadge = badge;
    const payload = {
      slot: SLOT_ID,
      label: "音乐台"
    };
    if (badge) {
      payload.badge = badge;
    }
    bridgeCall("ui.updateSlot", payload).catch(function () {});
  }

  function normalizeSavedList(raw, maxLen) {
    if (!Array.isArray(raw)) return [];
    const seen = new Set();
    const out = [];
    for (let i = 0; i < raw.length && out.length < maxLen; i += 1) {
      const item = raw[i];
      if (!item || typeof item !== "object") continue;
      const source = typeof item.source === "string" ? item.source.trim() : "";
      if (!source || seen.has(source)) continue;
      seen.add(source);
      const title = typeof item.title === "string" && item.title.trim()
        ? item.title.trim().slice(0, 80)
        : PARSER.deriveTitleFromSource(source);
      out.push({
        title: title,
        source: source,
        addedAt: typeof item.addedAt === "string" ? item.addedAt : ""
      });
    }
    return out;
  }

  function loadStorage() {
    if (!hasPerm("storage.kv")) {
      if (state.previewMode) {
        state.favorites = DEMO_FAVORITES.map(function (it) { return Object.assign({}, it); });
        els.storageHint.textContent = "演示模式";
      }
      return Promise.resolve();
    }
    els.storageHint.textContent = "storage.kv";
    return Promise.all([
      bridgeCall("storage.get", { key: FAVORITES_KEY })
        .then(function (res) {
          state.favorites = normalizeSavedList(res && res.value, MAX_FAVORITES);
        })
        .catch(function () {}),
      bridgeCall("storage.get", { key: HISTORY_KEY })
        .then(function (res) {
          state.history = normalizeSavedList(res && res.value, MAX_HISTORY);
        })
        .catch(function () {})
    ]);
  }

  function saveList(key, list, maxLen) {
    if (!hasPerm("storage.kv")) {
      return Promise.resolve(true);
    }
    const trimmed = list.slice(0, maxLen);
    while (trimmed.length > 0 && utf8ByteLength(JSON.stringify(trimmed)) > MAX_KEY_VALUE_BYTES - 1024) {
      trimmed.pop();
    }
    return bridgeCall("storage.set", { key: key, value: trimmed })
      .then(function () { return true; })
      .catch(function (err) {
        showToast("保存失败：" + (err && err.message ? err.message : String(err)), "error");
        return false;
      });
  }

  function addHistoryItem(source, title) {
    const entry = {
      title: (title || PARSER.deriveTitleFromSource(source)).slice(0, 80),
      source: source,
      addedAt: new Date().toISOString()
    };
    state.history = [entry]
      .concat(state.history.filter(function (it) { return it.source !== source; }))
      .slice(0, MAX_HISTORY);
    renderSavedList();
    saveList(HISTORY_KEY, state.history, MAX_HISTORY);
  }

  function addFavoriteItem(source, title) {
    const cleanTitle = (title || PARSER.deriveTitleFromSource(source)).slice(0, 80);
    const existingIdx = state.favorites.findIndex(function (it) { return it.source === source; });
    if (existingIdx >= 0) {
      state.favorites[existingIdx] = {
        title: cleanTitle,
        source: source,
        addedAt: state.favorites[existingIdx].addedAt || new Date().toISOString()
      };
      renderSavedList();
      saveList(FAVORITES_KEY, state.favorites, MAX_FAVORITES);
      showFormFeedback("已更新收藏名称。", "ok");
      return;
    }
    if (state.favorites.length >= MAX_FAVORITES) {
      showFormFeedback("收藏已达上限（" + MAX_FAVORITES + " 首），请先移除部分曲目。", "error");
      return;
    }
    state.favorites.unshift({
      title: cleanTitle,
      source: source,
      addedAt: new Date().toISOString()
    });
    renderSavedList();
    saveList(FAVORITES_KEY, state.favorites, MAX_FAVORITES);
    showFormFeedback("已加入收藏歌单。", "ok");
  }

  function removeFavoriteItem(source) {
    state.favorites = state.favorites.filter(function (it) { return it.source !== source; });
    renderSavedList();
    saveList(FAVORITES_KEY, state.favorites, MAX_FAVORITES);
  }

  function removeHistoryItem(source) {
    state.history = state.history.filter(function (it) { return it.source !== source; });
    renderSavedList();
    saveList(HISTORY_KEY, state.history, MAX_HISTORY);
  }

  function renderStatusBadges() {
    if (state.previewMode) {
      els.badgeEnv.textContent = "预览模式";
      els.badgeEnv.className = "mb-badge mb-badge-preview";
    } else if (state.bridgeReady) {
      els.badgeEnv.textContent = "已连接宿主";
      els.badgeEnv.className = "mb-badge mb-badge-live";
    } else {
      els.badgeEnv.textContent = "未连接";
      els.badgeEnv.className = "mb-badge mb-badge-neutral";
    }

    if (state.currentChannel && state.currentChannel.name) {
      const kindLabel = state.currentChannel.kind === "voice" ? "语音" : "文字";
      els.badgeChannel.textContent = kindLabel + ": " + state.currentChannel.name;
      els.badgeChannel.className = state.currentChannel.kind === "voice"
        ? "mb-badge mb-badge-live"
        : "mb-badge mb-badge-info";
    } else {
      els.badgeChannel.textContent = "未选择频道";
      els.badgeChannel.className = "mb-badge mb-badge-neutral";
    }

    const stMeta = STATE_META[state.bot.state] || STATE_META.stopped;
    els.badgeBotState.textContent = stMeta.label;
    els.badgeBotState.className = stMeta.badgeClass;

    updateChannelWarningBanner();
  }

  function updateChannelWarningBanner() {
    if (state.previewMode) {
      els.banner.hidden = false;
      els.banner.classList.remove("is-error");
      els.banner.textContent = "当前为浏览器预览模式，所有控制指令仅在本地模拟。安装到 RushHush 桌面端后即可控制服务端 rushhush.music-bot。";
      return;
    }

    if (!state.currentChannel) {
      els.banner.hidden = false;
      els.banner.classList.remove("is-error");
      els.banner.textContent = "未获取到当前上下文频道：请在主界面左侧点击你要点歌的语音频道。";
      return;
    }

    const ctxId = state.currentChannel.id;
    const voiceId = state.voiceState && state.voiceState.inVoice ? state.voiceState.channelId : null;
    if (state.currentChannel.kind !== "voice") {
      els.banner.hidden = false;
      els.banner.classList.remove("is-error");
      els.banner.textContent = "当前选中频道「" + state.currentChannel.name + "」不是语音频道。请在主界面左侧切换到目标语音频道后再点歌，否则 Music Bot 会加入该文字频道 ID。";
      return;
    }

    if (voiceId && voiceId !== ctxId) {
      els.banner.hidden = false;
      els.banner.classList.remove("is-error");
      els.banner.textContent = "你当前所在语音频道与选中的上下文频道不一致，请点击正在收听的语音频道以确保声音同步。";
      return;
    }

    if (!hasPerm("message.send")) {
      els.banner.hidden = false;
      els.banner.classList.add("is-error");
      els.banner.textContent = "缺少 message.send 权限，无法向频道发送音乐控制指令。";
      return;
    }

    els.banner.hidden = true;
    els.banner.textContent = "";
    els.banner.classList.remove("is-error");
  }

  function renderBotState() {
    const st = state.bot;
    els.eqBars.classList.toggle("is-playing", st.state === "playing");
    els.eqBars.classList.toggle("is-paused", st.state === "paused");

    els.nowTitle.textContent = st.current || "暂无播放曲目";
    els.badgeLoop.textContent = "循环: " + st.loopMode;
    els.badgeLoop.className = st.loopMode === "off"
      ? "mb-badge mb-badge-neutral"
      : "mb-badge mb-badge-info";

    if (st.lastUpdatedAt) {
      const dt = new Date(st.lastUpdatedAt);
      const label = Number.isNaN(dt.getTime()) ? st.lastUpdatedAt : formatTime(dt);
      els.syncMeta.textContent = (st.synced ? "已同步 " : "更新 ") + label;
    } else {
      els.syncMeta.textContent = "未同步";
    }

    els.loopBtns.forEach(function (btn) {
      btn.classList.toggle("is-active", btn.dataset.loop === st.loopMode);
    });

    renderStatusBadges();
    renderQueue();
    updateHostSlotBadge();
  }

  function createActionButton(text, className, onClick) {
    const btn = document.createElement("button");
    btn.type = "button";
    btn.className = className;
    btn.textContent = text;
    btn.addEventListener("click", onClick);
    return btn;
  }

  function renderQueue() {
    els.queueList.textContent = "";
    const items = [];
    if (state.bot.current) {
      items.push({ kind: "now", label: "NOW", title: state.bot.current });
    }
    state.bot.queue.forEach(function (title, idx) {
      items.push({ kind: "next", label: String(idx + 1), title: title });
    });

    els.queueCount.textContent = state.bot.queue.length + " 首待播";

    if (items.length === 0) {
      els.queueEmpty.hidden = false;
      return;
    }
    els.queueEmpty.hidden = true;

    items.forEach(function (item) {
      const row = document.createElement("div");
      row.className = "mb-item" + (item.kind === "now" ? " is-now" : "");
      row.setAttribute("role", "listitem");

      const main = document.createElement("div");
      main.className = "mb-item-main";

      const idxEl = document.createElement("span");
      idxEl.className = "mb-item-idx";
      idxEl.textContent = item.label;

      const textWrap = document.createElement("div");
      textWrap.className = "mb-item-text";

      const titleEl = document.createElement("div");
      titleEl.className = "mb-item-title";
      titleEl.textContent = item.title;
      titleEl.title = item.title;

      textWrap.appendChild(titleEl);
      main.appendChild(idxEl);
      main.appendChild(textWrap);
      row.appendChild(main);
      els.queueList.appendChild(row);
    });
  }

  function renderSavedList() {
    els.favCount.textContent = String(state.favorites.length);
    els.histCount.textContent = String(state.history.length);
    els.tabFavorites.classList.toggle("is-active", state.activeTab === "favorites");
    els.tabFavorites.setAttribute("aria-selected", String(state.activeTab === "favorites"));
    els.tabHistory.classList.toggle("is-active", state.activeTab === "history");
    els.tabHistory.setAttribute("aria-selected", String(state.activeTab === "history"));

    const list = state.activeTab === "favorites" ? state.favorites : state.history;
    els.savedList.textContent = "";

    if (list.length === 0) {
      els.savedEmpty.hidden = false;
      els.savedEmpty.textContent = state.activeTab === "favorites"
        ? "暂无收藏曲目。点歌时填写链接并点击「仅收藏」或从最近记录中添加。"
        : "暂无最近点歌记录。";
      return;
    }
    els.savedEmpty.hidden = true;

    list.forEach(function (item) {
      const row = document.createElement("div");
      row.className = "mb-item";
      row.setAttribute("role", "listitem");

      const main = document.createElement("div");
      main.className = "mb-item-main";

      const textWrap = document.createElement("div");
      textWrap.className = "mb-item-text";

      const titleEl = document.createElement("div");
      titleEl.className = "mb-item-title";
      titleEl.textContent = item.title;
      titleEl.title = item.title;

      const subEl = document.createElement("div");
      subEl.className = "mb-item-sub";
      subEl.textContent = item.source;
      subEl.title = item.source;

      textWrap.appendChild(titleEl);
      textWrap.appendChild(subEl);
      main.appendChild(textWrap);

      const actions = document.createElement("div");
      actions.className = "mb-item-actions";
      actions.appendChild(createActionButton("播放", "mb-btn mb-btn-primary mb-btn-sm", function () {
        sendPlaySource(item.source, item.title);
      }));

      if (state.activeTab === "history") {
        actions.appendChild(createActionButton("收藏", "mb-btn mb-btn-secondary mb-btn-sm", function () {
          addFavoriteItem(item.source, item.title);
        }));
        actions.appendChild(createActionButton("移除", "mb-btn mb-btn-ghost mb-btn-sm", function () {
          removeHistoryItem(item.source);
        }));
      } else {
        actions.appendChild(createActionButton("删除", "mb-btn mb-btn-ghost mb-btn-sm", function () {
          removeFavoriteItem(item.source);
        }));
      }

      row.appendChild(main);
      row.appendChild(actions);
      els.savedList.appendChild(row);
    });
  }

  function renderLogs() {
    els.logList.textContent = "";
    if (state.logs.length === 0) {
      els.logEmpty.hidden = false;
      return;
    }
    els.logEmpty.hidden = true;
    state.logs.forEach(function (entry) {
      const row = document.createElement("div");
      row.className = "mb-log-row is-" + entry.kind;

      const timeEl = document.createElement("span");
      timeEl.className = "mb-log-time";
      timeEl.textContent = entry.time;

      const textEl = document.createElement("span");
      textEl.className = "mb-log-text";
      textEl.textContent = entry.text;

      row.appendChild(timeEl);
      row.appendChild(textEl);
      els.logList.appendChild(row);
    });
  }

  function handleBotReplyText(text, createdAt) {
    const parsed = PARSER.parseMusicBotMessage(text, state.bot, createdAt || new Date().toISOString());
    if (!parsed.matched) return;
    state.bot = parsed.state;
    if (parsed.isError) {
      pushLog("error", text);
      showToast("Music Bot 错误：" + parsed.errorText, "error", 4500);
    } else {
      pushLog("bot", text);
    }
    renderBotState();
  }

  function checkClientRateLimit() {
    const now = Date.now();
    state.sendTimestamps = state.sendTimestamps.filter(function (ts) {
      return now - ts < RATE_LIMIT_WINDOW_MS;
    });
    if (state.sendTimestamps.length >= RATE_LIMIT_MAX) {
      showToast("操作过快，请稍候几秒再试（每 10 秒最多 5 条指令）。", "warn");
      return false;
    }
    state.sendTimestamps.push(now);
    return true;
  }

  function simulateDemoCommand(command) {
    const parts = command.split(" ");
    const cmd = parts[0].toLowerCase();
    const arg = command.slice(cmd.length).trim();

    if (cmd === "/play") {
      const title = PARSER.deriveTitleFromSource(arg);
      if (!state.bot.current) {
        handleBotReplyText("Playing: " + title);
      } else {
        handleBotReplyText("Queued (#" + (state.bot.queue.length + 1) + "): " + title);
      }
    } else if (cmd === "/pause") {
      if (!state.bot.current) handleBotReplyText("Nothing is currently playing.");
      else if (state.bot.state === "paused") handleBotReplyText("Playback is already paused.");
      else handleBotReplyText("Playback paused.");
    } else if (cmd === "/resume") {
      if (!state.bot.current) handleBotReplyText("Nothing is currently playing.");
      else if (state.bot.state === "playing") handleBotReplyText("Playback is already running.");
      else handleBotReplyText("Playback resumed.");
    } else if (cmd === "/skip") {
      if (!state.bot.current) {
        handleBotReplyText("Nothing is currently playing.");
      } else {
        const old = state.bot.current;
        handleBotReplyText("Skipped: " + old);
        if (state.bot.queue.length > 0) {
          handleBotReplyText("Now playing: " + state.bot.queue[0]);
        } else {
          handleBotReplyText("Stopped playback and cleared queue.");
        }
      }
    } else if (cmd === "/stop") {
      handleBotReplyText("Stopped playback and cleared queue.");
    } else if (cmd === "/loop") {
      if (arg === "off" || arg === "one" || arg === "all") {
        handleBotReplyText("Loop mode set to " + arg + ".");
      } else {
        handleBotReplyText("Loop mode: " + state.bot.loopMode);
      }
    } else if (cmd === "/queue") {
      const lines = ["State: " + state.bot.state + " | Loop: " + state.bot.loopMode];
      if (state.bot.current) {
        lines.push("Now playing: " + state.bot.current);
      }
      if (state.bot.queue.length === 0) {
        lines.push(state.bot.current ? "Up next: (empty)" : "Queue is empty.");
      } else {
        lines.push("Up next:");
        state.bot.queue.forEach(function (t, i) {
          lines.push((i + 1) + ". " + t);
        });
      }
      handleBotReplyText(lines.join("\n"));
    }
  }

  function sendCommand(command) {
    if (!checkClientRateLimit()) return Promise.resolve(false);
    pushLog("cmd", "> " + command);

    if (state.previewMode) {
      simulateDemoCommand(command);
      return Promise.resolve(true);
    }

    if (!hasPerm("message.send")) {
      showToast("缺少 message.send 权限，无法发送指令。", "error");
      return Promise.resolve(false);
    }

    if (!state.currentChannel) {
      showToast("请先在主界面左侧选择一个频道。", "warn");
      return Promise.resolve(false);
    }

    return bridgeCall("message.send", { content: command })
      .then(function () {
        return true;
      })
      .catch(function (err) {
        const msg = err && err.message ? err.message : String(err);
        pushLog("error", "发送失败: " + msg);
        showToast("指令发送失败：" + msg, "error", 4200);
        return false;
      });
  }

  function sendPlaySource(rawSource, customTitle) {
    const check = PARSER.validatePlayInput(rawSource);
    if (!check.ok) {
      showFormFeedback(check.error, "error");
      showToast(check.error, "warn");
      return;
    }
    const label = (customTitle || "").trim() || check.title;
    sendCommand("/play " + check.source).then(function (ok) {
      if (ok) {
        addHistoryItem(check.source, label);
        showFormFeedback("已发送点歌指令：" + label, "ok");
      }
    });
  }

  function hydrateFromRecentMessages() {
    if (!hasPerm("message.read")) {
      return Promise.resolve();
    }
    return bridgeCall("message.list", { limit: 30 })
      .then(function (res) {
        const messages = res && Array.isArray(res.messages) ? res.messages : [];
        const hydrated = PARSER.hydrateStateFromMessages(messages);
        state.bot = hydrated.state;
        renderBotState();
      })
      .catch(function () {});
  }

  function bindUiEvents() {
    els.btnRefreshQueue.addEventListener("click", function () {
      sendCommand("/queue");
    });
    els.btnPause.addEventListener("click", function () {
      sendCommand("/pause");
    });
    els.btnResume.addEventListener("click", function () {
      sendCommand("/resume");
    });
    els.btnSkip.addEventListener("click", function () {
      sendCommand("/skip");
    });
    els.btnStop.addEventListener("click", function () {
      sendCommand("/stop");
    });

    els.loopBtns.forEach(function (btn) {
      btn.addEventListener("click", function () {
        const mode = btn.dataset.loop;
        if (mode === "off" || mode === "one" || mode === "all") {
          sendCommand("/loop " + mode);
        }
      });
    });

    els.playForm.addEventListener("submit", function (ev) {
      ev.preventDefault();
      const rawSource = els.inputSource.value;
      const customTitle = els.inputTitle.value;
      const check = PARSER.validatePlayInput(rawSource);
      if (!check.ok) {
        showFormFeedback(check.error, "error");
        return;
      }
      sendCommand("/play " + check.source).then(function (ok) {
        if (ok) {
          addHistoryItem(check.source, customTitle.trim() || check.title);
          els.inputSource.value = "";
          els.inputTitle.value = "";
          showFormFeedback("已发送点歌指令：" + (customTitle.trim() || check.title), "ok");
        }
      });
    });

    els.btnSaveFav.addEventListener("click", function () {
      const check = PARSER.validatePlayInput(els.inputSource.value);
      if (!check.ok) {
        showFormFeedback(check.error, "error");
        return;
      }
      addFavoriteItem(check.source, els.inputTitle.value.trim() || check.title);
      els.inputSource.value = "";
      els.inputTitle.value = "";
    });

    els.tabFavorites.addEventListener("click", function () {
      state.activeTab = "favorites";
      renderSavedList();
    });
    els.tabHistory.addEventListener("click", function () {
      state.activeTab = "history";
      renderSavedList();
    });

    els.btnClearLog.addEventListener("click", function () {
      state.logs = [];
      renderLogs();
    });
  }

  function enterPreviewMode(bannerText) {
    state.bridgeReady = false;
    state.previewMode = true;
    state.favorites = DEMO_FAVORITES.map(function (it) { return Object.assign({}, it); });
    els.storageHint.textContent = "演示模式";
    renderBotState();
    renderSavedList();
    renderLogs();
    if (bannerText) {
      els.banner.hidden = false;
      els.banner.classList.add("is-error");
      els.banner.textContent = bannerText;
    }
  }

  function initBridge() {
    if (!BRIDGE || typeof BRIDGE.ready !== "function" || typeof BRIDGE.call !== "function") {
      enterPreviewMode();
      return;
    }

    BRIDGE.on("theme.changed", function (data) {
      if (data && data.variables) {
        applyThemeVariables(data.variables);
      }
    });

    BRIDGE.on("window.visibilityChanged", function (data) {
      const hidden = Boolean(data && data.visible === false);
      document.documentElement.dataset.windowHidden = String(hidden);
    });

    BRIDGE.on("bridge.closing", function () {
      if (state.toastTimer !== null) {
        window.clearTimeout(state.toastTimer);
        state.toastTimer = null;
      }
      if (state.feedbackTimer !== null) {
        window.clearTimeout(state.feedbackTimer);
        state.feedbackTimer = null;
      }
    });

    BRIDGE.on("channel.currentChanged", function (data) {
      state.currentChannel = data && data.channel ? data.channel : null;
      state.bot = PARSER.createEmptyBotState();
      renderBotState();
      hydrateFromRecentMessages();
    });

    BRIDGE.on("voice.stateChanged", function (data) {
      state.voiceState = data || null;
      renderStatusBadges();
    });

    BRIDGE.on("message.created", function (data) {
      const msg = data && data.message ? data.message : null;
      if (!PARSER.isMusicBotMessage(msg)) return;
      handleBotReplyText(msg.content, msg.createdAt || null);
    });

    BRIDGE.ready()
      .then(function (ctx) {
        state.bridgeReady = true;
        state.previewMode = false;
        const perms = ctx && Array.isArray(ctx.grantedPermissions) ? ctx.grantedPermissions : [];
        state.granted = new Set(perms);
        if (ctx && ctx.theme && ctx.theme.variables) {
          applyThemeVariables(ctx.theme.variables);
        }

        bridgeCall("window.setTitle", { title: "Music Bot 控制台" }).catch(function () {});

        const tasks = [loadStorage()];
        if (hasPerm("channel.read")) {
          tasks.push(
            bridgeCall("channel.getCurrent", {})
              .then(function (res) {
                state.currentChannel = res && res.channel ? res.channel : null;
              })
              .catch(function () {})
          );
        }
        if (hasPerm("voice.state")) {
          tasks.push(
            bridgeCall("voice.getState", {})
              .then(function (res) {
                state.voiceState = res || null;
              })
              .catch(function () {})
          );
        }

        return Promise.all(tasks).then(function () {
          return hydrateFromRecentMessages();
        });
      })
      .then(function () {
        renderBotState();
        renderSavedList();
        renderLogs();
        updateHostSlotBadge();
      })
      .catch(function (err) {
        enterPreviewMode("宿主 Bridge 握手失败，已切换至预览模式：" + (err && err.message ? err.message : String(err)));
      });
  }

  bindUiEvents();
  initBridge();
})();
