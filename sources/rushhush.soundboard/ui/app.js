(function () {
  "use strict";

  const AUDIO = window.SoundboardAudio;
  const BRIDGE = window.RushHushPluginBridge || null;

  const SYNC_PREFIX = "[RH:SB:1] ";
  const PREFS_KEY = "prefs.v1";
  const CUSTOM_INDEX_KEY = "custom.index.v1";
  const CUSTOM_DATA_PREFIX = "custom.audio.";
  const MAX_RAW_BYTES = 45 * 1024; // 45 KiB raw -> <= 60 KiB base64 (safely under 64 KiB/key)
  const MAX_KEY_VALUE_BYTES = 64 * 1024;
  const MAX_NAMESPACE_BYTES = 1024 * 1024; // 1 MiB storage.kv quota
  const MAX_DURATION_MS = 8000;
  const MAX_LOG_ITEMS = 30;
  const MAX_SEEN_MSG_IDS = 120;
  const GLOBAL_MIN_GAP_MS = 120;
  const OWN_ECHO_SUPPRESS_MS = 2500;
  const SYNC_EVENT_COOLDOWN_MS = 700;
  const VOICE_MIX_SAMPLE_RATE = 48000;
  const VOICE_MIX_CHANNELS = 1;
  const VOICE_MIX_MAX_DURATION_MS = 5000;
  const VOICE_MIX_MAX_BYTES = 524288; // 512 KiB
  const VOICE_MIX_MAX_BASE64_LEN = 700000;
  const VOICE_MIX_DEFAULT_COOLDOWN_MS = 1500;
  const BASE64_PADDED_RE = /^(?:[A-Za-z0-9+/]{4})*(?:[A-Za-z0-9+/]{2}==|[A-Za-z0-9+/]{3}=|[A-Za-z0-9+/]{4})$/;
  const CLIP_ID_RE = /^[A-Za-z0-9._-]{1,64}$/;
  const SOUND_ID_RE = /^[a-z0-9._-]{1,64}$/;

  const CATEGORY_LABELS = Object.freeze({
    all: "全部",
    hype: "燃场",
    reaction: "反应",
    cue: "提示",
    custom: "自定义"
  });

  const encoder = typeof TextEncoder === "function" ? new TextEncoder() : null;

  const state = {
    bridgeReady: false,
    granted: new Set(),
    currentChannel: null,
    voiceState: null,
    mode: "local",
    voiceMix: false,
    voiceMixUnsupported: false,
    voiceMixCooldownUntil: 0,
    toastTimer: null,
    autoPlay: true,
    muted: false,
    volume: 75,
    cooldownMs: 1000,
    activeCategory: "all",
    customSounds: [],
    customDataMap: new Map(),
    keySizes: new Map(),
    padCooldownUntil: new Map(),
    padPlayingUntil: new Map(),
    lastGlobalPlayAt: 0,
    lastIncomingPlayAt: 0,
    seenMsgIds: new Set(),
    seenMsgOrder: [],
    recentOwnSends: [],
    logs: []
  };

  const els = {
    badgeEnv: document.getElementById("badge-env"),
    badgeChannel: document.getElementById("badge-channel"),
    badgeVoice: document.getElementById("badge-voice"),
    banner: document.getElementById("banner"),
    toast: document.getElementById("toast"),
    modeLocal: document.getElementById("mode-local"),
    modeSync: document.getElementById("mode-sync"),
    btnVoiceMix: document.getElementById("btn-voice-mix"),
    btnAutoplay: document.getElementById("btn-autoplay"),
    btnMute: document.getElementById("btn-mute"),
    btnStop: document.getElementById("btn-stop"),
    volumeSlider: document.getElementById("volume-slider"),
    volumeValue: document.getElementById("volume-value"),
    cooldownSelect: document.getElementById("cooldown-select"),
    categoryChips: Array.from(document.querySelectorAll(".sb-chip")),
    padGrid: document.getElementById("pad-grid"),
    padEmpty: document.getElementById("pad-empty"),
    importName: document.getElementById("import-name"),
    importInput: document.getElementById("import-input"),
    importStatus: document.getElementById("import-status"),
    quotaLabel: document.getElementById("quota-label"),
    quotaBar: document.getElementById("quota-bar"),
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

  function jsonBytes(value) {
    return utf8ByteLength(JSON.stringify(value));
  }

  function formatBytes(bytes) {
    if (bytes < 1024) return bytes + " B";
    if (bytes < 1024 * 1024) return (bytes / 1024).toFixed(1) + " KiB";
    return (bytes / (1024 * 1024)).toFixed(2) + " MiB";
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

  function showBanner(text, isError) {
    if (!text) {
      els.banner.hidden = true;
      els.banner.textContent = "";
      els.banner.classList.remove("is-error");
      return;
    }
    els.banner.hidden = false;
    els.banner.textContent = text;
    els.banner.classList.toggle("is-error", Boolean(isError));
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
      els.toast.classList.remove("is-info", "is-warn", "is-error", "is-ok");
      return;
    }
    els.toast.textContent = text;
    els.toast.classList.remove("is-info", "is-warn", "is-error", "is-ok");
    if (kind === "info" || kind === "warn" || kind === "error" || kind === "ok") {
      els.toast.classList.add("is-" + kind);
    }
    els.toast.hidden = false;
    const ms = typeof durationMs === "number" && durationMs > 0 ? durationMs : 4500;
    state.toastTimer = window.setTimeout(function () {
      state.toastTimer = null;
      els.toast.hidden = true;
      els.toast.textContent = "";
      els.toast.classList.remove("is-info", "is-warn", "is-error", "is-ok");
    }, ms);
  }

  function setImportStatus(text, kind) {
    els.importStatus.textContent = text;
    els.importStatus.classList.remove("is-error", "is-success");
    if (kind === "error") els.importStatus.classList.add("is-error");
    if (kind === "success") els.importStatus.classList.add("is-success");
  }

  function addLog(tag, kind, text) {
    state.logs.unshift({
      tag: tag,
      kind: kind,
      text: text,
      time: formatTime(new Date())
    });
    if (state.logs.length > MAX_LOG_ITEMS) {
      state.logs.length = MAX_LOG_ITEMS;
    }
    renderLogs();
  }

  function renderLogs() {
    while (els.logList.firstChild) {
      els.logList.removeChild(els.logList.firstChild);
    }
    if (state.logs.length === 0) {
      els.logEmpty.hidden = false;
      return;
    }
    els.logEmpty.hidden = true;
    state.logs.forEach(function (entry) {
      const li = document.createElement("li");
      li.className = "sb-log-item";

      const main = document.createElement("span");
      main.className = "sb-log-main";

      const tag = document.createElement("span");
      tag.className = "sb-log-tag is-" + entry.kind;
      tag.textContent = entry.tag;

      const txt = document.createElement("span");
      txt.className = "sb-log-text";
      txt.textContent = entry.text;

      const time = document.createElement("span");
      time.className = "sb-log-time";
      time.textContent = entry.time;

      main.appendChild(tag);
      main.appendChild(txt);
      li.appendChild(main);
      li.appendChild(time);
      els.logList.appendChild(li);
    });
  }

  function getTotalUsedBytes() {
    let total = 0;
    state.keySizes.forEach(function (sz) {
      total += sz;
    });
    return total;
  }

  function trackLocalKeySize(key, value) {
    state.keySizes.set(key, utf8ByteLength(key) + jsonBytes(value));
    renderQuota();
  }

  function removeLocalKeySize(key) {
    state.keySizes.delete(key);
    renderQuota();
  }

  function renderQuota() {
    const used = getTotalUsedBytes();
    const pct = Math.min(100, Math.round((used / MAX_NAMESPACE_BYTES) * 100));
    els.quotaLabel.textContent = formatBytes(used) + " / 1.00 MiB (" + pct + "%)";
    els.quotaBar.style.width = pct + "%";
    els.quotaBar.classList.remove("is-warn", "is-danger");
    if (pct >= 90) {
      els.quotaBar.classList.add("is-danger");
    } else if (pct >= 70) {
      els.quotaBar.classList.add("is-warn");
    }
  }

  function renderStatusBadges() {
    if (state.bridgeReady) {
      els.badgeEnv.textContent = "已连接宿主";
      els.badgeEnv.className = "sb-badge sb-badge-live";
    } else {
      els.badgeEnv.textContent = "预览模式";
      els.badgeEnv.className = "sb-badge sb-badge-preview";
    }

    if (state.currentChannel && state.currentChannel.name) {
      els.badgeChannel.textContent = "频道: #" + state.currentChannel.name;
      els.badgeChannel.className = "sb-badge sb-badge-info";
    } else {
      els.badgeChannel.textContent = state.bridgeReady ? "无上下文频道" : "未连接频道";
      els.badgeChannel.className = "sb-badge sb-badge-neutral";
    }

    if (state.voiceState && state.voiceState.inVoice) {
      const count = Array.isArray(state.voiceState.members) ? state.voiceState.members.length : 0;
      els.badgeVoice.textContent = "语音中 · " + count + " 人";
      els.badgeVoice.className = "sb-badge sb-badge-live";
    } else {
      els.badgeVoice.textContent = "语音未加入";
      els.badgeVoice.className = "sb-badge sb-badge-neutral";
    }
  }

  function canUseVoiceMix() {
    return state.bridgeReady && hasPerm("voice.state") && !state.voiceMixUnsupported && AUDIO.isOfflineSupported();
  }

  function renderControls() {
    const canSend = hasPerm("message.send");
    const canReadMsg = hasPerm("message.read");
    const voiceMixAvailable = canUseVoiceMix();
    if (!canSend && state.mode === "sync") {
      state.mode = "local";
    }

    els.modeLocal.classList.toggle("is-active", state.mode === "local");
    els.modeLocal.setAttribute("aria-pressed", String(state.mode === "local"));

    els.modeSync.classList.toggle("is-active", state.mode === "sync");
    els.modeSync.classList.add("is-sync");
    els.modeSync.setAttribute("aria-pressed", String(state.mode === "sync"));
    els.modeSync.disabled = state.bridgeReady && !canSend;
    if (!state.bridgeReady) {
      els.modeSync.title = "预览模式下无法发送消息到频道";
    } else if (!canSend) {
      els.modeSync.title = "未授予 message.send 权限";
    } else {
      els.modeSync.title = "播放并向当前频道发送同步音效标记";
    }

    const voiceMixActive = state.voiceMix && voiceMixAvailable;
    els.btnVoiceMix.disabled = !voiceMixAvailable;
    els.btnVoiceMix.classList.toggle("is-active", voiceMixActive);
    els.btnVoiceMix.setAttribute("aria-pressed", String(voiceMixActive));
    els.btnVoiceMix.textContent = "混入语音: " + (voiceMixActive ? "开" : "关");
    if (!state.bridgeReady) {
      els.btnVoiceMix.title = "预览模式下无 RushHushPluginBridge，无法调用 voice.playClip";
    } else if (!hasPerm("voice.state")) {
      els.btnVoiceMix.title = "未授予 voice.state 权限，无法混入语音频道";
    } else if (!AUDIO.isOfflineSupported()) {
      els.btnVoiceMix.title = "当前环境不支持 OfflineAudioContext";
    } else if (state.voiceMixUnsupported) {
      els.btnVoiceMix.title = "当前桌面端版本不支持 voice.playClip";
    } else {
      els.btnVoiceMix.title = "将触发的音效以 48kHz 单声道 PCM16LE（≤5s / ≤512 KiB）混入语音频道（voice.playClip）";
    }

    els.btnAutoplay.disabled = state.bridgeReady && !canReadMsg;
    els.btnAutoplay.classList.toggle("is-active", state.autoPlay && (!state.bridgeReady || canReadMsg));
    els.btnAutoplay.setAttribute("aria-pressed", String(state.autoPlay));
    els.btnAutoplay.textContent = "自动播报: " + (state.autoPlay ? "开" : "关");

    els.btnMute.classList.toggle("is-muted", true);
    els.btnMute.classList.toggle("is-active", state.muted);
    els.btnMute.setAttribute("aria-pressed", String(state.muted));
    els.btnMute.textContent = "静音: " + (state.muted ? "开" : "关");

    els.volumeSlider.value = String(state.volume);
    els.volumeValue.textContent = state.volume + "%";
    els.cooldownSelect.value = String(state.cooldownMs);

    els.categoryChips.forEach(function (chip) {
      const active = chip.dataset.category === state.activeCategory;
      chip.classList.toggle("is-active", active);
      chip.setAttribute("aria-pressed", String(active));
    });
  }

  function updateHostSlotBadge() {
    if (!hasPerm("ui.slots")) return;
    let badge = null;
    if (state.muted) {
      badge = "静音";
    } else if (state.mode === "sync") {
      badge = "同步";
    }
    bridgeCall("ui.updateSlot", {
      slot: "VoiceDockAction",
      label: "音效台",
      tooltip: state.mode === "sync" ? "Soundboard（频道同步模式）" : "Soundboard（本地试听模式）",
      badge: badge
    }).catch(function () {});
  }

  function notifyHostToast(message, level) {
    if (!hasPerm("ui.slots")) return;
    const clipped = String(message).slice(0, 180);
    bridgeCall("ui.toast", { message: clipped, level: level || "info" }).catch(function () {});
  }

  function savePrefs() {
    const prefs = {
      mode: state.mode,
      voiceMix: state.voiceMix,
      autoPlay: state.autoPlay,
      muted: state.muted,
      volume: state.volume,
      cooldownMs: state.cooldownMs,
      activeCategory: state.activeCategory
    };
    if (!hasPerm("storage.kv")) {
      trackLocalKeySize(PREFS_KEY, prefs);
      return Promise.resolve();
    }
    return bridgeCall("storage.set", { key: PREFS_KEY, value: prefs })
      .then(function () {
        trackLocalKeySize(PREFS_KEY, prefs);
      })
      .catch(function () {});
  }

  function getAllPads() {
    const builtins = AUDIO.BUILTIN_SOUNDS.map(function (s) {
      return {
        id: s.id,
        name: s.name,
        icon: s.icon,
        hotkey: s.hotkey,
        category: s.category,
        durationMs: s.durationMs,
        kind: "builtin"
      };
    });
    const customs = state.customSounds.map(function (c) {
      return {
        id: c.id,
        name: c.name,
        icon: "CU",
        hotkey: "",
        category: "custom",
        durationMs: c.durationMs,
        size: c.size,
        kind: "custom"
      };
    });
    return builtins.concat(customs);
  }

  function getPadElement(soundId) {
    return els.padGrid.querySelector('[data-sound-id="' + soundId + '"]');
  }

  function markPadVisuals(soundId, durationMs, cooldownMs) {
    const now = Date.now();
    const playUntil = now + Math.max(220, Math.min(durationMs || 500, 2500));
    state.padPlayingUntil.set(soundId, playUntil);
    state.padCooldownUntil.set(soundId, now + cooldownMs);

    const card = getPadElement(soundId);
    if (!card) return;
    card.classList.add("is-playing");
    card.classList.toggle("is-sync-mode", state.mode === "sync");
    card.classList.add("is-cooldown");
    const bar = card.querySelector(".sb-pad-cooldown-bar");
    if (bar) {
      bar.style.animationDuration = cooldownMs + "ms";
      card.classList.remove("is-cooldown");
      void bar.offsetWidth;
      card.classList.add("is-cooldown");
    }

    window.setTimeout(function () {
      if (Date.now() >= (state.padPlayingUntil.get(soundId) || 0)) {
        const el = getPadElement(soundId);
        if (el) el.classList.remove("is-playing", "is-sync-mode");
      }
    }, Math.max(220, Math.min(durationMs || 500, 2500)) + 20);

    window.setTimeout(function () {
      if (Date.now() >= (state.padCooldownUntil.get(soundId) || 0)) {
        const el = getPadElement(soundId);
        if (el) el.classList.remove("is-cooldown");
      }
    }, cooldownMs + 20);
  }

  function renderPads() {
    while (els.padGrid.firstChild) {
      els.padGrid.removeChild(els.padGrid.firstChild);
    }

    const pads = getAllPads().filter(function (p) {
      return state.activeCategory === "all" || p.category === state.activeCategory;
    });

    if (pads.length === 0) {
      els.padEmpty.hidden = false;
      return;
    }
    els.padEmpty.hidden = true;

    const now = Date.now();
    pads.forEach(function (pad) {
      const card = document.createElement("div");
      card.className = "sb-pad sb-cat-" + pad.category;
      card.dataset.soundId = pad.id;
      if ((state.padCooldownUntil.get(pad.id) || 0) > now) {
        card.classList.add("is-cooldown");
      }

      const btn = document.createElement("button");
      btn.type = "button";
      btn.className = "sb-pad-trigger";
      btn.setAttribute("aria-label", "播放 " + pad.name);
      btn.addEventListener("click", function () {
        triggerPad(pad, "user");
      });

      const top = document.createElement("div");
      top.className = "sb-pad-top";

      const icon = document.createElement("span");
      icon.className = "sb-pad-icon";
      icon.textContent = pad.icon;
      top.appendChild(icon);

      if (pad.hotkey) {
        const hk = document.createElement("span");
        hk.className = "sb-pad-key";
        hk.textContent = pad.hotkey;
        top.appendChild(hk);
      }

      const bottom = document.createElement("div");

      const nameEl = document.createElement("span");
      nameEl.className = "sb-pad-name";
      nameEl.textContent = pad.name;

      const meta = document.createElement("div");
      meta.className = "sb-pad-meta";

      const catLabel = document.createElement("span");
      catLabel.textContent = CATEGORY_LABELS[pad.category] || pad.category;

      const durLabel = document.createElement("span");
      durLabel.className = "sb-mono";
      const secs = (Math.max(100, pad.durationMs || 500) / 1000).toFixed(1) + "s";
      durLabel.textContent = pad.kind === "custom" ? secs + " · " + formatBytes(pad.size || 0) : secs;

      meta.appendChild(catLabel);
      meta.appendChild(durLabel);
      bottom.appendChild(nameEl);
      bottom.appendChild(meta);

      btn.appendChild(top);
      btn.appendChild(bottom);
      card.appendChild(btn);

      if (pad.kind === "custom") {
        const del = document.createElement("button");
        del.type = "button";
        del.className = "sb-pad-delete";
        del.title = "删除自定义音效 " + pad.name;
        del.setAttribute("aria-label", "删除 " + pad.name);
        del.textContent = "×";
        del.addEventListener("click", function (ev) {
          ev.stopPropagation();
          deleteCustomSound(pad.id);
        });
        card.appendChild(del);
      }

      const cdBar = document.createElement("div");
      cdBar.className = "sb-pad-cooldown-bar";
      card.appendChild(cdBar);

      els.padGrid.appendChild(card);
    });
  }

  function playSoundLocal(pad) {
    if (pad.kind === "builtin") {
      return AUDIO.playBuiltin(pad.id);
    }
    const b64 = state.customDataMap.get(pad.id);
    if (!b64) {
      return Promise.reject(new Error("自定义音频数据不可用"));
    }
    return AUDIO.playCustom(pad.id, b64);
  }

  function recordOwnSend(soundId, msgId) {
    const now = Date.now();
    state.recentOwnSends.push({ soundId: soundId, msgId: msgId || null, at: now });
    state.recentOwnSends = state.recentOwnSends.filter(function (entry) {
      return now - entry.at <= OWN_ECHO_SUPPRESS_MS;
    });
    if (msgId) {
      rememberSeenMsgId(msgId);
    }
  }

  function isRecentOwnEcho(soundId, msgId) {
    const now = Date.now();
    state.recentOwnSends = state.recentOwnSends.filter(function (entry) {
      return now - entry.at <= OWN_ECHO_SUPPRESS_MS;
    });
    return state.recentOwnSends.some(function (entry) {
      if (msgId && entry.msgId === msgId) return true;
      return !entry.msgId && entry.soundId === soundId;
    });
  }

  function rememberSeenMsgId(msgId) {
    if (!msgId || state.seenMsgIds.has(msgId)) return false;
    state.seenMsgIds.add(msgId);
    state.seenMsgOrder.push(msgId);
    if (state.seenMsgOrder.length > MAX_SEEN_MSG_IDS) {
      const oldest = state.seenMsgOrder.shift();
      state.seenMsgIds.delete(oldest);
    }
    return true;
  }

  function triggerPad(pad, source) {
    const now = Date.now();
    if (now - state.lastGlobalPlayAt < GLOBAL_MIN_GAP_MS) {
      return;
    }
    if ((state.padCooldownUntil.get(pad.id) || 0) > now) {
      return;
    }
    state.lastGlobalPlayAt = now;
    markPadVisuals(pad.id, pad.durationMs, state.cooldownMs);

    playSoundLocal(pad)
      .then(function () {
        if (state.mode === "sync" && source === "user") {
          sendSyncMarker(pad);
        } else {
          addLog("本地", "local", pad.name + (state.muted ? "（已静音）" : ""));
        }
      })
      .catch(function (err) {
        addLog("错误", "warn", "播放失败: " + (err && err.message ? err.message : String(err)));
      });

    if (source === "user" && state.voiceMix && canUseVoiceMix() && !state.muted) {
      sendVoicePlayClip(pad);
    }
  }

  function isUnsupportedPlayClipError(code, msg) {
    if (
      code === "PLUGIN_BRIDGE_METHOD_NOT_FOUND" ||
      code === "PLUGIN_BRIDGE_UNKNOWN_METHOD" ||
      code === "PLUGIN_BRIDGE_UNSUPPORTED" ||
      code === "PLUGIN_BRIDGE_NOT_IMPLEMENTED"
    ) {
      return true;
    }
    return /unknown method|not found|not supported|unsupported|not implemented/i.test(String(msg || ""));
  }

  function sendVoicePlayClip(pad) {
    if (!state.bridgeReady || !hasPerm("voice.state") || state.voiceMixUnsupported) {
      return;
    }
    if (state.voiceState && state.voiceState.inVoice === false) {
      const msg = "未加入语音频道，已仅本地播放 / 同步。";
      addLog("未混入", "warn", pad.name + " · 未加入语音频道");
      showToast(msg, "info", 3500);
      return;
    }
    const now = Date.now();
    if (now < state.voiceMixCooldownUntil) {
      const waitSec = ((state.voiceMixCooldownUntil - now) / 1000).toFixed(1);
      const msg = "语音频道混音冷却中（剩余 " + waitSec + "s），已继续本地试听 / 同步。";
      addLog("混音冷却", "warn", pad.name + " · 剩余 " + waitSec + "s");
      showToast(msg, "warn", 3200);
      return;
    }

    let renderPromise;
    if (pad.kind === "builtin") {
      renderPromise = AUDIO.renderBuiltinPcm16(pad.id);
    } else {
      const b64 = state.customDataMap.get(pad.id);
      if (!b64) {
        addLog("未混入", "warn", pad.name + " · 自定义音频数据不可用");
        showToast("自定义音频数据不可用，无法混入语音频道。", "warn", 4000);
        return;
      }
      renderPromise = AUDIO.renderCustomPcm16(pad.id, b64);
    }

    renderPromise
      .then(function (clip) {
        if (
          !clip ||
          clip.sampleRate !== VOICE_MIX_SAMPLE_RATE ||
          clip.channels !== VOICE_MIX_CHANNELS ||
          clip.durationMs > VOICE_MIX_MAX_DURATION_MS ||
          clip.bytes > VOICE_MIX_MAX_BYTES ||
          typeof clip.pcm16Base64 !== "string" ||
          clip.pcm16Base64.length < 4 ||
          clip.pcm16Base64.length > VOICE_MIX_MAX_BASE64_LEN ||
          !BASE64_PADDED_RE.test(clip.pcm16Base64)
        ) {
          throw new Error("渲染的 PCM16 片段超出 voice.playClip 约束（≤5s / ≤512 KiB / 48kHz 单声道）");
        }
        const gain = Math.max(0, Math.min(1, state.volume / 100));
        const params = {
          pcm16Base64: clip.pcm16Base64,
          sampleRate: VOICE_MIX_SAMPLE_RATE,
          channels: VOICE_MIX_CHANNELS,
          gain: gain
        };
        if (typeof pad.id === "string" && CLIP_ID_RE.test(pad.id)) {
          params.clipId = pad.id;
        }
        return bridgeCall("voice.playClip", params).then(function (res) {
          return { res: res, clip: clip };
        });
      })
      .then(function (outcome) {
        const res = outcome.res || {};
        const clip = outcome.clip;
        if (res.accepted === true) {
          const cdMs = typeof res.cooldownMs === "number" && res.cooldownMs >= 0
            ? res.cooldownMs
            : VOICE_MIX_DEFAULT_COOLDOWN_MS;
          state.voiceMixCooldownUntil = Date.now() + cdMs;
          const durLabel = (Math.max(0, res.durationMs || clip.durationMs) / 1000).toFixed(1) + "s";
          const suffix = clip.truncated ? "（已截断至 5.0s）" : "";
          addLog("语音混音", "sync", pad.name + " · " + durLabel + suffix);
          if (clip.truncated) {
            showToast("音频超过 5s，已截断前 5.0s 混入语音频道。", "info", 3800);
          }
          return;
        }

        if (typeof res.cooldownMs === "number" && res.cooldownMs > 0) {
          state.voiceMixCooldownUntil = Math.max(state.voiceMixCooldownUntil, Date.now() + res.cooldownMs);
          const waitSec = (res.cooldownMs / 1000).toFixed(1);
          addLog("混音冷却", "warn", pad.name + " · 宿主冷却中 (" + waitSec + "s)");
          showToast("宿主 voice.playClip 冷却中（剩余 " + waitSec + "s），已仅本地播放 / 同步。", "warn", 3500);
          return;
        }

        const reason = state.voiceState && !state.voiceState.inVoice
          ? "当前未加入语音频道"
          : "桌面端设置中未开启「允许已授权插件向语音频道注入短音效（voice.playClip）」或未在语音频道";
        addLog("未混入", "warn", pad.name + " · " + reason);
        showToast("无法混入语音频道：" + reason + "。已继续本地试听 / 同步。", "warn", 5000);
      })
      .catch(function (err) {
        const code = err && err.code ? String(err.code) : "";
        const msg = err && err.message ? String(err.message) : String(err || "未知错误");
        if (code === "PLUGIN_BRIDGE_PERMISSION_DENIED") {
          state.granted.delete("voice.state");
          state.voiceMix = false;
          renderControls();
          savePrefs();
          addLog("拒绝混音", "warn", "未授予 voice.state 权限，已关闭混入语音");
          showToast("未授予 voice.state 权限，已关闭语音频道混音。", "error", 5000);
          return;
        }
        if (code === "PLUGIN_BRIDGE_RATE_LIMITED") {
          state.voiceMixCooldownUntil = Math.max(state.voiceMixCooldownUntil, Date.now() + VOICE_MIX_DEFAULT_COOLDOWN_MS);
          addLog("混音限流", "warn", pad.name + " · 请求过快");
          showToast("voice.playClip 请求过快，请稍后再试。", "warn", 3800);
          return;
        }
        if (isUnsupportedPlayClipError(code, msg)) {
          state.voiceMixUnsupported = true;
          state.voiceMix = false;
          renderControls();
          addLog("不支持", "warn", "当前桌面端不支持 voice.playClip");
          showToast("当前桌面端不支持 voice.playClip，已继续本地试听 / 频道同步。", "warn", 5500);
          return;
        }
        const detail = code ? code + ": " + msg : msg;
        addLog("混音失败", "warn", pad.name + " · " + detail);
        showToast("语音频道混音失败：" + detail, "error", 4800);
      });
  }

  function buildSyncPayload(pad) {
    const marker = {
      id: pad.id,
      name: String(pad.name).slice(0, 32),
      kind: pad.kind === "custom" ? "custom" : "builtin"
    };
    return SYNC_PREFIX + JSON.stringify(marker);
  }

  function sendSyncMarker(pad) {
    if (!state.bridgeReady) {
      addLog("预览", "warn", pad.name + "（预览模式仅本地试听，未发送到频道）");
      return;
    }
    if (!hasPerm("message.send")) {
      addLog("拒绝", "warn", "未授予 message.send 权限，已仅本地播放");
      return;
    }
    if (!state.currentChannel) {
      addLog("同步", "warn", "当前无上下文频道，仅本地播放 " + pad.name);
      return;
    }

    recordOwnSend(pad.id, null);
    const content = buildSyncPayload(pad);
    bridgeCall("message.send", { content: content })
      .then(function (res) {
        const msgId = res && res.message && res.message.id ? String(res.message.id) : null;
        if (msgId) {
          recordOwnSend(pad.id, msgId);
        }
        addLog("同步发送", "sync", "#" + state.currentChannel.name + " · " + pad.name);
      })
      .catch(function (err) {
        const code = err && err.code ? err.code : "ERROR";
        const msg = err && err.message ? err.message : "发送失败";
        addLog("同步失败", "warn", code + ": " + msg);
        if (code === "PLUGIN_BRIDGE_PERMISSION_DENIED") {
          state.granted.delete("message.send");
          state.mode = "local";
          renderControls();
          showBanner("message.send 权限不可用，已切换回本地试听模式。", true);
        } else if (code === "PLUGIN_BRIDGE_RATE_LIMITED") {
          notifyHostToast("发送音效过快，请稍后再试", "warning");
        }
      });
  }

  function parseSyncMarker(content) {
    if (typeof content !== "string" || !content.startsWith(SYNC_PREFIX)) {
      return null;
    }
    if (content.length > 260) {
      return null;
    }
    let obj;
    try {
      obj = JSON.parse(content.slice(SYNC_PREFIX.length));
    } catch (_) {
      return null;
    }
    if (!obj || typeof obj !== "object" || Array.isArray(obj)) {
      return null;
    }
    if (typeof obj.id !== "string" || !SOUND_ID_RE.test(obj.id)) {
      return null;
    }
    if (obj.kind !== "builtin" && obj.kind !== "custom") {
      return null;
    }
    const name = typeof obj.name === "string" ? obj.name.slice(0, 32) : obj.id;
    return { id: obj.id, kind: obj.kind, name: name };
  }

  function handleIncomingMessage(data) {
    if (!state.autoPlay || state.muted) return;
    const msg = data && data.message ? data.message : null;
    if (!msg || typeof msg.content !== "string") return;

    // Defense-in-depth: ensure event matches current context channel.
    if (state.currentChannel && msg.channelId && msg.channelId !== state.currentChannel.id) {
      return;
    }
    if (msg.id && state.seenMsgIds.has(msg.id)) {
      return;
    }

    const marker = parseSyncMarker(msg.content);
    if (!marker) return;

    if (msg.id) {
      rememberSeenMsgId(msg.id);
    }
    if (isRecentOwnEcho(marker.id, msg.id)) {
      return;
    }

    const now = Date.now();
    if (now - state.lastIncomingPlayAt < SYNC_EVENT_COOLDOWN_MS) {
      return;
    }
    if ((state.padCooldownUntil.get(marker.id) || 0) > now) {
      return;
    }

    const author = msg.authorDisplayName ? String(msg.authorDisplayName) : "队友";
    let pad = null;
    if (marker.kind === "builtin") {
      const b = AUDIO.getBuiltin(marker.id);
      if (b) {
        pad = { id: b.id, name: b.name, kind: "builtin", durationMs: b.durationMs };
      }
    } else {
      const c = state.customSounds.find(function (item) { return item.id === marker.id; });
      if (c && state.customDataMap.has(c.id)) {
        pad = { id: c.id, name: c.name, kind: "custom", durationMs: c.durationMs };
      }
    }

    if (!pad) {
      addLog("收到标记", "warn", author + " 触发了未收录音效：" + marker.name);
      return;
    }

    state.lastIncomingPlayAt = now;
    markPadVisuals(pad.id, pad.durationMs, state.cooldownMs);
    playSoundLocal(pad)
      .then(function () {
        addLog("收到同步", "sync", author + " · " + pad.name);
      })
      .catch(function (err) {
        addLog("错误", "warn", "同步播放失败: " + (err && err.message ? err.message : String(err)));
      });
  }

  function sanitizeDisplayName(raw, stripExtension) {
    let text = String(raw || "");
    if (stripExtension) {
      text = text.replace(/\.[^/.]+$/, "");
    }
    return text
      .replace(/[\u0000-\u001F\u007F]/g, "")
      .trim()
      .slice(0, 32) || "自定义音效";
  }

  function makeCustomId() {
    const rand = Math.random().toString(36).slice(2, 8);
    return "c_" + Date.now().toString(36) + "_" + rand;
  }

  function handleImportFile(file) {
    if (!file) return;
    if (file.size === 0) {
      setImportStatus("文件为空，请选择有效的短音频文件。", "error");
      return;
    }
    if (file.size > MAX_RAW_BYTES) {
      setImportStatus(
        "文件过大（" + formatBytes(file.size) + "），超过 45 KiB 上限（Base64 需 ≤ 64 KiB/键）。请裁剪或压缩后重试。",
        "error"
      );
      notifyHostToast("音频超过 45 KiB 限制", "warning");
      return;
    }

    const typedName = els.importName.value.trim();
    const customName = typedName
      ? sanitizeDisplayName(typedName, false)
      : sanitizeDisplayName(file.name, true);
    setImportStatus("正在解码并校验音频…", "");

    file.arrayBuffer()
      .then(function (buf) {
        return AUDIO.decodeAudio(buf).then(function (audioBuffer) {
          const durationMs = Math.round(audioBuffer.duration * 1000);
          if (durationMs <= 0 || durationMs > MAX_DURATION_MS) {
            throw new Error(
              "音频时长为 " + (durationMs / 1000).toFixed(1) + "s，超过建议上限 " + (MAX_DURATION_MS / 1000) + "s"
            );
          }
          return { buf: buf, durationMs: durationMs };
        });
      })
      .then(function (decoded) {
        const b64 = AUDIO.arrayBufferToBase64(decoded.buf);
        const id = makeCustomId();
        const dataKey = CUSTOM_DATA_PREFIX + id;
        const mime = typeof file.type === "string" && file.type ? file.type : "application/octet-stream";
        const dataRecord = {
          id: id,
          mime: mime,
          size: file.size,
          durationMs: decoded.durationMs,
          data: b64
        };
        const metaRecord = {
          id: id,
          name: customName,
          mime: mime,
          size: file.size,
          durationMs: decoded.durationMs,
          createdAt: new Date().toISOString()
        };
        const nextIndex = state.customSounds.concat([metaRecord]);

        const dataEntryBytes = utf8ByteLength(dataKey) + jsonBytes(dataRecord);
        const dataValueBytes = jsonBytes(dataRecord);
        if (dataValueBytes > MAX_KEY_VALUE_BYTES) {
          throw new Error("编码后数据 " + formatBytes(dataValueBytes) + " 超过单键 64 KiB 上限");
        }
        const prevIndexBytes = state.keySizes.get(CUSTOM_INDEX_KEY) || 0;
        const nextIndexBytes = utf8ByteLength(CUSTOM_INDEX_KEY) + jsonBytes(nextIndex);
        const projectedTotal = getTotalUsedBytes() - prevIndexBytes + nextIndexBytes + dataEntryBytes;
        if (projectedTotal > MAX_NAMESPACE_BYTES) {
          throw new Error("存储空间不足：写入后将达 " + formatBytes(projectedTotal) + "，超过 1 MiB 配额");
        }

        const commitLocal = function () {
          state.customSounds = nextIndex;
          state.customDataMap.set(id, b64);
          trackLocalKeySize(dataKey, dataRecord);
          trackLocalKeySize(CUSTOM_INDEX_KEY, nextIndex);
          els.importName.value = "";
          els.importInput.value = "";
          renderPads();
          setImportStatus(
            "已导入「" + customName + "」（" + (decoded.durationMs / 1000).toFixed(1) + "s · " + formatBytes(file.size) + "）" +
              (hasPerm("storage.kv") ? "并写入 storage.kv。" : "（仅本次会话内存保留）。"),
            "success"
          );
          addLog("导入", "local", "新增自定义音效：" + customName);
        };

        if (!hasPerm("storage.kv")) {
          commitLocal();
          return;
        }

        return bridgeCall("storage.set", { key: dataKey, value: dataRecord })
          .then(function () {
            return bridgeCall("storage.set", { key: CUSTOM_INDEX_KEY, value: nextIndex });
          })
          .then(commitLocal)
          .catch(function (err) {
            // Roll back data key if index write failed
            bridgeCall("storage.delete", { key: dataKey }).catch(function () {});
            throw err;
          });
      })
      .catch(function (err) {
        els.importInput.value = "";
        const msg = err && err.message ? err.message : "音频解码或保存失败";
        setImportStatus("导入失败：" + msg, "error");
        notifyHostToast("导入失败：" + msg, "error");
      });
  }

  function deleteCustomSound(id) {
    const target = state.customSounds.find(function (c) { return c.id === id; });
    if (!target) return;

    const dataKey = CUSTOM_DATA_PREFIX + id;
    const nextIndex = state.customSounds.filter(function (c) { return c.id !== id; });

    const commitDelete = function () {
      state.customSounds = nextIndex;
      state.customDataMap.delete(id);
      AUDIO.evictCustom(id);
      removeLocalKeySize(dataKey);
      trackLocalKeySize(CUSTOM_INDEX_KEY, nextIndex);
      renderPads();
      setImportStatus("已删除自定义音效「" + target.name + "」。", "");
      addLog("删除", "warn", "已移除自定义音效：" + target.name);
    };

    if (!hasPerm("storage.kv")) {
      commitDelete();
      return;
    }

    bridgeCall("storage.set", { key: CUSTOM_INDEX_KEY, value: nextIndex })
      .then(function () {
        return bridgeCall("storage.delete", { key: dataKey });
      })
      .then(commitDelete)
      .catch(function (err) {
        setImportStatus("删除失败：" + (err && err.message ? err.message : "未知错误"), "error");
      });
  }

  function loadFromStorage() {
    if (!hasPerm("storage.kv")) {
      renderQuota();
      return Promise.resolve();
    }
    return bridgeCall("storage.keys", {})
      .then(function (res) {
        const keys = res && Array.isArray(res.keys) ? res.keys : [];
        return Promise.all(keys.map(function (key) {
          return bridgeCall("storage.get", { key: key })
            .then(function (r) { return { key: key, value: r ? r.value : null }; })
            .catch(function () { return { key: key, value: null }; });
        }));
      })
      .then(function (entries) {
        state.keySizes.clear();
        let prefs = null;
        let customIndex = [];

        entries.forEach(function (entry) {
          if (entry.value === null || entry.value === undefined) return;
          state.keySizes.set(entry.key, utf8ByteLength(entry.key) + jsonBytes(entry.value));
          if (entry.key === PREFS_KEY && typeof entry.value === "object") {
            prefs = entry.value;
          } else if (entry.key === CUSTOM_INDEX_KEY && Array.isArray(entry.value)) {
            customIndex = entry.value;
          } else if (entry.key.startsWith(CUSTOM_DATA_PREFIX) && entry.value && typeof entry.value.data === "string") {
            const id = entry.key.slice(CUSTOM_DATA_PREFIX.length);
            state.customDataMap.set(id, entry.value.data);
          }
        });

        if (prefs) {
          if (prefs.mode === "sync" || prefs.mode === "local") state.mode = prefs.mode;
          if (typeof prefs.voiceMix === "boolean") state.voiceMix = prefs.voiceMix;
          if (typeof prefs.autoPlay === "boolean") state.autoPlay = prefs.autoPlay;
          if (typeof prefs.muted === "boolean") state.muted = prefs.muted;
          if (typeof prefs.volume === "number") {
            state.volume = Math.max(0, Math.min(100, Math.round(prefs.volume)));
          }
          if ([500, 1000, 1500, 3000].includes(prefs.cooldownMs)) {
            state.cooldownMs = prefs.cooldownMs;
          }
          if (Object.prototype.hasOwnProperty.call(CATEGORY_LABELS, prefs.activeCategory)) {
            state.activeCategory = prefs.activeCategory;
          }
        }

        state.customSounds = customIndex.filter(function (item) {
          return item && typeof item.id === "string" && SOUND_ID_RE.test(item.id) && state.customDataMap.has(item.id);
        });

        AUDIO.setVolume(state.volume / 100);
        AUDIO.setMuted(state.muted);
        renderQuota();
      })
      .catch(function () {
        showBanner("无法读取 storage.kv，已回退为会话内内存模式。", false);
        renderQuota();
      });
  }

  function bindUiEvents() {
    els.modeLocal.addEventListener("click", function () {
      state.mode = "local";
      renderControls();
      updateHostSlotBadge();
      savePrefs();
    });

    els.modeSync.addEventListener("click", function () {
      if (state.bridgeReady && !hasPerm("message.send")) {
        showBanner("当前未授予 message.send 权限，无法开启频道同步。", true);
        return;
      }
      state.mode = "sync";
      renderControls();
      updateHostSlotBadge();
      savePrefs();
      if (!state.bridgeReady) {
        addLog("提示", "warn", "预览模式未连接 RushHush 宿主，同步模式仅演示界面状态。");
      }
    });

    els.btnVoiceMix.addEventListener("click", function () {
      if (!canUseVoiceMix()) {
        showToast("当前环境不支持语音频道混音（voice.playClip）。", "warn", 3800);
        return;
      }
      state.voiceMix = !state.voiceMix;
      renderControls();
      savePrefs();
      if (state.voiceMix) {
        showToast("已开启混入语音频道（voice.playClip）：需同时在桌面端设置开启「允许已授权插件向语音频道注入短音效」并加入语音频道。", "info", 5000);
      } else {
        showToast("已关闭混入语音频道，仅本地试听 / 频道同步。", "info", 2800);
      }
    });

    els.btnAutoplay.addEventListener("click", function () {
      state.autoPlay = !state.autoPlay;
      renderControls();
      savePrefs();
    });

    els.btnMute.addEventListener("click", function () {
      state.muted = !state.muted;
      AUDIO.setMuted(state.muted);
      renderControls();
      updateHostSlotBadge();
      savePrefs();
    });

    els.btnStop.addEventListener("click", function () {
      AUDIO.stopAll();
    });

    els.volumeSlider.addEventListener("input", function () {
      state.volume = Math.max(0, Math.min(100, Number(els.volumeSlider.value)));
      els.volumeValue.textContent = state.volume + "%";
      AUDIO.setVolume(state.volume / 100);
    });

    els.volumeSlider.addEventListener("change", function () {
      savePrefs();
    });

    els.cooldownSelect.addEventListener("change", function () {
      const val = Number(els.cooldownSelect.value);
      if ([500, 1000, 1500, 3000].includes(val)) {
        state.cooldownMs = val;
        savePrefs();
      }
    });

    els.categoryChips.forEach(function (chip) {
      chip.addEventListener("click", function () {
        const cat = chip.dataset.category;
        if (Object.prototype.hasOwnProperty.call(CATEGORY_LABELS, cat)) {
          state.activeCategory = cat;
          renderControls();
          renderPads();
          savePrefs();
        }
      });
    });

    els.importInput.addEventListener("change", function () {
      const file = els.importInput.files && els.importInput.files[0];
      handleImportFile(file);
    });

    els.btnClearLog.addEventListener("click", function () {
      state.logs = [];
      renderLogs();
    });

    document.addEventListener("keydown", function (ev) {
      if (ev.ctrlKey || ev.metaKey || ev.altKey) return;
      const tag = ev.target && ev.target.tagName ? ev.target.tagName.toLowerCase() : "";
      if (tag === "input" || tag === "textarea" || tag === "select") return;
      const sound = AUDIO.BUILTIN_SOUNDS.find(function (s) { return s.hotkey === ev.key; });
      if (sound) {
        ev.preventDefault();
        triggerPad({
          id: sound.id,
          name: sound.name,
          category: sound.category,
          durationMs: sound.durationMs,
          kind: "builtin"
        }, "user");
      }
    });
  }

  function initBridge() {
    if (!BRIDGE || typeof BRIDGE.ready !== "function" || typeof BRIDGE.call !== "function") {
      state.bridgeReady = false;
      renderStatusBadges();
      renderControls();
      renderPads();
      renderQuota();
      renderLogs();
      showBanner("未检测到 window.RushHushPluginBridge，当前为浏览器预览模式：内置音效与音频导入可用，频道同步需在 rushhush-desktop 内运行。", false);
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
      AUDIO.stopAll();
    });

    BRIDGE.on("channel.currentChanged", function (data) {
      state.currentChannel = data && data.channel ? data.channel : null;
      renderStatusBadges();
    });

    BRIDGE.on("voice.stateChanged", function (data) {
      state.voiceState = data || null;
      renderStatusBadges();
    });

    BRIDGE.on("message.created", function (data) {
      handleIncomingMessage(data);
    });

    BRIDGE.ready()
      .then(function (ctx) {
        state.bridgeReady = true;
        const perms = ctx && Array.isArray(ctx.grantedPermissions) ? ctx.grantedPermissions : [];
        state.granted = new Set(perms);
        if (ctx && ctx.theme && ctx.theme.variables) {
          applyThemeVariables(ctx.theme.variables);
        }

        bridgeCall("window.setTitle", { title: "音效台" }).catch(function () {});

        const tasks = [loadFromStorage()];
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

        return Promise.all(tasks);
      })
      .then(function () {
        showBanner("", false);
        renderStatusBadges();
        renderControls();
        renderPads();
        renderLogs();
        updateHostSlotBadge();
      })
      .catch(function (err) {
        state.bridgeReady = false;
        renderStatusBadges();
        renderControls();
        renderPads();
        renderQuota();
        renderLogs();
        showBanner("宿主 Bridge 握手失败，已切换至预览模式：" + (err && err.message ? err.message : String(err)), true);
      });
  }

  AUDIO.setVolume(state.volume / 100);
  AUDIO.setMuted(state.muted);
  bindUiEvents();
  initBridge();
})();
