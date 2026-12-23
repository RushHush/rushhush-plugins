//! RushHush official cross-platform Wasm plugin: `rushhush.squad-toolkit`.
//!
//! Works identically on `rushhush-server` (`wazero`) and `rushhush-desktop` (`wasmtime`)
//! using RushHush Wasm host ABI v1 (`module "rushhush"`).

pub mod json;
pub mod toolkit;
pub mod ui;

use json::{extract_scalar_field, extract_string_field};
use toolkit::{handle_command, sanitize_line};
use ui::{build_settings_panel, build_workspace_tab, UiState, SLOT_SETTINGS_PANEL, SLOT_WORKSPACE_TAB};

pub const PLUGIN_ID: &str = "rushhush.squad-toolkit";
pub const SELF_AUTHOR_ID: &str = "plugin:rushhush.squad-toolkit";

// Event kinds aligned with RushHush host ABI v1.
pub const EVENT_MESSAGE_CREATED: i32 = 1;
pub const EVENT_CHANNEL: i32 = 2;
pub const EVENT_UI_ACTION: i32 = 4;

// Log levels.
pub const LOG_DEBUG: i32 = 0;
pub const LOG_INFO: i32 = 1;
pub const LOG_WARN: i32 = 2;
pub const LOG_ERROR: i32 = 3;

// KV storage keys.
pub const KV_COUNTER: &str = "counter";
pub const KV_HISTORY: &str = "history";
pub const KV_LAST_RESULT: &str = "last_result";
pub const KV_LAST_TIMER: &str = "last_timer";
pub const KV_PRESET_ROLL: &str = "preset.roll";
pub const KV_PRESET_PICK: &str = "preset.pick";
pub const KV_PRESET_TEAM: &str = "preset.team";
pub const KV_PRESET_TIMER: &str = "preset.timer";

pub const MAX_HISTORY: usize = 20;
const MAX_HISTORY_LINE_CHARS: usize = 220;
const MAX_PRESET_CHARS: usize = 240;

const DEFAULT_PRESET_ROLL: &str = "1d20";
const DEFAULT_PRESET_PICK: &str = "Alpha Beta Gamma";
const DEFAULT_PRESET_TEAM: &str = "2 Alice Bob Carol Dave";
const DEFAULT_PRESET_TIMER: &str = "60 Break";

/// Abstraction over the `"rushhush"` host imports so plugin logic can be unit-tested on host.
pub trait HostOps {
    fn log(&mut self, level: i32, msg: &str);
    fn kv_get(&mut self, key: &str) -> Option<String>;
    fn kv_set(&mut self, key: &str, value: &str) -> i32;
    fn kv_delete(&mut self, key: &str) -> i32;
    fn ui_publish(&mut self, slot: &str, spec_json: &str) -> i32;
    fn ui_clear(&mut self, slot: &str) -> i32;
    fn message_send(&mut self, channel_id: &str, content: &str) -> i32;
}

/// Persistent plugin state synchronized with `storage.kv`.
#[derive(Debug, Clone)]
pub struct SquadToolkit {
    pub counter: u64,
    pub last_result: String,
    pub last_timer: String,
    pub preset_roll: String,
    pub preset_pick: String,
    pub preset_team: String,
    pub preset_timer: String,
    pub history: Vec<String>,
}

impl Default for SquadToolkit {
    fn default() -> Self {
        Self {
            counter: 0,
            last_result: String::new(),
            last_timer: String::new(),
            preset_roll: DEFAULT_PRESET_ROLL.to_string(),
            preset_pick: DEFAULT_PRESET_PICK.to_string(),
            preset_team: DEFAULT_PRESET_TEAM.to_string(),
            preset_timer: DEFAULT_PRESET_TIMER.to_string(),
            history: Vec::new(),
        }
    }
}

impl SquadToolkit {
    pub fn init(&mut self, host: &mut impl HostOps) -> i32 {
        self.load_from_kv(host);
        self.publish_ui(host);
        host.log(LOG_INFO, "rushhush.squad-toolkit initialized");
        0
    }

    pub fn shutdown(&mut self, host: &mut impl HostOps) {
        let _ = host.ui_clear("");
    }

