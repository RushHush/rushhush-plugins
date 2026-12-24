(function (root, factory) {
  "use strict";
  const api = factory();
  if (typeof module === "object" && module.exports) {
    module.exports = api;
  }
  if (root) {
    root.MusicBotParser = api;
  }
})(typeof globalThis !== "undefined" ? globalThis : this, function () {
  "use strict";

  const BOT_AUTHOR_ID = "plugin:rushhush.music-bot";
  const BOT_DISPLAY_NAME = "Music Bot";
  const MAX_SOURCE_LENGTH = 1800;
  const VALID_STATES = Object.freeze(["stopped", "playing", "paused"]);
  const VALID_LOOPS = Object.freeze(["off", "one", "all"]);
  const CONTROL_CHAR_RE = /[\u0000-\u001f\u007f]/;
  const SCHEME_RE = /^[A-Za-z][A-Za-z0-9+.-]*:/;
  const WINDOWS_DRIVE_RE = /^[A-Za-z]:[\\/]/;

  function createEmptyBotState() {
    return {
      state: "stopped",
      loopMode: "off",
      current: null,
      queue: [],
      synced: false,
      lastUpdatedAt: null
    };
  }

  function cloneState(prev) {
    const base = prev && typeof prev === "object" ? prev : createEmptyBotState();
    return {
      state: VALID_STATES.includes(base.state) ? base.state : "stopped",
      loopMode: VALID_LOOPS.includes(base.loopMode) ? base.loopMode : "off",
      current: typeof base.current === "string" && base.current.length > 0 ? base.current : null,
      queue: Array.isArray(base.queue) ? base.queue.slice() : [],
      synced: Boolean(base.synced),
      lastUpdatedAt: base.lastUpdatedAt || null
    };
  }

  function isMusicBotMessage(msg) {
    if (!msg || typeof msg !== "object") return false;
    return msg.authorId === BOT_AUTHOR_ID || msg.authorDisplayName === BOT_DISPLAY_NAME;
  }

  function parseMusicBotMessage(content, prevState, timestamp) {
    const next = cloneState(prevState);
    const result = {
      matched: false,
      kind: "unknown",
      isError: false,
      errorText: null,
      state: next
    };

    if (typeof content !== "string") {
      return result;
    }

    const trimmed = content.trim();
    if (!trimmed) {
      return result;
    }

    const ts = timestamp || new Date().toISOString();

    if (trimmed.startsWith("Error:")) {
      result.matched = true;
      result.kind = "error";
      result.isError = true;
      result.errorText = trimmed.slice("Error:".length).trim() || "Unknown error";
      next.lastUpdatedAt = ts;
      return result;
    }

    // Full /queue snapshot:
    // State: <playing|paused|stopped> | Loop: <off|one|all>
    // Now playing: <title>
    // Queue is empty. | Up next: (empty) | Up next:\n1. <title>
    const headerMatch = /^State:\s*(playing|paused|stopped)\s*\|\s*Loop:\s*(off|one|all)(?:\r?\n|$)/i.exec(trimmed);
    if (headerMatch) {
      const lines = trimmed.split(/\r?\n/);
      let current = null;
      const queue = [];
      let inUpNext = false;

      for (let i = 1; i < lines.length; i += 1) {
        const line = lines[i].trim();
        if (!line) continue;
        if (line.startsWith("Now playing:")) {
          current = line.slice("Now playing:".length).trim() || null;
          inUpNext = false;
        } else if (line === "Queue is empty.") {
          queue.length = 0;
          inUpNext = false;
        } else if (line === "Up next: (empty)") {
          queue.length = 0;
          inUpNext = false;
        } else if (line === "Up next:") {
          inUpNext = true;
        } else if (inUpNext) {
          const itemMatch = /^\d+\.\s*(.+)$/.exec(line);
          if (itemMatch) {
            queue.push(itemMatch[1].trim());
          }
        }
      }

      next.state = headerMatch[1].toLowerCase();
      next.loopMode = headerMatch[2].toLowerCase();
      next.current = current;
      next.queue = queue;
      next.synced = true;
      next.lastUpdatedAt = ts;
      result.matched = true;
      result.kind = "queue";
      return result;
    }

    if (trimmed.startsWith("Playing:") || trimmed.startsWith("Now playing:")) {
      const prefix = trimmed.startsWith("Playing:") ? "Playing:" : "Now playing:";
      const title = trimmed.slice(prefix.length).trim();
      next.state = "playing";
      if (title) {
        next.current = title;
        if (next.queue.length > 0 && next.queue[0] === title) {
          next.queue.shift();
        }
      }
      next.lastUpdatedAt = ts;
      result.matched = true;
      result.kind = "playing";
      return result;
    }

    const queuedMatch = /^Queued\s*\(#(\d+)\):\s*(.+)$/.exec(trimmed);
    if (queuedMatch) {
      const title = queuedMatch[2].trim();
      if (title) {
        next.queue.push(title);
      }
      next.lastUpdatedAt = ts;
      result.matched = true;
      result.kind = "queued";
      return result;
    }

    const skippedMatch = /^Skipped:\s*(.+)$/.exec(trimmed);
    if (skippedMatch) {
      const skippedTitle = skippedMatch[1].trim();
      if (next.current === skippedTitle) {
        next.current = null;
      }
      next.lastUpdatedAt = ts;
      result.matched = true;
      result.kind = "skipped";
      return result;
    }

    if (trimmed === "Playback paused." || trimmed === "Playback is already paused.") {
      next.state = "paused";
      next.lastUpdatedAt = ts;
      result.matched = true;
      result.kind = "paused";
      return result;
    }

    if (trimmed === "Playback resumed." || trimmed === "Playback is already running.") {
      next.state = "playing";
      next.lastUpdatedAt = ts;
      result.matched = true;
      result.kind = "resumed";
      return result;
    }

    const loopMatch = /^Loop mode(?:\s+set\s+to)?:\s*(off|one|all)\.?$/i.exec(trimmed)
      || /^Loop mode set to\s+(off|one|all)\.?$/i.exec(trimmed);
    if (loopMatch) {
      next.loopMode = loopMatch[1].toLowerCase();
      next.lastUpdatedAt = ts;
      result.matched = true;
      result.kind = "loop";
      return result;
    }

    if (
      trimmed === "Stopped playback and cleared queue."
      || trimmed === "Playback is already stopped."
    ) {
      next.state = "stopped";
      next.current = null;
      next.queue = [];
      next.lastUpdatedAt = ts;
      result.matched = true;
      result.kind = "stopped";
      return result;
    }

    if (trimmed === "Nothing is currently playing.") {
      next.state = "stopped";
      next.current = null;
      next.lastUpdatedAt = ts;
      result.matched = true;
      result.kind = "idle";
      return result;
    }

    return result;
  }

  function compareMessagesChronological(a, b) {
    const ta = Date.parse(a && a.createdAt ? a.createdAt : "");
    const tb = Date.parse(b && b.createdAt ? b.createdAt : "");
    if (!Number.isNaN(ta) && !Number.isNaN(tb) && ta !== tb) {
      return ta - tb;
    }
    const sa = String(a && a.createdAt ? a.createdAt : "");
    const sb = String(b && b.createdAt ? b.createdAt : "");
    if (sa < sb) return -1;
    if (sa > sb) return 1;
    return 0;
  }

  function hydrateStateFromMessages(messages) {
    let state = createEmptyBotState();
    let lastError = null;
    if (!Array.isArray(messages) || messages.length === 0) {
      return { state, lastError };
    }

    const ordered = messages
      .filter(isMusicBotMessage)
      .slice()
      .sort(compareMessagesChronological);

    for (let i = 0; i < ordered.length; i += 1) {
      const msg = ordered[i];
      const parsed = parseMusicBotMessage(msg.content, state, msg.createdAt || null);
      if (parsed.matched) {
        state = parsed.state;
        if (parsed.isError) {
          lastError = parsed.errorText;
        }
      }
    }

    return { state, lastError };
  }

  function deriveTitleFromSource(source) {
    const raw = typeof source === "string" ? source.trim() : "";
    if (!raw) return "未知曲目";

    if (!WINDOWS_DRIVE_RE.test(raw) && SCHEME_RE.test(raw)) {
      try {
        const parsed = new URL(raw);
        const parts = parsed.pathname.split("/").filter(Boolean);
        if (parts.length > 0) {
          const last = parts[parts.length - 1];
          try {
            return decodeURIComponent(last).slice(0, 80);
          } catch (_) {
            return last.slice(0, 80);
          }
        }
        return (parsed.host || raw).slice(0, 80);
      } catch (_) {
        return raw.slice(0, 80);
      }
    }

    const normalized = raw.replace(/\\/g, "/");
    const segments = normalized.split("/").filter(Boolean);
    const tail = segments.length > 0 ? segments[segments.length - 1] : raw;
    return tail.slice(0, 80);
  }

  function validatePlayInput(raw) {
    if (typeof raw !== "string") {
      return { ok: false, error: "请输入音频直链或服务器本地路径。" };
    }
    const source = raw.trim();
    if (!source) {
      return { ok: false, error: "请输入音频直链或服务器本地路径。" };
    }
    if (CONTROL_CHAR_RE.test(source)) {
      return { ok: false, error: "输入包含非法换行或控制字符。" };
    }
    if (source.length > MAX_SOURCE_LENGTH) {
      return { ok: false, error: "链接或路径长度超出上限（最多 " + MAX_SOURCE_LENGTH + " 字符）。" };
    }

    if (!WINDOWS_DRIVE_RE.test(source) && SCHEME_RE.test(source)) {
      let parsed;
      try {
        parsed = new URL(source);
      } catch (_) {
        return { ok: false, error: "URL 格式无效，请检查后重试。" };
      }
      if (parsed.protocol !== "http:" && parsed.protocol !== "https:") {
        return { ok: false, error: "仅支持 http 或 https 协议的音频直链。" };
      }
      if (parsed.username || parsed.password) {
        return { ok: false, error: "不允许在 URL 中携带账号或密码。" };
      }
      if (!parsed.hostname) {
        return { ok: false, error: "URL 缺少有效主机名。" };
      }
      return {
        ok: true,
        source: parsed.toString(),
        title: deriveTitleFromSource(parsed.toString()),
        isUrl: true,
        error: null
      };
    }

    return {
      ok: true,
      source: source,
      title: deriveTitleFromSource(source),
      isUrl: false,
      error: null
    };
  }

  return {
    BOT_AUTHOR_ID,
    BOT_DISPLAY_NAME,
    MAX_SOURCE_LENGTH,
    createEmptyBotState,
    isMusicBotMessage,
    parseMusicBotMessage,
    hydrateStateFromMessages,
    deriveTitleFromSource,
    validatePlayInput
  };
});
