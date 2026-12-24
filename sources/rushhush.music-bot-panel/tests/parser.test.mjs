import test from "node:test";
import assert from "node:assert/strict";
import { createRequire } from "node:module";

const require = createRequire(import.meta.url);
const P = require("../ui/parser.js");

test("isMusicBotMessage detects plugin authorId and display name", () => {
  assert.equal(P.isMusicBotMessage({ authorId: "plugin:rushhush.music-bot", authorDisplayName: "Other" }), true);
  assert.equal(P.isMusicBotMessage({ authorId: "u_123", authorDisplayName: "Music Bot" }), true);
  assert.equal(P.isMusicBotMessage({ authorId: "u_123", authorDisplayName: "Alice" }), false);
  assert.equal(P.isMusicBotMessage(null), false);
});

test("parseMusicBotMessage parses full /queue output with tracks", () => {
  const reply = [
    "State: playing | Loop: all",
    "Now playing: intro.opus",
    "Up next:",
    "1. boss-theme.opus",
    "2. victory.flac"
  ].join("\n");

  const res = P.parseMusicBotMessage(reply, P.createEmptyBotState(), "2026-12-24T10:00:00Z");
  assert.equal(res.matched, true);
  assert.equal(res.kind, "queue");
  assert.equal(res.isError, false);
  assert.equal(res.state.state, "playing");
  assert.equal(res.state.loopMode, "all");
  assert.equal(res.state.current, "intro.opus");
  assert.deepEqual(res.state.queue, ["boss-theme.opus", "victory.flac"]);
  assert.equal(res.state.synced, true);
});

test("parseMusicBotMessage parses empty /queue output", () => {
  const prev = {
    state: "playing",
    loopMode: "one",
    current: "old.opus",
    queue: ["a.opus"],
    synced: false,
    lastUpdatedAt: null
  };
  const res = P.parseMusicBotMessage("State: stopped | Loop: off\nQueue is empty.", prev);
  assert.equal(res.matched, true);
  assert.equal(res.state.state, "stopped");
  assert.equal(res.state.loopMode, "off");
  assert.equal(res.state.current, null);
  assert.deepEqual(res.state.queue, []);
});

test("parseMusicBotMessage handles lifecycle replies and errors", () => {
  let s = P.createEmptyBotState();

  s = P.parseMusicBotMessage("Playing: track1.opus", s).state;
  assert.equal(s.state, "playing");
  assert.equal(s.current, "track1.opus");

  s = P.parseMusicBotMessage("Queued (#1): track2.opus", s).state;
  assert.deepEqual(s.queue, ["track2.opus"]);

  s = P.parseMusicBotMessage("Playback paused.", s).state;
  assert.equal(s.state, "paused");

  s = P.parseMusicBotMessage("Playback resumed.", s).state;
  assert.equal(s.state, "playing");

  s = P.parseMusicBotMessage("Loop mode set to one.", s).state;
  assert.equal(s.loopMode, "one");

  s = P.parseMusicBotMessage("Loop mode: all", s).state;
  assert.equal(s.loopMode, "all");

  const errRes = P.parseMusicBotMessage("Error: blocked private IP", s);
  assert.equal(errRes.matched, true);
  assert.equal(errRes.isError, true);
  assert.equal(errRes.errorText, "blocked private IP");
  assert.equal(errRes.state.current, "track1.opus");
  assert.deepEqual(errRes.state.queue, ["track2.opus"]);

  s = P.parseMusicBotMessage("Now playing: track2.opus", errRes.state).state;
  assert.equal(s.current, "track2.opus");
  assert.deepEqual(s.queue, []);

  s = P.parseMusicBotMessage("Skipped: track2.opus", s).state;
  assert.equal(s.current, null);

  s = P.parseMusicBotMessage("Stopped playback and cleared queue.", s).state;
  assert.equal(s.state, "stopped");
  assert.equal(s.current, null);
  assert.deepEqual(s.queue, []);
});

test("hydrateStateFromMessages replays messages chronologically", () => {
  const messages = [
    {
      authorId: "plugin:rushhush.music-bot",
      content: "Playback paused.",
      createdAt: "2026-12-24T10:02:00Z"
    },
    {
      authorId: "u_alice",
      content: "Playing: ignore-me.opus",
      createdAt: "2026-12-24T10:03:00Z"
    },
    {
      authorId: "plugin:rushhush.music-bot",
      content: "Playing: real-track.opus",
      createdAt: "2026-12-24T10:01:00Z"
    },
    {
      authorId: "plugin:rushhush.music-bot",
      content: "Error: ffmpeg missing",
      createdAt: "2026-12-24T10:02:30Z"
    }
  ];

  const { state, lastError } = P.hydrateStateFromMessages(messages);
  assert.equal(state.state, "paused");
  assert.equal(state.current, "real-track.opus");
  assert.equal(lastError, "ffmpeg missing");
});

test("validatePlayInput validates URLs, credentials, newlines, and local paths", () => {
  assert.equal(P.validatePlayInput("").ok, false);
  assert.equal(P.validatePlayInput("https://example.com/a.opus\n/stop").ok, false);
  assert.equal(P.validatePlayInput("ftp://example.com/a.opus").ok, false);
  assert.equal(P.validatePlayInput("https://user:pass@example.com/a.opus").ok, false);

  const okUrl = P.validatePlayInput("https://cdn.example.com/music/my%20song.opus");
  assert.equal(okUrl.ok, true);
  assert.equal(okUrl.isUrl, true);
  assert.equal(okUrl.title, "my song.opus");

  const okLocal = P.validatePlayInput("/opt/music/bgm.opus");
  assert.equal(okLocal.ok, true);
  assert.equal(okLocal.isUrl, false);
  assert.equal(okLocal.title, "bgm.opus");

  const okWin = P.validatePlayInput("C:\\Music\\theme.opus");
  assert.equal(okWin.ok, true);
  assert.equal(okWin.isUrl, false);
  assert.equal(okWin.title, "theme.opus");
});