    pub fn on_event(&mut self, host: &mut impl HostOps, kind: i32, payload: &str) -> i32 {
        match kind {
            EVENT_MESSAGE_CREATED => self.on_message_created(host, payload),
            EVENT_UI_ACTION => self.on_ui_action(host, payload),
            EVENT_CHANNEL => 0,
            _ => 0,
        }
    }

    fn on_message_created(&mut self, host: &mut impl HostOps, payload: &str) -> i32 {
        let author_id = extract_string_field(payload, "authorId").unwrap_or_default();
        if author_id == SELF_AUTHOR_ID || author_id.starts_with("plugin:") {
            return 0;
        }
        let channel_id = match extract_string_field(payload, "channelId") {
            Some(c) if !c.is_empty() => c,
            _ => return 0,
        };
        let content = match extract_string_field(payload, "content") {
            Some(c) if !c.trim().is_empty() => c,
            _ => return 0,
        };

        // Mix messageId / authorId hash into salt so consecutive identical inputs still vary.
        let msg_id = extract_string_field(payload, "messageId").unwrap_or_default();
        let salt = fnv1a_pair(&msg_id, &author_id);

        let Some(out) = handle_command(&content, self.counter.wrapping_add(1), salt) else {
            return 0;
        };

        self.counter = self.counter.wrapping_add(1);
        self.record_result(host, &out.reply, out.timer_record.as_deref());
        let rc = host.message_send(&channel_id, &out.reply);
        if rc != 0 {
            host.log(LOG_WARN, &format!("message_send failed with code {rc}"));
        }
        self.publish_ui(host);
        0
    }

    pub fn on_ui_action(&mut self, host: &mut impl HostOps, payload: &str) -> i32 {
        let control_id = match extract_string_field(payload, "controlId") {
            Some(id) if !id.is_empty() => id,
            _ => return 0,
        };
        let value = extract_scalar_field(payload, "value").unwrap_or_default();
        let salt = fnv1a_pair(&control_id, &value);

        match control_id.as_str() {
            "roll_d100" => self.exec_ui_command(host, "/roll 1d100", salt),
            "roll_d6" => self.exec_ui_command(host, "/roll 1d6", salt),
            "roll_custom" => {
                let expr = if self.preset_roll.trim().is_empty() {
                    DEFAULT_PRESET_ROLL
                } else {
                    self.preset_roll.trim()
                };
                let cmd = format!("/roll {expr}");
                self.exec_ui_command(host, &cmd, salt);
            }
            "random_pick" | "pick_custom" => {
                let opts = if self.preset_pick.trim().is_empty() {
                    DEFAULT_PRESET_PICK
                } else {
                    self.preset_pick.trim()
                };
                let cmd = format!("/pick {opts}");
                self.exec_ui_command(host, &cmd, salt);
            }
            "split_team" => {
                let spec = if self.preset_team.trim().is_empty() {
                    DEFAULT_PRESET_TEAM
                } else {
                    self.preset_team.trim()
                };
                let cmd = format!("/team {spec}");
                self.exec_ui_command(host, &cmd, salt);
            }
            "start_timer" => {
                let spec = if self.preset_timer.trim().is_empty() {
                    DEFAULT_PRESET_TIMER
                } else {
                    self.preset_timer.trim()
                };
                let cmd = format!("/timer {spec}");
                self.exec_ui_command(host, &cmd, salt);
            }
            "input_roll_preset" => {
                self.preset_roll = sanitize_line(&value, MAX_PRESET_CHARS);
                let _ = host.kv_set(KV_PRESET_ROLL, &self.preset_roll);
            }
            "input_pick_preset" => {
                self.preset_pick = sanitize_line(&value, MAX_PRESET_CHARS);
                let _ = host.kv_set(KV_PRESET_PICK, &self.preset_pick);
            }
            "input_team_preset" => {
                self.preset_team = sanitize_line(&value, MAX_PRESET_CHARS);
                let _ = host.kv_set(KV_PRESET_TEAM, &self.preset_team);
            }
            "input_timer_preset" => {
                self.preset_timer = sanitize_line(&value, MAX_PRESET_CHARS);
                let _ = host.kv_set(KV_PRESET_TIMER, &self.preset_timer);
            }
            "clear_history" => {
                self.history.clear();
                self.last_result.clear();
                let _ = host.kv_delete(KV_HISTORY);
                let _ = host.kv_delete(KV_LAST_RESULT);
            }
            _ => return 0,
        }

        self.publish_ui(host);
        0
    }

