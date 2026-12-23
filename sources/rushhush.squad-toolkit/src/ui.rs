//! Declarative UI JSON builders matching `rushhush-core::plugin_ui::UiNode`.

use crate::json::push_json_string;

pub const SLOT_WORKSPACE_TAB: &str = "WorkspaceCustomTab";
pub const SLOT_SETTINGS_PANEL: &str = "SettingsPluginPanel";

/// Snapshot of plugin state rendered into declarative UI slots.
#[derive(Debug, Clone)]
pub struct UiState<'a> {
    pub last_result: &'a str,
    pub last_timer: &'a str,
    pub preset_roll: &'a str,
    pub preset_pick: &'a str,
    pub preset_team: &'a str,
    pub preset_timer: &'a str,
    pub history: &'a [String],
}

fn push_text(out: &mut String, text: &str, tone: &str) {
    out.push_str("{\"type\":\"text\",\"text\":");
    push_json_string(out, text);
    out.push_str(",\"tone\":");
    push_json_string(out, tone);
    out.push('}');
}

fn push_badge(out: &mut String, text: &str, tone: &str) {
    out.push_str("{\"type\":\"badge\",\"text\":");
    push_json_string(out, text);
    out.push_str(",\"tone\":");
    push_json_string(out, tone);
    out.push('}');
}

fn push_button(out: &mut String, id: &str, label: &str, style: &str) {
    out.push_str("{\"type\":\"button\",\"id\":");
    push_json_string(out, id);
    out.push_str(",\"label\":");
    push_json_string(out, label);
    out.push_str(",\"style\":");
    push_json_string(out, style);
    out.push('}');
}

fn push_text_input(out: &mut String, id: &str, label: &str, placeholder: &str, value: &str) {
    out.push_str("{\"type\":\"textInput\",\"id\":");
    push_json_string(out, id);
    out.push_str(",\"label\":");
    push_json_string(out, label);
    out.push_str(",\"placeholder\":");
    push_json_string(out, placeholder);
    out.push_str(",\"value\":");
    push_json_string(out, value);
    out.push('}');
}

/// Builds the full `WorkspaceCustomTab` declarative UI spec JSON (`Vec<UiNode>`).
pub fn build_workspace_tab(state: &UiState<'_>) -> String {
    let mut out = String::with_capacity(2048);
    out.push_str("[{\"type\":\"column\",\"gap\":12,\"children\":[");

    // Quick Actions Card
    out.push_str("{\"type\":\"card\",\"title\":\"Squad Toolkit\",\"children\":[");
    out.push_str("{\"type\":\"row\",\"gap\":8,\"children\":[");
    push_button(&mut out, "roll_d100", "Roll d100", "primary");
    out.push(',');
    push_button(&mut out, "roll_d6", "Roll d6", "secondary");
    out.push(',');
    push_button(&mut out, "random_pick", "Random Pick", "secondary");
    out.push(',');
    push_button(&mut out, "clear_history", "Clear History", "danger");
    out.push_str("]},");
    let status = if state.last_result.is_empty() {
        "Ready — use quick actions or chat commands (/roll, /team, /pick, /timer)."
    } else {
        state.last_result
    };
    push_text(&mut out, status, "primary");
    if !state.last_timer.is_empty() {
        out.push(',');
        let timer_line = format!("Latest timer: {}", state.last_timer);
        push_badge(&mut out, &timer_line, "warning");
    }
    out.push_str("]},");

    // Presets Card
    out.push_str("{\"type\":\"card\",\"title\":\"Presets\",\"children\":[");
    out.push_str("{\"type\":\"row\",\"gap\":8,\"children\":[");
    push_text_input(&mut out, "input_roll_preset", "Dice", "e.g. 3d6", state.preset_roll);
    out.push(',');
    push_button(&mut out, "roll_custom", "Roll Preset", "secondary");
    out.push_str("]},");
    out.push_str("{\"type\":\"row\",\"gap\":8,\"children\":[");
    push_text_input(
        &mut out,
        "input_pick_preset",
        "Pick options",
        "A B C",
        state.preset_pick,
    );
    out.push(',');
    push_button(&mut out, "pick_custom", "Pick Preset", "secondary");
    out.push_str("]},");
    out.push_str("{\"type\":\"row\",\"gap\":8,\"children\":[");
    push_text_input(
        &mut out,
        "input_team_preset",
        "Team (<k> names...)",
        "2 Alice Bob Carol Dave",
        state.preset_team,
    );
    out.push(',');
    push_button(&mut out, "split_team", "Split Teams", "secondary");
    out.push_str("]},");
    out.push_str("{\"type\":\"row\",\"gap\":8,\"children\":[");
    push_text_input(
        &mut out,
        "input_timer_preset",
        "Timer (<sec> [label])",
        "60 Break",
        state.preset_timer,
    );
    out.push(',');
    push_button(&mut out, "start_timer", "Record Timer", "secondary");
    out.push_str("]}]},");

    // Recent History Card (max 20 items)
    let title = format!("Recent History ({}/20)", state.history.len());
    out.push_str("{\"type\":\"card\",\"title\":");
    push_json_string(&mut out, &title);
    out.push_str(",\"children\":[");
    if state.history.is_empty() {
        push_text(&mut out, "No history yet.", "muted");
    } else {
        for (i, item) in state.history.iter().enumerate() {
            if i > 0 {
                out.push(',');
            }
            push_text(&mut out, item, "secondary");
        }
    }
    out.push_str("]}]}]");
    out
}

/// Builds the compact `SettingsPluginPanel` declarative UI spec JSON (`Vec<UiNode>`).
pub fn build_settings_panel(state: &UiState<'_>) -> String {
    let mut out = String::with_capacity(1024);
    out.push_str("[{\"type\":\"card\",\"title\":\"Squad Toolkit\",\"children\":[");
    push_text(
        &mut out,
        "Chat commands: /roll [NdM|M], /team <k> <names...>, /pick <opts...>, /timer <sec> [label]",
        "secondary",
    );
    out.push(',');
    out.push_str("{\"type\":\"row\",\"gap\":8,\"children\":[");
    push_button(&mut out, "roll_d100", "Roll d100", "primary");
    out.push(',');
    push_button(&mut out, "roll_d6", "Roll d6", "secondary");
    out.push(',');
    push_button(&mut out, "random_pick", "Random Pick", "secondary");
    out.push(',');
    push_button(&mut out, "clear_history", "Clear History", "danger");
    out.push_str("]},");
    let count_badge = format!("Saved history: {}/20", state.history.len());
    push_badge(&mut out, &count_badge, "primary");
    if !state.last_result.is_empty() {
        out.push(',');
        push_text(&mut out, state.last_result, "muted");
    }
    out.push_str("]}]");
    out
}
