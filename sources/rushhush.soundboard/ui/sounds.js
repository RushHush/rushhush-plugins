(function () {
  "use strict";

  const AudioCtxCtor = window.AudioContext || window.webkitAudioContext || null;
  const OfflineAudioCtxCtor = window.OfflineAudioContext || window.webkitOfflineAudioContext || null;

  const MIX_SAMPLE_RATE = 48000;
  const MIX_CHANNELS = 1;
  const MIX_MAX_DURATION_MS = 5000;
  const MIX_MAX_SAMPLES = (MIX_SAMPLE_RATE * MIX_MAX_DURATION_MS) / 1000; // 240000
  const MIX_MAX_BYTES = 524288; // 512 KiB
  const MIX_MAX_BASE64_LEN = 700000;
  const MIX_TAIL_PAD_MS = 40;
  const MIX_FADE_OUT_SAMPLES = 720; // 15ms fade-out when truncating > 5s clips

  let audioCtx = null;
  let masterGain = null;
  let noiseBuffer = null;
  let currentVolume = 0.75;
  let isMuted = false;
  const activeHandles = new Set();
  const decodedCache = new Map();
  const pcmCache = new Map();

  function isOfflineContext(ctx) {
    return Boolean(OfflineAudioCtxCtor && ctx instanceof OfflineAudioCtxCtor);
  }

  function ensureContext() {
    if (!AudioCtxCtor) {
      throw new Error("当前环境不支持 WebAudio");
    }
    if (!audioCtx) {
      audioCtx = new AudioCtxCtor();
      masterGain = audioCtx.createGain();
      masterGain.gain.value = isMuted ? 0 : currentVolume;
      masterGain.connect(audioCtx.destination);
    }
    if (audioCtx.state === "suspended") {
      audioCtx.resume().catch(function () {});
    }
    return { ctx: audioCtx, out: masterGain };
  }

  function getNoiseBuffer(ctx) {
    const offline = isOfflineContext(ctx);
    if (!offline && noiseBuffer && noiseBuffer.sampleRate === ctx.sampleRate) {
      return noiseBuffer;
    }
    const length = Math.floor(ctx.sampleRate * 1.2);
    const buffer = ctx.createBuffer(1, length, ctx.sampleRate);
    const data = buffer.getChannelData(0);
    for (let i = 0; i < length; i += 1) {
      data[i] = Math.random() * 2 - 1;
    }
    if (!offline) {
      noiseBuffer = buffer;
    }
    return buffer;
  }

  function trackNode(node, cleanupMs, ctx) {
    if (ctx && isOfflineContext(ctx)) {
      return { stop: function () {} };
    }
    const handle = {
      stop: function () {
        try {
          if (typeof node.stop === "function") {
            node.stop();
          }
        } catch (_) {}
        try {
          node.disconnect();
        } catch (_) {}
      }
    };
    activeHandles.add(handle);
    if (cleanupMs > 0) {
      window.setTimeout(function () {
        activeHandles.delete(handle);
      }, cleanupMs + 120);
    }
    return handle;
  }

  function scheduleTone(ctx, out, opts) {
    const start = opts.start;
    const duration = opts.duration;
    const osc = ctx.createOscillator();
    const gain = ctx.createGain();
    osc.type = opts.type || "sine";
    osc.frequency.setValueAtTime(opts.freq, start);
    if (typeof opts.endFreq === "number") {
      osc.frequency.exponentialRampToValueAtTime(Math.max(20, opts.endFreq), start + duration);
    }
    const peak = typeof opts.gain === "number" ? opts.gain : 0.25;
    const attack = typeof opts.attack === "number" ? opts.attack : 0.01;
    gain.gain.setValueAtTime(0.0001, start);
    gain.gain.linearRampToValueAtTime(peak, start + attack);
    gain.gain.exponentialRampToValueAtTime(0.0001, start + duration);

    let dest = out;
    if (opts.filterFreq) {
      const filter = ctx.createBiquadFilter();
      filter.type = opts.filterType || "lowpass";
      filter.frequency.setValueAtTime(opts.filterFreq, start);
      filter.Q.setValueAtTime(opts.filterQ || 2.5, start);
      gain.connect(filter);
      filter.connect(dest);
    } else {
      gain.connect(dest);
    }

    osc.connect(gain);
    osc.start(start);
    osc.stop(start + duration + 0.02);
    trackNode(osc, (start - ctx.currentTime + duration) * 1000, ctx);
  }

  function scheduleNoise(ctx, out, opts) {
    const start = opts.start;
    const duration = opts.duration;
    const src = ctx.createBufferSource();
    src.buffer = getNoiseBuffer(ctx);
    const filter = ctx.createBiquadFilter();
    filter.type = opts.filterType || "highpass";
    filter.frequency.setValueAtTime(opts.freq || 1800, start);
    filter.Q.setValueAtTime(opts.q || 1.2, start);
    const gain = ctx.createGain();
    const peak = typeof opts.gain === "number" ? opts.gain : 0.2;
    gain.gain.setValueAtTime(0.0001, start);
    gain.gain.linearRampToValueAtTime(peak, start + 0.008);
    gain.gain.exponentialRampToValueAtTime(0.0001, start + duration);
    src.connect(filter);
    filter.connect(gain);
    gain.connect(out);
    src.start(start);
    src.stop(start + duration + 0.02);
    trackNode(src, (start - ctx.currentTime + duration) * 1000, ctx);
  }

  const BUILTIN_SOUNDS = Object.freeze([
    {
      id: "airhorn",
      name: "汽笛 Airhorn",
      icon: "AH",
      hotkey: "1",
      category: "hype",
      durationMs: 760,
      play: function (ctx, out) {
        const now = ctx.currentTime;
        const freqs = [420, 446, 560, 840];
        const bursts = [
          { offset: 0, dur: 0.14 },
          { offset: 0.18, dur: 0.14 },
          { offset: 0.36, dur: 0.38 }
        ];
        bursts.forEach(function (b) {
          freqs.forEach(function (f) {
            scheduleTone(ctx, out, {
              type: "sawtooth",
              freq: f,
              endFreq: f * 0.96,
              start: now + b.offset,
              duration: b.dur,
              gain: 0.09,
              attack: 0.006,
              filterFreq: 2100,
              filterQ: 2.2
            });
          });
        });
      }
    },
    {
      id: "victory",
      name: "胜利 Victory",
      icon: "VC",
      hotkey: "2",
      category: "hype",
      durationMs: 920,
      play: function (ctx, out) {
        const now = ctx.currentTime;
        const notes = [523.25, 659.25, 783.99, 1046.5];
        notes.forEach(function (n, idx) {
          const t = now + idx * 0.11;
          scheduleTone(ctx, out, {
            type: "triangle",
            freq: n,
            start: t,
            duration: idx === notes.length - 1 ? 0.56 : 0.24,
            gain: 0.22,
            attack: 0.01
          });
          scheduleTone(ctx, out, {
            type: "sine",
            freq: n * 2,
            start: t,
            duration: idx === notes.length - 1 ? 0.48 : 0.18,
            gain: 0.08,
            attack: 0.01
          });
        });
      }
    },
    {
      id: "drum",
      name: "战鼓 Drum",
      icon: "DR",
      hotkey: "3",
      category: "hype",
      durationMs: 650,
      play: function (ctx, out) {
        const now = ctx.currentTime;
        [0, 0.16, 0.34].forEach(function (offset, idx) {
          const peak = idx === 2 ? 0.45 : 0.34;
          scheduleTone(ctx, out, {
            type: "sine",
            freq: idx === 2 ? 155 : 130,
            endFreq: 42,
            start: now + offset,
            duration: 0.28,
            gain: peak,
            attack: 0.005
          });
          scheduleNoise(ctx, out, {
            start: now + offset,
            duration: 0.09,
            freq: 620,
            filterType: "bandpass",
            q: 0.9,
            gain: 0.16
          });
        });
      }
    },
    {
      id: "rimshot",
      name: "捧哏 Rimshot",
      icon: "RS",
      hotkey: "4",
      category: "reaction",
      durationMs: 820,
      play: function (ctx, out) {
        const now = ctx.currentTime;
        // Ba
        scheduleTone(ctx, out, {
          type: "sine",
          freq: 185,
          endFreq: 95,
          start: now,
          duration: 0.13,
          gain: 0.34,
          attack: 0.004
        });
        // Dum
        scheduleTone(ctx, out, {
          type: "sine",
          freq: 145,
          endFreq: 68,
          start: now + 0.18,
          duration: 0.18,
          gain: 0.38,
          attack: 0.004
        });
        scheduleNoise(ctx, out, {
          start: now + 0.18,
          duration: 0.09,
          freq: 1400,
          filterType: "bandpass",
          q: 1.5,
          gain: 0.18
        });
        // Tss
        scheduleNoise(ctx, out, {
          start: now + 0.38,
          duration: 0.42,
          freq: 5200,
          filterType: "highpass",
          q: 0.7,
          gain: 0.22
        });
      }
    },
    {
      id: "fail",
      name: "翻车 Fail",
      icon: "FL",
      hotkey: "5",
      category: "reaction",
      durationMs: 1120,
      play: function (ctx, out) {
        const now = ctx.currentTime;
        const steps = [
          { f: 311.13, ef: 300, t: 0, d: 0.24 },
          { f: 293.66, ef: 282, t: 0.25, d: 0.24 },
          { f: 277.18, ef: 266, t: 0.50, d: 0.24 },
          { f: 261.63, ef: 222, t: 0.75, d: 0.38 }
        ];
        steps.forEach(function (s) {
          scheduleTone(ctx, out, {
            type: "sawtooth",
            freq: s.f,
            endFreq: s.ef,
            start: now + s.t,
            duration: s.d,
            gain: 0.18,
            attack: 0.02,
            filterFreq: 860,
            filterQ: 2.0
          });
        });
      }
    },
    {
      id: "laugh",
      name: "笑声脉冲 Laugh",
      icon: "HA",
      hotkey: "6",
      category: "reaction",
      durationMs: 740,
      play: function (ctx, out) {
        const now = ctx.currentTime;
        const pulses = [
          { t: 0, f: 520 },
          { t: 0.16, f: 490 },
          { t: 0.32, f: 460 },
          { t: 0.48, f: 420 }
        ];
        pulses.forEach(function (p) {
          scheduleTone(ctx, out, {
            type: "triangle",
            freq: p.f,
            endFreq: p.f * 0.78,
            start: now + p.t,
            duration: 0.13,
            gain: 0.24,
            attack: 0.012,
            filterFreq: 1400,
            filterType: "bandpass",
            filterQ: 3.0
          });
          scheduleNoise(ctx, out, {
            start: now + p.t,
            duration: 0.08,
            freq: 1600,
            filterType: "bandpass",
            q: 2.2,
            gain: 0.09
          });
        });
      }
    },
    {
      id: "gg",
      name: "GG 铃音",
      icon: "GG",
      hotkey: "7",
      category: "cue",
      durationMs: 820,
      play: function (ctx, out) {
        const now = ctx.currentTime;
        scheduleTone(ctx, out, {
          type: "sine",
          freq: 783.99,
          start: now,
          duration: 0.42,
          gain: 0.24,
          attack: 0.008
        });
        scheduleTone(ctx, out, {
          type: "sine",
          freq: 1174.66,
          start: now + 0.14,
          duration: 0.64,
          gain: 0.22,
          attack: 0.008
        });
        scheduleTone(ctx, out, {
          type: "triangle",
          freq: 1567.98,
          start: now + 0.14,
          duration: 0.48,
          gain: 0.09,
          attack: 0.01
        });
      }
    },
    {
      id: "alert",
      name: "警报 Alert",
      icon: "AL",
      hotkey: "8",
      category: "cue",
      durationMs: 680,
      play: function (ctx, out) {
        const now = ctx.currentTime;
        [0, 0.22, 0.44].forEach(function (offset) {
          scheduleTone(ctx, out, {
            type: "square",
            freq: 880,
            endFreq: 1180,
            start: now + offset,
            duration: 0.15,
            gain: 0.12,
            attack: 0.008,
            filterFreq: 2600,
            filterQ: 1.5
          });
        });
      }
    },
    {
      id: "countdown",
      name: "倒计时 Beep",
      icon: "32",
      hotkey: "9",
      category: "cue",
      durationMs: 1220,
      play: function (ctx, out) {
        const now = ctx.currentTime;
        [0, 0.34, 0.68].forEach(function (offset) {
          scheduleTone(ctx, out, {
            type: "sine",
            freq: 660,
            start: now + offset,
            duration: 0.14,
            gain: 0.24,
            attack: 0.005
          });
        });
        scheduleTone(ctx, out, {
          type: "sine",
          freq: 1320,
          start: now + 1.0,
          duration: 0.22,
          gain: 0.28,
          attack: 0.005
        });
      }
    },
    {
      id: "ready",
      name: "就绪 Ready",
      icon: "OK",
      hotkey: "0",
      category: "cue",
      durationMs: 560,
      play: function (ctx, out) {
        const now = ctx.currentTime;
        scheduleTone(ctx, out, {
          type: "sine",
          freq: 587.33,
          start: now,
          duration: 0.16,
          gain: 0.22,
          attack: 0.006
        });
        scheduleTone(ctx, out, {
          type: "sine",
          freq: 987.77,
          start: now + 0.09,
          duration: 0.44,
          gain: 0.22,
          attack: 0.008
        });
      }
    }
  ]);

  const builtinMap = new Map(BUILTIN_SOUNDS.map(function (s) { return [s.id, s]; }));

  function base64ToArrayBuffer(b64) {
    const binary = window.atob(b64);
    const len = binary.length;
    const bytes = new Uint8Array(len);
    for (let i = 0; i < len; i += 1) {
      bytes[i] = binary.charCodeAt(i);
    }
    return bytes.buffer;
  }

  function arrayBufferToBase64(buffer) {
    const bytes = new Uint8Array(buffer);
    const chunkSize = 8192;
    let binary = "";
    for (let i = 0; i < bytes.length; i += chunkSize) {
      const slice = bytes.subarray(i, i + chunkSize);
      binary += String.fromCharCode.apply(null, slice);
    }
    return window.btoa(binary);
  }

  function setVolume(vol) {
    const clamped = Math.max(0, Math.min(1, Number(vol)));
    if (!Number.isNaN(clamped)) {
      currentVolume = clamped;
    }
    if (audioCtx && masterGain) {
      const now = audioCtx.currentTime;
      masterGain.gain.cancelScheduledValues(now);
      masterGain.gain.setTargetAtTime(isMuted ? 0 : currentVolume, now, 0.015);
    }
  }

  function setMuted(muted) {
    isMuted = Boolean(muted);
    if (audioCtx && masterGain) {
      const now = audioCtx.currentTime;
      masterGain.gain.cancelScheduledValues(now);
      masterGain.gain.setTargetAtTime(isMuted ? 0 : currentVolume, now, 0.01);
    }
  }

  function stopAll() {
    activeHandles.forEach(function (handle) {
      handle.stop();
    });
    activeHandles.clear();
  }

  function playBuiltin(id) {
    const sound = builtinMap.get(id);
    if (!sound) {
      return Promise.resolve(false);
    }
    const env = ensureContext();
    sound.play(env.ctx, env.out);
    return Promise.resolve(true);
  }

  function decodeAudio(arrayBuffer) {
    const env = ensureContext();
    const copy = arrayBuffer.slice(0);
    return env.ctx.decodeAudioData(copy);
  }

  function playCustom(id, base64Data) {
    const env = ensureContext();
    const load = decodedCache.has(id)
      ? Promise.resolve(decodedCache.get(id))
      : decodeAudio(base64ToArrayBuffer(base64Data)).then(function (buf) {
          decodedCache.set(id, buf);
          return buf;
        });

    return load.then(function (audioBuffer) {
      const src = env.ctx.createBufferSource();
      src.buffer = audioBuffer;
      src.connect(env.out);
      src.start(env.ctx.currentTime);
      trackNode(src, Math.ceil(audioBuffer.duration * 1000));
      return true;
    });
  }

  function encodeRenderedBufferToPcm16(renderedBuffer, truncated) {
    const raw = renderedBuffer.getChannelData(0);
    const maxSamples = Math.min(MIX_MAX_SAMPLES, Math.floor(MIX_MAX_BYTES / 2));
    const sampleCount = Math.max(1, Math.min(raw.length, maxSamples));
    const buf = new ArrayBuffer(sampleCount * 2);
    const view = new DataView(buf);
    const fadeLen = truncated ? Math.min(MIX_FADE_OUT_SAMPLES, sampleCount) : 0;

    for (let i = 0; i < sampleCount; i += 1) {
      let s = raw[i];
      if (!Number.isFinite(s)) {
        s = 0;
      }
      if (fadeLen > 0 && i >= sampleCount - fadeLen) {
        s *= (sampleCount - 1 - i) / fadeLen;
      }
      if (s > 1) s = 1;
      else if (s < -1) s = -1;
      const int16 = s < 0 ? Math.round(s * 32768) : Math.round(s * 32767);
      const clamped = Math.max(-32768, Math.min(32767, int16));
      view.setInt16(i * 2, clamped, true);
    }

    const pcm16Base64 = arrayBufferToBase64(buf);
    if (pcm16Base64.length > MIX_MAX_BASE64_LEN) {
      throw new Error("编码后 PCM Base64 超出 700000 字符上限");
    }
    const durationMs = Math.min(
      MIX_MAX_DURATION_MS,
      Math.round((sampleCount / MIX_SAMPLE_RATE) * 1000)
    );
    return {
      pcm16Base64: pcm16Base64,
      sampleRate: MIX_SAMPLE_RATE,
      channels: MIX_CHANNELS,
      durationMs: durationMs,
      bytes: buf.byteLength,
      truncated: Boolean(truncated)
    };
  }

  function renderBuiltinPcm16(id) {
    if (!OfflineAudioCtxCtor) {
      return Promise.reject(new Error("当前环境不支持 OfflineAudioContext"));
    }
    const sound = builtinMap.get(id);
    if (!sound) {
      return Promise.reject(new Error("未知内置音效: " + id));
    }
    const cacheKey = "builtin:" + id;
    if (pcmCache.has(cacheKey)) {
      return Promise.resolve(pcmCache.get(cacheKey));
    }
    const targetMs = Math.min(MIX_MAX_DURATION_MS, Math.max(1, sound.durationMs + MIX_TAIL_PAD_MS));
    const truncated = sound.durationMs > MIX_MAX_DURATION_MS;
    const frameCount = Math.max(
      1,
      Math.min(MIX_MAX_SAMPLES, Math.ceil((targetMs / 1000) * MIX_SAMPLE_RATE))
    );
    const offline = new OfflineAudioCtxCtor(MIX_CHANNELS, frameCount, MIX_SAMPLE_RATE);
    sound.play(offline, offline.destination);
    return offline.startRendering().then(function (rendered) {
      const payload = encodeRenderedBufferToPcm16(rendered, truncated);
      pcmCache.set(cacheKey, payload);
      return payload;
    });
  }

  function renderCustomPcm16(id, base64Data) {
    if (!OfflineAudioCtxCtor) {
      return Promise.reject(new Error("当前环境不支持 OfflineAudioContext"));
    }
    const cacheKey = "custom:" + id;
    if (pcmCache.has(cacheKey)) {
      return Promise.resolve(pcmCache.get(cacheKey));
    }
    const load = decodedCache.has(id)
      ? Promise.resolve(decodedCache.get(id))
      : decodeAudio(base64ToArrayBuffer(base64Data)).then(function (buf) {
          decodedCache.set(id, buf);
          return buf;
        });

    return load.then(function (audioBuffer) {
      const rawDurationMs = Math.ceil(audioBuffer.duration * 1000);
      const truncated = rawDurationMs > MIX_MAX_DURATION_MS;
      const frameCount = Math.max(
        1,
        Math.min(MIX_MAX_SAMPLES, Math.ceil(audioBuffer.duration * MIX_SAMPLE_RATE))
      );
      const offline = new OfflineAudioCtxCtor(MIX_CHANNELS, frameCount, MIX_SAMPLE_RATE);
      const src = offline.createBufferSource();
      src.buffer = audioBuffer;
      src.connect(offline.destination);
      src.start(0);
      return offline.startRendering().then(function (rendered) {
        const payload = encodeRenderedBufferToPcm16(rendered, truncated);
        pcmCache.set(cacheKey, payload);
        return payload;
      });
    });
  }

  function evictCustom(id) {
    decodedCache.delete(id);
    pcmCache.delete("custom:" + id);
  }

  window.SoundboardAudio = Object.freeze({
    BUILTIN_SOUNDS: BUILTIN_SOUNDS,
    MIX_LIMITS: Object.freeze({
      sampleRate: MIX_SAMPLE_RATE,
      channels: MIX_CHANNELS,
      maxDurationMs: MIX_MAX_DURATION_MS,
      maxSamples: MIX_MAX_SAMPLES,
      maxBytes: MIX_MAX_BYTES,
      maxBase64Len: MIX_MAX_BASE64_LEN
    }),
    isOfflineSupported: function () { return Boolean(OfflineAudioCtxCtor); },
    getBuiltin: function (id) { return builtinMap.get(id) || null; },
    setVolume: setVolume,
    setMuted: setMuted,
    stopAll: stopAll,
    playBuiltin: playBuiltin,
    playCustom: playCustom,
    renderBuiltinPcm16: renderBuiltinPcm16,
    renderCustomPcm16: renderCustomPcm16,
    decodeAudio: decodeAudio,
    evictCustom: evictCustom,
    arrayBufferToBase64: arrayBufferToBase64
  });
})();