    fn exec_ui_command(&mut self, host: &mut impl HostOps, cmd: &str, salt: u64) {
        self.counter = self.counter.wrapping_add(1);
        if let Some(out) = handle_command(cmd, self.counter, salt) {
            self.record_result(host, &out.reply, out.timer_record.as_deref());
        }
    }

    fn record_result(&mut self, host: &mut impl HostOps, reply: &str, timer_record: Option<&str>) {
        let entry = sanitize_line(reply, MAX_HISTORY_LINE_CHARS);
        self.last_result = entry.clone();
        self.history.insert(0, entry);
        if self.history.len() > MAX_HISTORY {
            self.history.truncate(MAX_HISTORY);
        }
        let _ = host.kv_set(KV_COUNTER, &self.counter.to_string());
        let _ = host.kv_set(KV_LAST_RESULT, &self.last_result);
        let serialized = self.history.join("\n");
        let _ = host.kv_set(KV_HISTORY, &serialized);
        if let Some(timer) = timer_record {
            self.last_timer = sanitize_line(timer, MAX_HISTORY_LINE_CHARS);
            let _ = host.kv_set(KV_LAST_TIMER, &self.last_timer);
        }
    }

    fn load_from_kv(&mut self, host: &mut impl HostOps) {
        if let Some(v) = host.kv_get(KV_COUNTER) {
            if let Ok(n) = v.trim().parse::<u64>() {
                self.counter = n;
            }
        }
        if let Some(v) = host.kv_get(KV_LAST_RESULT) {
            self.last_result = sanitize_line(&v, MAX_HISTORY_LINE_CHARS);
        }
        if let Some(v) = host.kv_get(KV_LAST_TIMER) {
            self.last_timer = sanitize_line(&v, MAX_HISTORY_LINE_CHARS);
        }
        if let Some(v) = host.kv_get(KV_PRESET_ROLL) {
            let s = sanitize_line(&v, MAX_PRESET_CHARS);
            if !s.is_empty() {
                self.preset_roll = s;
            }
        }
        if let Some(v) = host.kv_get(KV_PRESET_PICK) {
            let s = sanitize_line(&v, MAX_PRESET_CHARS);
            if !s.is_empty() {
                self.preset_pick = s;
            }
        }
        if let Some(v) = host.kv_get(KV_PRESET_TEAM) {
            let s = sanitize_line(&v, MAX_PRESET_CHARS);
            if !s.is_empty() {
                self.preset_team = s;
            }
        }
        if let Some(v) = host.kv_get(KV_PRESET_TIMER) {
            let s = sanitize_line(&v, MAX_PRESET_CHARS);
            if !s.is_empty() {
                self.preset_timer = s;
            }
        }
        if let Some(v) = host.kv_get(KV_HISTORY) {
            self.history = v
                .lines()
                .map(|l| sanitize_line(l, MAX_HISTORY_LINE_CHARS))
                .filter(|l| !l.is_empty())
                .take(MAX_HISTORY)
                .collect();
        }
    }

    pub fn publish_ui(&self, host: &mut impl HostOps) {
        let state = UiState {
            last_result: &self.last_result,
            last_timer: &self.last_timer,
            preset_roll: &self.preset_roll,
            preset_pick: &self.preset_pick,
            preset_team: &self.preset_team,
            preset_timer: &self.preset_timer,
            history: &self.history,
        };
        let tab_json = build_workspace_tab(&state);
        let _ = host.ui_publish(SLOT_WORKSPACE_TAB, &tab_json);
        let panel_json = build_settings_panel(&state);
        let _ = host.ui_publish(SLOT_SETTINGS_PANEL, &panel_json);
    }
}

