(function () {
  "use strict";

  const IPV4_RE = /^(?:(?:25[0-5]|2[0-4][0-9]|1[0-9]{2}|[1-9]?[0-9])\.){3}(?:25[0-5]|2[0-4][0-9]|1[0-9]{2}|[1-9]?[0-9])$/;
  const CHANNEL_ID_RE = /^[A-Za-z0-9_-]{1,64}$/;
  const PRESET_ID_RE = /^[a-z0-9._-]{1,64}$/;
  const ALLOWED_PROTOCOLS = Object.freeze(["UDP", "TCP", "UDP/TCP"]);
  const MAX_CUSTOM_PRESETS = 32;

  const BUILTIN_PRESETS = Object.freeze([
    Object.freeze({
      id: "minecraft",
      name: "Minecraft",
      subtitle: "Java 版局域网",
      port: 25565,
      protocol: "TCP",
      argTemplate: "{addr}",
      hint: "多人游戏 -> 直接连接，填入上方地址（注意开放对局后的动态端口可自定义添加）。",
      builtin: true
    }),
    Object.freeze({
      id: "palworld",
      name: "Palworld",
      subtitle: "幻兽帕鲁",
      port: 8211,
      protocol: "UDP",
      argTemplate: "{addr}",
      hint: "加入多人游戏（专用服务器），底部输入框填入上方 IP:端口。",
      builtin: true
    }),
    Object.freeze({
      id: "terraria",
      name: "Terraria",
      subtitle: "泰拉瑞亚",
      port: 7777,
      protocol: "TCP",
      argTemplate: "-j {ip} -p {port}",
      hint: "多人游戏 -> 通过 IP 加入，分别填写虚拟 IP 与端口 7777。",
      builtin: true
    }),
    Object.freeze({
      id: "stardew-valley",
      name: "Stardew Valley",
      subtitle: "星露谷物语",
      port: 24642,
      protocol: "UDP",
      argTemplate: "{addr}",
      hint: "合作 -> 加入局域网游戏，输入房主虚拟 IP（默认端口 24642）。",
      builtin: true
    }),
    Object.freeze({
      id: "cs2",
      name: "CS2",
      subtitle: "Counter-Strike 2",
      port: 27015,
      protocol: "UDP/TCP",
      argTemplate: "connect {addr}",
      hint: "开启开发者控制台 (~)，执行 connect 指令直连房主。",
      builtin: true
    }),
    Object.freeze({
      id: "l4d2",
      name: "Left 4 Dead 2",
      subtitle: "求生之路 2",
      port: 27015,
      protocol: "UDP/TCP",
      argTemplate: "connect {addr}",
      hint: "房主开启 sv_lan 1 后，队友在控制台执行 connect 指令加入。",
      builtin: true
    })
  ]);

  function validatePort(raw) {
    if (typeof raw === "number") {
      return Number.isInteger(raw) && raw >= 1 && raw <= 65535 ? raw : null;
    }
    if (typeof raw === "string") {
      const trimmed = raw.trim();
      if (!/^\d{1,5}$/.test(trimmed)) return null;
      const num = Number(trimmed);
      return Number.isInteger(num) && num >= 1 && num <= 65535 ? num : null;
    }
    return null;
  }

  function sanitizeIpv4(raw) {
    if (typeof raw !== "string") return null;
    const trimmed = raw.trim();
    if (!trimmed) return null;
    let host = trimmed;
    const slashIdx = trimmed.indexOf("/");
    if (slashIdx !== -1) {
      const prefix = trimmed.slice(slashIdx + 1);
      if (!/^\d{1,2}$/.test(prefix)) return null;
      const prefixNum = Number(prefix);
      if (prefixNum < 0 || prefixNum > 32) return null;
      host = trimmed.slice(0, slashIdx);
    }
    return IPV4_RE.test(host) ? host : null;
  }

  function validateChannelId(raw) {
    if (typeof raw !== "string") return null;
    return CHANNEL_ID_RE.test(raw) ? raw : null;
  }

  function formatAddress(ip, port) {
    const cleanIp = sanitizeIpv4(ip);
    const cleanPort = validatePort(port);
    if (!cleanIp || !cleanPort) return "";
    return cleanIp + ":" + cleanPort;
  }

  function formatLaunchArg(preset, ip, port) {
    const addr = formatAddress(ip, port);
    if (!addr) return "";
    const tpl = preset && typeof preset.argTemplate === "string" && preset.argTemplate.trim()
      ? preset.argTemplate.trim()
      : "{addr}";
    return tpl
      .replace(/\{addr\}/g, addr)
      .replace(/\{ip\}/g, sanitizeIpv4(ip))
      .replace(/\{port\}/g, String(validatePort(port)));
  }

  function slugifyId(name) {
    const base = String(name || "")
      .toLowerCase()
      .replace(/[^a-z0-9._-]+/g, "-")
      .replace(/^-+|-+$/g, "")
      .replace(/\.{2,}/g, ".")
      .slice(0, 32);
    const suffix = Date.now().toString(36).slice(-6);
    const id = "custom-" + (base || "game") + "-" + suffix;
    return id.slice(0, 64);
  }

  function sanitizeCustomPreset(raw) {
    if (!raw || typeof raw !== "object") return null;
    const name = typeof raw.name === "string" ? raw.name.trim() : "";
    if (!name || name.length > 40) return null;
    const port = validatePort(raw.port);
    if (!port) return null;
    const protocol = ALLOWED_PROTOCOLS.includes(raw.protocol) ? raw.protocol : "UDP";
    const argTemplate = typeof raw.argTemplate === "string" ? raw.argTemplate.trim().slice(0, 120) : "";
    const hint = typeof raw.hint === "string" ? raw.hint.trim().slice(0, 80) : "";
    const id = typeof raw.id === "string" && PRESET_ID_RE.test(raw.id) && !raw.id.includes("..")
      ? raw.id
      : slugifyId(name);
    return {
      id: id,
      name: name,
      subtitle: "自定义预设",
      port: port,
      protocol: protocol,
      argTemplate: argTemplate || "{addr}",
      hint: hint || "填入上方联机地址加入房主。",
      builtin: false
    };
  }

  function formatRoomMessage(options) {
    const preset = options && options.preset ? options.preset : null;
    const hostName = options && typeof options.hostName === "string" ? options.hostName.trim() : "";
    const ip = options ? sanitizeIpv4(options.ip) : null;
    const transportLabel = options && typeof options.transportLabel === "string" ? options.transportLabel : "";
    const channelId = options ? validateChannelId(options.channelId) : null;
    if (!preset || !ip) return "";

    const addr = formatAddress(ip, preset.port);
    const arg = formatLaunchArg(preset, ip, preset.port);
    const lines = [
      "[Game LAN 联机] " + preset.name + (hostName ? "（房主：" + hostName + "）" : ""),
      "地址：" + addr + " (" + preset.protocol + ")"
    ];
    if (arg && arg !== addr) {
      lines.push("指令：" + arg);
    }
    const meta = [];
    if (transportLabel) meta.push("传输：" + transportLabel);
    if (channelId) meta.push("网络：" + channelId);
    if (meta.length > 0) {
      lines.push(meta.join(" · "));
    }
    return lines.join("\n").slice(0, 2000);
  }

  window.LanHelperPresets = Object.freeze({
    BUILTIN_PRESETS: BUILTIN_PRESETS,
    ALLOWED_PROTOCOLS: ALLOWED_PROTOCOLS,
    MAX_CUSTOM_PRESETS: MAX_CUSTOM_PRESETS,
    validatePort: validatePort,
    sanitizeIpv4: sanitizeIpv4,
    validateChannelId: validateChannelId,
    formatAddress: formatAddress,
    formatLaunchArg: formatLaunchArg,
    slugifyId: slugifyId,
    sanitizeCustomPreset: sanitizeCustomPreset,
    formatRoomMessage: formatRoomMessage
  });
})();
