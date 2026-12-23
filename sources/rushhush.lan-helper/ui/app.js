(function () {
  "use strict";

  const PRESETS = window.LanHelperPresets;
  const BRIDGE = window.RushHushPluginBridge || null;

  const CUSTOM_PRESETS_KEY = "custom.presets.v1";
  const PREFS_KEY = "prefs.v1";
  const MAX_KEY_VALUE_BYTES = 64 * 1024;
  const SEND_COOLDOWN_MS = 2000;
  const SLOT_ID = "VoiceDockAction";

  const TRANSPORT_META = Object.freeze({
    p2p_direct: Object.freeze({ label: "P2P 直连", badgeClass: "lh-badge lh-badge-live" }),
    p2p_relayed: Object.freeze({ label: "P2P 中继", badgeClass: "lh-badge lh-badge-preview" }),
    sfu: Object.freeze({ label: "SFU 中转", badgeClass: "lh-badge lh-badge-info" })
  });

  const DEMO_VOICE_STATE = Object.freeze({
    inVoice: true,
    channelId: "ch_demo_voice",
    activeTransport: "p2p_direct",
    self: Object.freeze({
      userId: "u_demo_self",
      displayName: "林枫 (我)",
      muted: false,
      deafened: false,
      serverMuted: false,
      speaking: true,
      gameLanActive: true,
      virtualIpv4: "10.144.144.2",
      gameLanChannelId: "lan_squad_01"
    }),
    members: Object.freeze([
      Object.freeze({
        userId: "u_demo_self",
        displayName: "林枫 (我)",
        muted: false,
        deafened: false,
        serverMuted: false,
        speaking: true,
        gameLanActive: true,
        virtualIpv4: "10.144.144.2",
        gameLanChannelId: "lan_squad_01"
      }),
      Object.freeze({
        userId: "u_demo_2",
        displayName: "阿泽",
        muted: false,
        deafened: false,
        serverMuted: false,
        speaking: false,
        gameLanActive: true,
        virtualIpv4: "10.144.144.3",
        gameLanChannelId: "lan_squad_01"
      }),
      Object.freeze({
        userId: "u_demo_3",
        displayName: "北辰",
        muted: true,
        deafened: false,
        serverMuted: false,
        speaking: false,
        gameLanActive: false,
        virtualIpv4: null,
        gameLanChannelId: null
      }),
      Object.freeze({
        userId: "u_demo_4",
        displayName: "星河",
        muted: false,
        deafened: false,
        serverMuted: false,
        speaking: false
      })
    ])
  });

  const DEMO_CHANNEL = Object.freeze({
    id: "ch_demo_text",
    name: "开黑大厅",
    kind: "text",
    parentId: null,
    hasPassword: false
  });

  const encoder = typeof TextEncoder === "function" ? new TextEncoder() : null;

  const state = {
    bridgeReady: false,
    previewMode: false,
    granted: new Set(),
    currentChannel: null,
    voiceState: null,
    customPresets: [],
    selectedPresetId: "minecraft",
    selectedHostUserId: null,
    sending: false,
    sendCooldownUntil: 0,
    lastSlotBadge: undefined,
    feedbackTimer: null,
    formStatusTimer: null
  };

  const els = {
    badgeEnv: document.getElementById("badge-env"),
    badgeChannel: document.getElementById("badge-channel"),
    badgeTransport: document.getElementById("badge-transport"),
    banner: document.getElementById("banner"),
    voiceSummary: document.getElementById("voice-summary"),
    lanOnlineCount: document.getElementById("lan-online-count"),
    btnRefresh: document.getElementById("btn-refresh"),
    memberList: document.getElementById("member-list"),
    memberEmpty: document.getElementById("member-empty"),
    selectedHostBadge: document.getElementById("selected-host-badge"),
    outputAddr: document.getElementById("output-addr"),
    btnCopyAddr: document.getElementById("btn-copy-addr"),
    outputArg: document.getElementById("output-arg"),
    btnCopyArg: document.getElementById("btn-copy-arg"),
    presetHint: document.getElementById("preset-hint"),
    outputMessage: document.getElementById("output-message"),
    btnCopyMsg: document.getElementById("btn-copy-msg"),
    btnSendMsg: document.getElementById("btn-send-msg"),
    actionFeedback: document.getElementById("action-feedback"),
    presetCount: document.getElementById("preset-count"),
    presetGrid: document.getElementById("preset-grid"),
    customPresetForm: document.getElementById("custom-preset-form"),
    inputName: document.getElementById("input-name"),
    inputPort: document.getElementById("input-port"),
    inputProtocol: document.getElementById("input-protocol"),
    inputArg: document.getElementById("input-arg"),
    inputNote: document.getElementById("input-note"),
    btnAddPreset: document.getElementById("btn-add-preset"),
    formStatus: document.getElementById("form-status")
  };

  function utf8ByteLength(str) {
    if (encoder) {
      return encoder.encode(str).length;
    }
    return unescape(encodeURIComponent(str)).length;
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

  function setFeedback(text, kind) {
    if (state.feedbackTimer) {
      clearTimeout(state.feedbackTimer);
      state.feedbackTimer = null;
    }
    els.actionFeedback.textContent = text || "";
    els.actionFeedback.className = "lh-feedback" + (kind ? " is-" + kind : "");
    if (text) {
      state.feedbackTimer = setTimeout(function () {
        els.actionFeedback.textContent = "";
        els.actionFeedback.className = "lh-feedback";
        state.feedbackTimer = null;
      }, 3200);
    }
  }

  function setFormStatus(text, kind) {
    if (state.formStatusTimer) {
      clearTimeout(state.formStatusTimer);
      state.formStatusTimer = null;
    }
    els.formStatus.textContent = text || "";
    els.formStatus.className = "lh-feedback" + (kind ? " is-" + kind : "");
    if (text) {
      state.formStatusTimer = setTimeout(function () {
        els.formStatus.textContent = "";
        els.formStatus.className = "lh-feedback";
        state.formStatusTimer = null;
      }, 3200);
    }
  }

  function toast(message, level) {
    if (!hasPerm("ui.slots")) return;
    bridgeCall("ui.toast", {
      message: String(message || "").slice(0, 200),
      level: level || "info"
    }).catch(function () {});
  }

  function updateSlotBadge(onlineCount, inVoice) {
    if (!hasPerm("ui.slots")) return;
    const nextBadge = inVoice && onlineCount > 0 ? String(onlineCount) : null;
    if (nextBadge === state.lastSlotBadge) return;
    state.lastSlotBadge = nextBadge;
    bridgeCall("ui.updateSlot", {
      slot: SLOT_ID,
      tooltip: inVoice ? "Game LAN 在线成员: " + onlineCount : "Game LAN 联机助手",
      badge: nextBadge
    }).catch(function () {});
  }

  function getTransportInfo(transport) {
    if (transport && Object.prototype.hasOwnProperty.call(TRANSPORT_META, transport)) {
      return TRANSPORT_META[transport];
    }
    return { label: "未知", badgeClass: "lh-badge lh-badge-muted" };
  }

  function getAllPresets() {
    return PRESETS.BUILTIN_PRESETS.concat(state.customPresets);
  }

  function getSelectedPreset() {
    const all = getAllPresets();
    const found = all.find(function (p) { return p.id === state.selectedPresetId; });
    return found || all[0] || null;
  }

  function getNormalizedMembers() {
    const vs = state.voiceState;
    if (!vs || !vs.inVoice) return [];
    const selfId = vs.self && typeof vs.self.userId === "string" ? vs.self.userId : null;
    const seen = new Set();
    const list = [];

    function pushMember(raw, isSelf) {
      if (!raw || typeof raw !== "object") return;
      const uid = typeof raw.userId === "string" ? raw.userId : "";
      if (!uid || seen.has(uid)) return;
      seen.add(uid);
      list.push({
        userId: uid,
        displayName: typeof raw.displayName === "string" && raw.displayName.trim() ? raw.displayName.trim() : uid,
        muted: Boolean(raw.muted),
        deafened: Boolean(raw.deafened),
        serverMuted: Boolean(raw.serverMuted),
        speaking: Boolean(raw.speaking),
        gameLanActive: typeof raw.gameLanActive === "boolean" ? raw.gameLanActive : null,
        virtualIpv4: PRESETS.sanitizeIpv4(raw.virtualIpv4),
        gameLanChannelId: PRESETS.validateChannelId(raw.gameLanChannelId),
        isSelf: Boolean(isSelf || (selfId && uid === selfId))
      });
    }

    if (vs.self) {
      pushMember(vs.self, true);
    }
    if (Array.isArray(vs.members)) {
      vs.members.forEach(function (m) { pushMember(m, false); });
    }
    return list;
  }

  function ensureValidSelectedHost(members) {
    if (state.selectedHostUserId) {
      const current = members.find(function (m) {
        return m.userId === state.selectedHostUserId && m.virtualIpv4;
      });
      if (current) return current;
    }
    const selfWithIp = members.find(function (m) { return m.isSelf && m.virtualIpv4; });
    const firstWithIp = selfWithIp || members.find(function (m) { return Boolean(m.virtualIpv4); }) || null;
    state.selectedHostUserId = firstWithIp ? firstWithIp.userId : null;
    return firstWithIp;
  }

  function getLanStatusInfo(active) {
    if (active === true) {
      return { label: "Game LAN 在线", cls: "lh-badge lh-badge-live" };
    }
    if (active === false) {
      return { label: "未启动", cls: "lh-badge lh-badge-danger" };
    }
    return { label: "状态未知", cls: "lh-badge lh-badge-muted" };
  }

  function copyText(text, successLabel) {
    if (!text) return Promise.resolve(false);
    const done = function () {
      setFeedback(successLabel || "已复制到剪贴板", "success");
      toast(successLabel || "已复制到剪贴板", "success");
      return true;
    };
    const fallbackCopy = function () {
      try {
        const ta = document.createElement("textarea");
        ta.value = text;
        ta.setAttribute("readonly", "");
        ta.className = "lh-copy-buffer";
        document.body.appendChild(ta);
        ta.select();
        const ok = document.execCommand("copy");
        document.body.removeChild(ta);
        if (ok) return done();
      } catch (_err) {
        // fall through
      }
      setFeedback("复制失败，请手动选中文本复制", "error");
      return false;
    };

    if (navigator.clipboard && typeof navigator.clipboard.writeText === "function") {
      return navigator.clipboard.writeText(text).then(done, fallbackCopy);
    }
    return Promise.resolve(fallbackCopy());
  }

  function saveCustomPresets() {
    if (!hasPerm("storage.kv")) return Promise.resolve(true);
    const payload = state.customPresets.map(function (p) {
      return {
        id: p.id,
        name: p.name,
        port: p.port,
        protocol: p.protocol,
        argTemplate: p.argTemplate,
        hint: p.hint
      };
    });
    const bytes = utf8ByteLength(JSON.stringify(payload));
    if (bytes > MAX_KEY_VALUE_BYTES) {
      setFormStatus("自定义预设体积超出 storage.kv 单键 64 KiB 限制", "error");
      return Promise.resolve(false);
    }
    return bridgeCall("storage.set", { key: CUSTOM_PRESETS_KEY, value: payload })
      .then(function () { return true; })
      .catch(function (err) {
        setFormStatus("保存失败: " + (err && err.code ? err.code : "未知错误"), "error");
        return false;
      });
  }

  function savePrefs() {
    if (!hasPerm("storage.kv")) return;
    bridgeCall("storage.set", {
      key: PREFS_KEY,
      value: { selectedPresetId: state.selectedPresetId }
    }).catch(function () {});
  }

  function renderStatusHeader() {
    if (state.bridgeReady) {
      els.badgeEnv.textContent = "已连接宿主";
      els.badgeEnv.className = "lh-badge lh-badge-live";
    } else {
      els.badgeEnv.textContent = "预览模式";
      els.badgeEnv.className = "lh-badge lh-badge-preview";
    }

    if (state.currentChannel && state.currentChannel.name) {
      els.badgeChannel.textContent = "频道: #" + state.currentChannel.name;
      els.badgeChannel.className = "lh-badge lh-badge-info";
    } else {
      els.badgeChannel.textContent = state.bridgeReady ? "无上下文频道" : "未连接频道";
      els.badgeChannel.className = "lh-badge lh-badge-neutral";
    }

    const vs = state.voiceState;
    const transportInfo = getTransportInfo(vs && vs.inVoice ? vs.activeTransport : null);
    els.badgeTransport.textContent = "传输: " + transportInfo.label;
    els.badgeTransport.className = transportInfo.badgeClass;
  }

  function renderMembers() {
    while (els.memberList.firstChild) {
      els.memberList.removeChild(els.memberList.firstChild);
    }

    const vs = state.voiceState;
    const members = getNormalizedMembers();
    const onlineCount = members.filter(function (m) { return m.gameLanActive === true; }).length;
    const transportInfo = getTransportInfo(vs && vs.inVoice ? vs.activeTransport : null);

    els.lanOnlineCount.textContent = "LAN 在线 " + onlineCount + "/" + members.length;
    els.lanOnlineCount.className = onlineCount > 0 ? "lh-badge lh-badge-live" : "lh-badge lh-badge-neutral";
    updateSlotBadge(onlineCount, Boolean(vs && vs.inVoice));

    if (!vs || !vs.inVoice || members.length === 0) {
      els.voiceSummary.textContent = state.bridgeReady && !hasPerm("voice.state")
        ? "未授予 voice.state 权限，无法读取语音频道成员。"
        : "当前未加入语音频道。";
      els.memberEmpty.hidden = false;
      ensureValidSelectedHost([]);
      return;
    }

    els.memberEmpty.hidden = true;
    const channelText = vs.channelId ? "语音频道 " + vs.channelId : "语音频道";
    els.voiceSummary.textContent = channelText + " · " + members.length + " 人 · 传输模式：" + transportInfo.label + "（点击带虚拟 IP 的成员设为房主）";

    const host = ensureValidSelectedHost(members);

    members.forEach(function (member) {
      const isSelected = Boolean(host && host.userId === member.userId);
      const row = document.createElement("div");
      row.setAttribute("role", "listitem");
      row.className = "lh-member-row"
        + (member.virtualIpv4 ? " is-selectable" : "")
        + (isSelected ? " is-selected" : "")
        + (member.speaking ? " is-speaking" : "");

      if (member.virtualIpv4) {
        row.tabIndex = 0;
        row.setAttribute("aria-selected", String(isSelected));
        const selectHost = function () {
          state.selectedHostUserId = member.userId;
          renderMembers();
          renderSharePanel();
        };
        row.addEventListener("click", function (ev) {
          if (ev.target && ev.target.closest("button")) return;
          selectHost();
        });
        row.addEventListener("keydown", function (ev) {
          if (ev.key === "Enter" || ev.key === " ") {
            ev.preventDefault();
            selectHost();
          }
        });
      }

      const identity = document.createElement("div");
      identity.className = "lh-member-identity";

      const avatar = document.createElement("span");
      avatar.className = "lh-avatar";
      avatar.textContent = member.displayName.slice(0, 1).toUpperCase();
      avatar.setAttribute("aria-hidden", "true");

      const meta = document.createElement("div");
      meta.className = "lh-member-meta";

      const nameRow = document.createElement("div");
      nameRow.className = "lh-member-name-row";

      const nameEl = document.createElement("span");
      nameEl.className = "lh-member-name";
      nameEl.textContent = member.displayName;
      nameRow.appendChild(nameEl);

      if (member.isSelf) {
        const selfPill = document.createElement("span");
        selfPill.className = "lh-pill lh-pill-self";
        selfPill.textContent = "我";
        nameRow.appendChild(selfPill);
      }

      if (isSelected) {
        const hostPill = document.createElement("span");
        hostPill.className = "lh-pill lh-pill-host";
        hostPill.textContent = "房主";
        nameRow.appendChild(hostPill);
      }

      if (member.muted || member.serverMuted) {
        const mutedPill = document.createElement("span");
        mutedPill.className = "lh-pill";
        mutedPill.textContent = member.serverMuted ? "被禁麦" : "静音";
        nameRow.appendChild(mutedPill);
      }

      meta.appendChild(nameRow);

      if (member.gameLanChannelId) {
        const chIdEl = document.createElement("span");
        chIdEl.className = "lh-member-channel-id";
        chIdEl.textContent = "网络ID: " + member.gameLanChannelId;
        meta.appendChild(chIdEl);
      }

      identity.appendChild(avatar);
      identity.appendChild(meta);

      const statusWrap = document.createElement("div");
      statusWrap.className = "lh-member-status";

      const lanInfo = getLanStatusInfo(member.gameLanActive);
      const lanBadge = document.createElement("span");
      lanBadge.className = lanInfo.cls;
      lanBadge.textContent = lanInfo.label;
      statusWrap.appendChild(lanBadge);

      const trBadge = document.createElement("span");
      trBadge.className = transportInfo.badgeClass;
      trBadge.textContent = transportInfo.label;
      statusWrap.appendChild(trBadge);

      const ipChip = document.createElement("span");
      ipChip.className = "lh-ip-chip" + (member.virtualIpv4 ? "" : " is-empty");
      ipChip.textContent = member.virtualIpv4 || "无虚拟 IP";
      statusWrap.appendChild(ipChip);

      const copyIpBtn = document.createElement("button");
      copyIpBtn.type = "button";
      copyIpBtn.className = "lh-btn lh-btn-secondary lh-btn-compact";
      copyIpBtn.textContent = "复制 IP";
      copyIpBtn.disabled = !member.virtualIpv4;
      copyIpBtn.addEventListener("click", function () {
        if (member.virtualIpv4) {
          copyText(member.virtualIpv4, "已复制 IP: " + member.virtualIpv4);
        }
      });
      statusWrap.appendChild(copyIpBtn);

      row.appendChild(identity);
      row.appendChild(statusWrap);
      els.memberList.appendChild(row);
    });
  }

  function renderPresets() {
    while (els.presetGrid.firstChild) {
      els.presetGrid.removeChild(els.presetGrid.firstChild);
    }

    const builtinCount = PRESETS.BUILTIN_PRESETS.length;
    const customCount = state.customPresets.length;
    els.presetCount.textContent = builtinCount + " 内置 · " + customCount + " 自定义";

    const activePreset = getSelectedPreset();
    const all = getAllPresets();

    all.forEach(function (preset) {
      const isSelected = Boolean(activePreset && activePreset.id === preset.id);
      const card = document.createElement("div");
      card.className = "lh-preset-card" + (isSelected ? " is-selected" : "");

      const trigger = document.createElement("button");
      trigger.type = "button";
      trigger.className = "lh-preset-trigger";
      trigger.setAttribute("aria-pressed", String(isSelected));
      trigger.addEventListener("click", function () {
        state.selectedPresetId = preset.id;
        renderPresets();
        renderSharePanel();
        savePrefs();
      });

      const top = document.createElement("div");
      top.className = "lh-preset-top";

      const name = document.createElement("span");
      name.className = "lh-preset-name";
      name.textContent = preset.name;

      const port = document.createElement("span");
      port.className = "lh-preset-port";
      port.textContent = ":" + preset.port;

      top.appendChild(name);
      top.appendChild(port);

      const meta = document.createElement("span");
      meta.className = "lh-preset-meta";
      meta.textContent = preset.protocol + " · " + (preset.subtitle || (preset.builtin ? "内置" : "自定义"));

      trigger.appendChild(top);
      trigger.appendChild(meta);
      card.appendChild(trigger);

      if (!preset.builtin) {
        const delBtn = document.createElement("button");
        delBtn.type = "button";
        delBtn.className = "lh-preset-delete";
        delBtn.title = "删除自定义预设";
        delBtn.setAttribute("aria-label", "删除 " + preset.name);
        delBtn.textContent = "×";
        delBtn.addEventListener("click", function () {
          state.customPresets = state.customPresets.filter(function (item) {
            return item.id !== preset.id;
          });
          if (state.selectedPresetId === preset.id) {
            state.selectedPresetId = PRESETS.BUILTIN_PRESETS[0].id;
            savePrefs();
          }
          renderPresets();
          renderSharePanel();
          saveCustomPresets().then(function (ok) {
            if (ok) {
              setFormStatus("已删除自定义预设: " + preset.name, "success");
            }
          });
        });
        card.appendChild(delBtn);
      }

      els.presetGrid.appendChild(card);
    });
  }

  function renderSharePanel() {
    const members = getNormalizedMembers();
    const host = ensureValidSelectedHost(members);
    const preset = getSelectedPreset();
    const vs = state.voiceState;
    const transportInfo = getTransportInfo(vs && vs.inVoice ? vs.activeTransport : null);

    if (host && host.virtualIpv4) {
      els.selectedHostBadge.textContent = "房主: " + host.displayName + " (" + host.virtualIpv4 + ")";
      els.selectedHostBadge.className = "lh-badge lh-badge-live";
    } else {
      els.selectedHostBadge.textContent = "未选择在线房主";
      els.selectedHostBadge.className = "lh-badge lh-badge-muted";
    }

    const addr = host && preset ? PRESETS.formatAddress(host.virtualIpv4, preset.port) : "";
    const arg = host && preset ? PRESETS.formatLaunchArg(preset, host.virtualIpv4, preset.port) : "";
    const message = host && preset ? PRESETS.formatRoomMessage({
      preset: preset,
      hostName: host.displayName,
      ip: host.virtualIpv4,
      transportLabel: transportInfo.label,
      channelId: host.gameLanChannelId
    }) : "";

    els.outputAddr.textContent = addr || "暂无可用虚拟 IP";
    els.outputArg.textContent = arg || "—";
    els.presetHint.textContent = preset ? preset.hint : "请选择游戏预设";
    els.outputMessage.textContent = message || "请先选择带有效虚拟 IPv4 的房主与游戏预设。";

    els.btnCopyAddr.disabled = !addr;
    els.btnCopyArg.disabled = !arg;
    els.btnCopyMsg.disabled = !message;

    const now = Date.now();
    const canSendLive = state.bridgeReady && hasPerm("message.send") && Boolean(state.currentChannel && state.currentChannel.id);
    const cooling = now < state.sendCooldownUntil;
    els.btnSendMsg.disabled = !message || state.sending || cooling || (state.bridgeReady && !canSendLive);

    if (state.bridgeReady && !hasPerm("message.send")) {
      els.btnSendMsg.title = "未授予 message.send 权限";
    } else if (state.bridgeReady && !state.currentChannel) {
      els.btnSendMsg.title = "当前没有上下文文字频道";
    } else if (state.previewMode) {
      els.btnSendMsg.title = "预览模式：点击将模拟发送结果";
    } else {
      els.btnSendMsg.title = "以当前用户身份发送至上下文频道";
    }
  }

  function renderAll() {
    renderStatusHeader();
    renderMembers();
    renderPresets();
    renderSharePanel();
  }

  function applyVoiceState(next) {
    if (!next || typeof next !== "object") return;
    state.voiceState = next;
    renderStatusHeader();
    renderMembers();
    renderSharePanel();
  }

  function refreshFromHost() {
    if (!state.bridgeReady) {
      renderAll();
      return Promise.resolve();
    }
    const tasks = [];
    if (hasPerm("voice.state")) {
      tasks.push(
        bridgeCall("voice.getState", {})
          .then(function (vs) {
            if (vs) applyVoiceState(vs);
          })
          .catch(function (err) {
            showBanner("读取语音状态失败: " + (err && err.code ? err.code : "未知错误"), true);
          })
      );
    }
    if (hasPerm("channel.read")) {
      tasks.push(
        bridgeCall("channel.getCurrent", {})
          .then(function (res) {
            state.currentChannel = res && res.channel ? res.channel : null;
            renderStatusHeader();
            renderSharePanel();
          })
          .catch(function () {})
      );
    }
    return Promise.all(tasks);
  }

  function loadStorage() {
    if (!hasPerm("storage.kv")) return Promise.resolve();
    return Promise.all([
      bridgeCall("storage.get", { key: CUSTOM_PRESETS_KEY })
        .then(function (res) {
          const list = res && Array.isArray(res.value) ? res.value : [];
          const clean = [];
          const seen = new Set();
          list.forEach(function (item) {
            const p = PRESETS.sanitizeCustomPreset(item);
            if (p && !seen.has(p.id) && clean.length < PRESETS.MAX_CUSTOM_PRESETS) {
              seen.add(p.id);
              clean.push(p);
            }
          });
          state.customPresets = clean;
        })
        .catch(function () {}),
      bridgeCall("storage.get", { key: PREFS_KEY })
        .then(function (res) {
          const prefs = res && res.value && typeof res.value === "object" ? res.value : null;
          if (prefs && typeof prefs.selectedPresetId === "string") {
            state.selectedPresetId = prefs.selectedPresetId;
          }
        })
        .catch(function () {})
    ]);
  }

  function handleSendMessage() {
    const members = getNormalizedMembers();
    const host = ensureValidSelectedHost(members);
    const preset = getSelectedPreset();
    if (!host || !preset) return;

    const transportInfo = getTransportInfo(state.voiceState && state.voiceState.inVoice ? state.voiceState.activeTransport : null);
    const content = PRESETS.formatRoomMessage({
      preset: preset,
      hostName: host.displayName,
      ip: host.virtualIpv4,
      transportLabel: transportInfo.label,
      channelId: host.gameLanChannelId
    });
    if (!content) return;

    if (!state.bridgeReady) {
      setFeedback("预览模式已模拟发送（在桌面宿主中将调用 message.send）", "success");
      return;
    }
    if (!hasPerm("message.send")) {
      setFeedback("缺少 message.send 权限，无法发送消息", "error");
      return;
    }

    state.sending = true;
    renderSharePanel();
    bridgeCall("message.send", { content: content })
      .then(function () {
        state.sendCooldownUntil = Date.now() + SEND_COOLDOWN_MS;
        setFeedback("已发送联机地址到当前频道", "success");
        toast("已发送 " + preset.name + " 联机地址", "success");
        setTimeout(function () {
          renderSharePanel();
        }, SEND_COOLDOWN_MS + 40);
      })
      .catch(function (err) {
        const code = err && err.code ? err.code : "SEND_FAILED";
        setFeedback("发送失败: " + code, "error");
        toast("发送联机地址失败: " + code, "error");
      })
      .then(function () {
        state.sending = false;
        renderSharePanel();
      });
  }

  function handleAddCustomPreset(ev) {
    ev.preventDefault();
    const name = els.inputName.value.trim();
    const port = PRESETS.validatePort(els.inputPort.value);
    const protocol = els.inputProtocol.value;
    const argTemplate = els.inputArg.value.trim();
    const hint = els.inputNote.value.trim();

    if (!name || name.length > 40) {
      setFormStatus("请输入 1–40 字的游戏名称", "error");
      els.inputName.focus();
      return;
    }
    if (!port) {
      setFormStatus("端口必须为 1–65535 的整数", "error");
      els.inputPort.focus();
      return;
    }
    if (state.customPresets.length >= PRESETS.MAX_CUSTOM_PRESETS) {
      setFormStatus("自定义预设已达上限 (" + PRESETS.MAX_CUSTOM_PRESETS + ")", "error");
      return;
    }

    const preset = PRESETS.sanitizeCustomPreset({
      id: PRESETS.slugifyId(name),
      name: name,
      port: port,
      protocol: protocol,
      argTemplate: argTemplate,
      hint: hint
    });
    if (!preset) {
      setFormStatus("预设参数无效，请检查输入", "error");
      return;
    }

    state.customPresets.push(preset);
    state.selectedPresetId = preset.id;
    renderPresets();
    renderSharePanel();
    savePrefs();

    saveCustomPresets().then(function (ok) {
      if (ok) {
        els.customPresetForm.reset();
        const msg = state.bridgeReady && hasPerm("storage.kv")
          ? "已保存预设: " + preset.name + " (:" + preset.port + ")"
          : "已添加预设（预览模式仅本次会话有效）";
        setFormStatus(msg, "success");
      }
    });
  }

  function bindEvents() {
    els.btnRefresh.addEventListener("click", function () {
      refreshFromHost().then(function () {
        setFeedback(state.bridgeReady ? "状态已刷新" : "已刷新演示数据", "success");
      });
    });

    els.btnCopyAddr.addEventListener("click", function () {
      const val = els.outputAddr.textContent;
      if (val && val !== "暂无可用虚拟 IP") {
        copyText(val, "已复制联机地址: " + val);
      }
    });

    els.btnCopyArg.addEventListener("click", function () {
      const val = els.outputArg.textContent;
      if (val && val !== "—") {
        copyText(val, "已复制启动参数: " + val);
      }
    });

    els.btnCopyMsg.addEventListener("click", function () {
      const val = els.outputMessage.textContent;
      if (val && val !== "请先选择带有效虚拟 IPv4 的房主与游戏预设。") {
        copyText(val, "已复制房间文案");
      }
    });

    els.btnSendMsg.addEventListener("click", handleSendMessage);
    els.customPresetForm.addEventListener("submit", handleAddCustomPreset);
  }

  function enterPreviewMode(reason) {
    state.bridgeReady = false;
    state.previewMode = true;
    state.voiceState = DEMO_VOICE_STATE;
    state.currentChannel = DEMO_CHANNEL;
    showBanner(reason || "未检测到 RushHushPluginBridge，已进入预览模式（使用演示数据；自定义预设仅本次会话有效）。", false);
    renderAll();
  }

  function subscribeBridgeEvents() {
    if (!BRIDGE || typeof BRIDGE.on !== "function") return;

    BRIDGE.on("theme.changed", function (data) {
      if (data && data.variables) {
        applyThemeVariables(data.variables);
      }
    });

    BRIDGE.on("window.visibilityChanged", function (data) {
      const hidden = Boolean(data && data.visible === false);
      document.documentElement.setAttribute("data-window-hidden", hidden ? "true" : "false");
    });

    BRIDGE.on("bridge.closing", function () {
      state.bridgeReady = false;
      showBanner("宿主正在关闭插件窗口。", false);
      renderStatusHeader();
      renderSharePanel();
    });

    if (hasPerm("voice.state")) {
      BRIDGE.on("voice.stateChanged", function (vs) {
        applyVoiceState(vs);
      });
    }

    if (hasPerm("channel.read")) {
      BRIDGE.on("channel.currentChanged", function (data) {
        state.currentChannel = data && data.channel ? data.channel : null;
        renderStatusHeader();
        renderSharePanel();
      });
    }
  }

  function init() {
    bindEvents();

    if (!BRIDGE || typeof BRIDGE.call !== "function") {
      enterPreviewMode();
      return;
    }

    const readyPromise = typeof BRIDGE.ready === "function"
      ? BRIDGE.ready()
      : bridgeCall("host.getContext", {});

    readyPromise
      .then(function (ctx) {
        state.bridgeReady = true;
        state.previewMode = false;
        const perms = ctx && Array.isArray(ctx.grantedPermissions) ? ctx.grantedPermissions : [];
        state.granted = new Set(perms);
        if (ctx && ctx.theme && ctx.theme.variables) {
          applyThemeVariables(ctx.theme.variables);
        }
        showBanner("", false);
        subscribeBridgeEvents();
        return loadStorage()
          .then(refreshFromHost)
          .then(renderAll);
      })
      .catch(function (err) {
        const code = err && err.code ? err.code : "HANDSHAKE_FAILED";
        enterPreviewMode("连接宿主 Bridge 失败 (" + code + ")，已切换为预览模式。");
      });
  }

  init();
})();