fn fnv1a_pair(a: &str, b: &str) -> u64 {
    let mut h = 0xcbf2_9ce4_8422_2325_u64;
    for byte in a.bytes().chain(std::iter::once(0xff)).chain(b.bytes()) {
        h ^= byte as u64;
        h = h.wrapping_mul(0x0000_0100_0000_01b3);
    }
    h
}

// ---------------------------------------------------------------------------
// Wasm32 guest ABI v1 bindings (`module "rushhush"`)
// ---------------------------------------------------------------------------

#[cfg(target_arch = "wasm32")]
mod wasm_abi {
    use super::*;
    use std::cell::RefCell;

    const MAX_ALLOC_BYTES: usize = 1024 * 1024;
    const KV_INITIAL_BUF: usize = 1024;
    const KV_MAX_VALUE_BYTES: usize = 64 * 1024;

    #[link(wasm_import_module = "rushhush")]
    extern "C" {
        fn log(level: i32, ptr: i32, len: i32);
        fn kv_get(kptr: i32, klen: i32, vptr: i32, vcap: i32) -> i32;
        fn kv_set(kptr: i32, klen: i32, vptr: i32, vlen: i32) -> i32;
        fn kv_delete(kptr: i32, klen: i32) -> i32;
        fn ui_publish(sptr: i32, slen: i32, nptr: i32, nlen: i32) -> i32;
        fn ui_clear(sptr: i32, slen: i32) -> i32;
        fn message_send(cptr: i32, clen: i32, tptr: i32, tlen: i32) -> i32;
    }

    struct WasmHost;

    impl HostOps for WasmHost {
        fn log(&mut self, level: i32, msg: &str) {
            let b = msg.as_bytes();
            unsafe {
                log(level, b.as_ptr() as i32, b.len() as i32);
            }
        }

        fn kv_get(&mut self, key: &str) -> Option<String> {
            let kb = key.as_bytes();
            let mut buf = vec![0u8; KV_INITIAL_BUF];
            let n = unsafe {
                kv_get(
                    kb.as_ptr() as i32,
                    kb.len() as i32,
                    buf.as_mut_ptr() as i32,
                    buf.len() as i32,
                )
            };
            if n < 0 {
                return None;
            }
            let needed = n as usize;
            if needed > KV_MAX_VALUE_BYTES {
                return None;
            }
            if needed > buf.len() {
                buf.resize(needed, 0);
                let n2 = unsafe {
                    kv_get(
                        kb.as_ptr() as i32,
                        kb.len() as i32,
                        buf.as_mut_ptr() as i32,
                        buf.len() as i32,
                    )
                };
                if n2 < 0 || (n2 as usize) > buf.len() {
                    return None;
                }
                buf.truncate(n2 as usize);
            } else {
                buf.truncate(needed);
            }
            String::from_utf8(buf).ok()
        }

        fn kv_set(&mut self, key: &str, value: &str) -> i32 {
            let kb = key.as_bytes();
            let vb = value.as_bytes();
            unsafe {
                kv_set(
                    kb.as_ptr() as i32,
                    kb.len() as i32,
                    vb.as_ptr() as i32,
                    vb.len() as i32,
                )
            }
        }

        fn kv_delete(&mut self, key: &str) -> i32 {
            let kb = key.as_bytes();
            unsafe { kv_delete(kb.as_ptr() as i32, kb.len() as i32) }
        }

        fn ui_publish(&mut self, slot: &str, spec_json: &str) -> i32 {
            let sb = slot.as_bytes();
            let nb = spec_json.as_bytes();
            unsafe {
                ui_publish(
                    sb.as_ptr() as i32,
                    sb.len() as i32,
                    nb.as_ptr() as i32,
                    nb.len() as i32,
                )
            }
        }

        fn ui_clear(&mut self, slot: &str) -> i32 {
            let sb = slot.as_bytes();
            unsafe { ui_clear(sb.as_ptr() as i32, sb.len() as i32) }
        }

        fn message_send(&mut self, channel_id: &str, content: &str) -> i32 {
            let cb = channel_id.as_bytes();
            let tb = content.as_bytes();
            unsafe {
                message_send(
                    cb.as_ptr() as i32,
                    cb.len() as i32,
                    tb.as_ptr() as i32,
                    tb.len() as i32,
                )
            }
        }
    }

    thread_local! {
        static STATE: RefCell<SquadToolkit> = RefCell::new(SquadToolkit::default());
        static SCRATCH: RefCell<Vec<u8>> = const { RefCell::new(Vec::new()) };
    }

    fn read_input(ptr: i32, len: i32) -> Option<String> {
        if len < 0 || (len as usize) > MAX_ALLOC_BYTES {
            return None;
        }
        let slice = unsafe { std::slice::from_raw_parts(ptr as u32 as *const u8, len as usize) };
        std::str::from_utf8(slice).ok().map(|s| s.to_string())
    }

    #[no_mangle]
    pub extern "C" fn rh_alloc(len: i32) -> i32 {
        if len < 0 || (len as usize) > MAX_ALLOC_BYTES {
            return 0;
        }
        let needed = (len as usize).max(1);
        SCRATCH.with(|cell| {
            let mut buf = cell.borrow_mut();
            if buf.len() < needed {
                buf.resize(needed, 0);
            }
            buf.as_mut_ptr() as i32
        })
    }

    #[no_mangle]
    pub extern "C" fn rh_init() -> i32 {
        let mut host = WasmHost;
        STATE.with(|s| s.borrow_mut().init(&mut host))
    }

    #[no_mangle]
    pub extern "C" fn rh_on_event(kind: i32, ptr: i32, len: i32) -> i32 {
        let Some(payload) = read_input(ptr, len) else {
            return -2;
        };
        let mut host = WasmHost;
        STATE.with(|s| s.borrow_mut().on_event(&mut host, kind, &payload))
    }

    #[no_mangle]
    pub extern "C" fn rh_on_ui_action(ptr: i32, len: i32) -> i32 {
        let Some(payload) = read_input(ptr, len) else {
            return -2;
        };
        let mut host = WasmHost;
        STATE.with(|s| s.borrow_mut().on_ui_action(&mut host, &payload))
    }

    #[no_mangle]
    pub extern "C" fn rh_shutdown() {
        let mut host = WasmHost;
        STATE.with(|s| s.borrow_mut().shutdown(&mut host));
    }
}

#[cfg(test)]
mod tests {
    use super::*;
    use std::collections::BTreeMap;

    #[derive(Default)]
    struct MockHost {
        logs: Vec<(i32, String)>,
        kv: BTreeMap<String, String>,
        ui: BTreeMap<String, String>,
        cleared: Vec<String>,
        sent: Vec<(String, String)>,
    }

    impl HostOps for MockHost {
        fn log(&mut self, level: i32, msg: &str) {
            self.logs.push((level, msg.to_string()));
        }
        fn kv_get(&mut self, key: &str) -> Option<String> {
            self.kv.get(key).cloned()
        }
        fn kv_set(&mut self, key: &str, value: &str) -> i32 {
            self.kv.insert(key.to_string(), value.to_string());
            0
        }
        fn kv_delete(&mut self, key: &str) -> i32 {
            if self.kv.remove(key).is_some() { 0 } else { -1 }
        }
        fn ui_publish(&mut self, slot: &str, spec_json: &str) -> i32 {
            self.ui.insert(slot.to_string(), spec_json.to_string());
            0
        }
        fn ui_clear(&mut self, slot: &str) -> i32 {
            self.cleared.push(slot.to_string());
            0
        }
        fn message_send(&mut self, channel_id: &str, content: &str) -> i32 {
            self.sent.push((channel_id.to_string(), content.to_string()));
            0
        }
    }

    #[test]
    fn init_publishes_both_ui_slots_and_restores_kv() {
        let mut host = MockHost::default();
        host.kv.insert(KV_COUNTER.into(), "7".into());
        host.kv.insert(KV_HISTORY.into(), "entry A\nentry B".into());
        host.kv.insert(KV_PRESET_ROLL.into(), "2d10".into());

        let mut plugin = SquadToolkit::default();
        assert_eq!(plugin.init(&mut host), 0);
        assert_eq!(plugin.counter, 7);
        assert_eq!(plugin.history, vec!["entry A", "entry B"]);
        assert_eq!(plugin.preset_roll, "2d10");
        assert!(host.ui.contains_key(SLOT_WORKSPACE_TAB));
        assert!(host.ui.contains_key(SLOT_SETTINGS_PANEL));
    }

    #[test]
    fn message_event_ignores_self_empty_and_non_command() {
        let mut host = MockHost::default();
        let mut plugin = SquadToolkit::default();
        plugin.init(&mut host);

        let self_msg = r#"{"type":"message.created","channelId":"c1","messageId":"m1","authorId":"plugin:rushhush.squad-toolkit","content":"/roll"}"#;
        let other_bot = r#"{"type":"message.created","channelId":"c1","messageId":"m2","authorId":"plugin:other","content":"/roll"}"#;
        let plain = r#"{"type":"message.created","channelId":"c1","messageId":"m3","authorId":"u1","content":"hello"}"#;
        let empty = r#"{"type":"message.created","channelId":"c1","messageId":"m4","authorId":"u1","content":"   "}"#;

        for ev in [self_msg, other_bot, plain, empty] {
            assert_eq!(plugin.on_event(&mut host, EVENT_MESSAGE_CREATED, ev), 0);
        }
        assert!(host.sent.is_empty());
    }

    #[test]
    fn message_event_replies_and_persists_history() {
        let mut host = MockHost::default();
        let mut plugin = SquadToolkit::default();
        plugin.init(&mut host);

        let ev = r#"{"type":"message.created","channelId":"chan-42","messageId":"m9","authorId":"u1","authorName":"Alice","content":"/roll 3d6"}"#;
        assert_eq!(plugin.on_event(&mut host, EVENT_MESSAGE_CREATED, ev), 0);
        assert_eq!(host.sent.len(), 1);
        assert_eq!(host.sent[0].0, "chan-42");
        assert!(host.sent[0].1.starts_with("🎲 Roll 3d6: "));
        assert_eq!(plugin.history.len(), 1);
        assert_eq!(host.kv.get(KV_COUNTER).map(String::as_str), Some("1"));
        assert!(host.kv.contains_key(KV_HISTORY));
    }

    #[test]
    fn ui_actions_history_cap_presets_and_clear() {
        let mut host = MockHost::default();
        let mut plugin = SquadToolkit::default();
        plugin.init(&mut host);

        plugin.on_ui_action(
            &mut host,
            r#"{"slot":"WorkspaceCustomTab","controlId":"input_pick_preset","action":"change","value":"Pizza Ramen Tacos"}"#,
        );
        assert_eq!(plugin.preset_pick, "Pizza Ramen Tacos");
        assert_eq!(
            host.kv.get(KV_PRESET_PICK).map(String::as_str),
            Some("Pizza Ramen Tacos")
        );

        for i in 0..25 {
            let id = if i % 2 == 0 { "roll_d100" } else { "roll_d6" };
            let payload = format!(
                r#"{{"slot":"WorkspaceCustomTab","controlId":"{id}","action":"click","value":null}}"#
            );
            assert_eq!(plugin.on_ui_action(&mut host, &payload), 0);
        }
        assert_eq!(plugin.history.len(), MAX_HISTORY);

        plugin.on_ui_action(
            &mut host,
            r#"{"slot":"WorkspaceCustomTab","controlId":"random_pick","action":"click","value":null}"#,
        );
        assert_eq!(plugin.history.len(), MAX_HISTORY);
        assert!(plugin.last_result.starts_with("🎯 Pick: "));
        assert!(
            plugin.last_result.contains("Pizza")
                || plugin.last_result.contains("Ramen")
                || plugin.last_result.contains("Tacos")
        );

        plugin.on_ui_action(
            &mut host,
            r#"{"slot":"WorkspaceCustomTab","controlId":"clear_history","action":"click","value":null}"#,
        );
        assert!(plugin.history.is_empty());
        assert!(plugin.last_result.is_empty());
        assert!(!host.kv.contains_key(KV_HISTORY));

        plugin.shutdown(&mut host);
        assert_eq!(host.cleared, vec![""]);
    }
}
