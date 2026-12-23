//! Pure squad toolkit command logic (deterministic PRNG, /roll, /team, /pick, /timer).

const MAX_DICE_COUNT: u32 = 100;
const MAX_DICE_SIDES: u32 = 1_000_000;
const MAX_TEAM_COUNT: usize = 20;
const MAX_ITEMS: usize = 100;
const MAX_TIMER_SECONDS: u32 = 86_400; // 24 hours
const MAX_LABEL_CHARS: usize = 64;

/// Deterministic 64-bit SplitMix PRNG seeded from command input, counter, and KV state.
/// No WASI clock or random source is required.
#[derive(Debug, Clone)]
pub struct Rng {
    state: u64,
}

impl Rng {
    pub fn from_seed(input: &str, counter: u64, salt: u64) -> Self {
        let mut h = 0xcbf2_9ce4_8422_2325_u64;
        for b in input.bytes() {
            h ^= b as u64;
            h = h.wrapping_mul(0x0000_0100_0000_01b3);
        }
        h ^= counter.wrapping_mul(0x9e37_79b9_7f4a_7c15);
        h = h.wrapping_mul(0xbf58_476d_1ce4_e5b9);
        h ^= salt.rotate_left(17);
        Self {
            state: if h == 0 { 0x9e37_79b9_7f4a_7c15 } else { h },
        }
    }

    pub fn next_u64(&mut self) -> u64 {
        self.state = self.state.wrapping_add(0x9e37_79b9_7f4a_7c15);
        let mut z = self.state;
        z = (z ^ (z >> 30)).wrapping_mul(0xbf58_476d_1ce4_e5b9);
        z = (z ^ (z >> 27)).wrapping_mul(0x94d0_49bb_1331_11eb);
        z ^ (z >> 31)
    }

    /// Returns a uniform-ish integer in `0..bound` (assumes `bound > 0`).
    pub fn gen_range(&mut self, bound: u64) -> u64 {
        debug_assert!(bound > 0);
        if bound == 1 {
            return 0;
        }
        // Rejection sampling to avoid modulo bias.
        let threshold = (0u64.wrapping_sub(bound)) % bound;
        loop {
            let r = self.next_u64();
            if r >= threshold {
                return r % bound;
            }
        }
    }

    pub fn shuffle<T>(&mut self, items: &mut [T]) {
        if items.len() < 2 {
            return;
        }
        for i in (1..items.len()).rev() {
            let j = self.gen_range((i + 1) as u64) as usize;
            items.swap(i, j);
        }
    }
}

/// Result of executing a squad command.
#[derive(Debug, Clone, PartialEq, Eq)]
pub struct CommandOutput {
    pub reply: String,
    pub timer_record: Option<String>,
}

/// Parses a chat line into `(command, args)` if it starts with a supported `/cmd`.
pub fn parse_command(content: &str) -> Option<(String, &str)> {
    let trimmed = content.trim();
    if !trimmed.starts_with('/') {
        return None;
    }
    let (head, rest) = match trimmed.find(char::is_whitespace) {
        Some(idx) => (&trimmed[..idx], trimmed[idx..].trim()),
        None => (trimmed, ""),
    };
    let lower = head.to_ascii_lowercase();
    match lower.as_str() {
        "/roll" | "/team" | "/pick" | "/timer" => Some((lower, rest)),
        _ => None,
    }
}

/// Dispatches a parsed command (`/roll`, `/team`, `/pick`, `/timer`).
/// Returns `None` if `content` is not one of the supported commands.
pub fn handle_command(content: &str, counter: u64, salt: u64) -> Option<CommandOutput> {
    let (cmd, args) = parse_command(content)?;
    let mut rng = Rng::from_seed(content.trim(), counter, salt);
    let out = match cmd.as_str() {
        "/roll" => CommandOutput {
            reply: cmd_roll(args, &mut rng),
            timer_record: None,
        },
        "/team" => CommandOutput {
            reply: cmd_team(args, &mut rng),
            timer_record: None,
        },
        "/pick" => CommandOutput {
            reply: cmd_pick(args, &mut rng),
            timer_record: None,
        },
        "/timer" => cmd_timer(args),
        _ => return None,
    };
    Some(out)
}

/// Parses `NdM`, `dM`, `M`, or empty (defaults to `1d100`).
pub fn parse_dice_expr(raw: &str) -> Result<(u32, u32), &'static str> {
    let expr = raw.trim();
    if expr.is_empty() {
        return Ok((1, 100));
    }
    let lower = expr.to_ascii_lowercase();
    if let Some((n_str, m_str)) = lower.split_once('d') {
        if m_str.contains('d') {
            return Err("Usage: /roll [NdM|M] (e.g. /roll, /roll 20, /roll 3d6)");
        }
        let count: u32 = if n_str.is_empty() {
            1
        } else {
            n_str
                .parse()
                .map_err(|_| "Dice count must be a positive integer (1..=100).")?
        };
        let sides: u32 = m_str
            .parse()
            .map_err(|_| "Dice sides must be a positive integer (1..=1000000).")?;
        if count == 0 || count > MAX_DICE_COUNT {
            return Err("Dice count must be between 1 and 100.");
        }
        if sides == 0 || sides > MAX_DICE_SIDES {
            return Err("Dice sides must be between 1 and 1000000.");
        }
        Ok((count, sides))
    } else {
        let sides: u32 = lower
            .parse()
            .map_err(|_| "Usage: /roll [NdM|M] (e.g. /roll, /roll 20, /roll 3d6)")?;
        if sides == 0 || sides > MAX_DICE_SIDES {
            return Err("Dice sides must be between 1 and 1000000.");
        }
        Ok((1, sides))
    }
}

pub fn cmd_roll(args: &str, rng: &mut Rng) -> String {
    let (count, sides) = match parse_dice_expr(args) {
        Ok(pair) => pair,
        Err(msg) => return msg.to_string(),
    };
    if count == 1 {
        let val = rng.gen_range(sides as u64) as u32 + 1;
        return format!("🎲 Roll 1d{sides}: {val}");
    }
    let mut total: u64 = 0;
    let mut parts = Vec::with_capacity(count as usize);
    for _ in 0..count {
        let val = rng.gen_range(sides as u64) as u32 + 1;
        total += val as u64;
        parts.push(val.to_string());
    }
    format!("🎲 Roll {count}d{sides}: [{}] = {total}", parts.join(", "))
}

pub fn split_tokens(args: &str) -> Vec<&str> {
    args.split_whitespace()
        .map(|s| s.trim_matches(','))
        .filter(|s| !s.is_empty())
        .collect()
}

pub fn cmd_team(args: &str, rng: &mut Rng) -> String {
    let tokens = split_tokens(args);
    if tokens.is_empty() {
        return "Usage: /team <k> <name1> <name2> ... (e.g. /team 2 Alice Bob Carol Dave)".to_string();
    }
    let k: usize = match tokens[0].parse() {
        Ok(v) => v,
        Err(_) => {
            return "Usage: /team <k> <name1> <name2> ... (k must be a team count >= 2)".to_string()
        }
    };
    let mut members: Vec<&str> = tokens[1..].to_vec();
    if k < 2 || k > MAX_TEAM_COUNT {
        return format!("Team count k must be between 2 and {MAX_TEAM_COUNT}.");
    }
    if members.len() < k {
        return format!(
            "Need at least {k} members to form {k} teams (got {}).",
            members.len()
        );
    }
    if members.len() > MAX_ITEMS {
        return format!("Too many members (max {MAX_ITEMS}).");
    }
    rng.shuffle(&mut members);
    let mut teams: Vec<Vec<&str>> = vec![Vec::new(); k];
    for (idx, member) in members.into_iter().enumerate() {
        teams[idx % k].push(member);
    }
    let formatted: Vec<String> = teams
        .into_iter()
        .enumerate()
        .map(|(i, t)| format!("Team {}: {}", i + 1, t.join(", ")))
        .collect();
    format!("👥 Teams ({k}): {}", formatted.join(" | "))
}

pub fn cmd_pick(args: &str, rng: &mut Rng) -> String {
    let options = split_tokens(args);
    if options.is_empty() {
        return "Usage: /pick <opt1> <opt2> ... (e.g. /pick Dust2 Mirage Inferno)".to_string();
    }
    if options.len() > MAX_ITEMS {
        return format!("Too many options (max {MAX_ITEMS}).");
    }
    let idx = rng.gen_range(options.len() as u64) as usize;
    let choice = options[idx];
    format!("🎯 Pick: {choice} (from {} options)", options.len())
}

pub fn format_duration(seconds: u32) -> String {
    let h = seconds / 3600;
    let m = (seconds % 3600) / 60;
    let s = seconds % 60;
    match (h, m, s) {
        (0, 0, s) => format!("{s}s"),
        (0, m, 0) => format!("{m}m"),
        (0, m, s) => format!("{m}m {s}s"),
        (h, 0, 0) => format!("{h}h"),
        (h, m, 0) => format!("{h}h {m}m"),
        (h, m, s) => format!("{h}h {m}m {s}s"),
    }
}

pub fn cmd_timer(args: &str) -> CommandOutput {
    let trimmed = args.trim();
    if trimmed.is_empty() {
        return CommandOutput {
            reply: "Usage: /timer <seconds> [label] (1..=86400)".to_string(),
            timer_record: None,
        };
    }
    let (sec_str, label_raw) = match trimmed.find(char::is_whitespace) {
        Some(idx) => (&trimmed[..idx], trimmed[idx..].trim()),
        None => (trimmed, ""),
    };
    let seconds: u32 = match sec_str.parse() {
        Ok(v) if (1..=MAX_TIMER_SECONDS).contains(&v) => v,
        _ => {
            return CommandOutput {
                reply: format!("Timer seconds must be between 1 and {MAX_TIMER_SECONDS}."),
                timer_record: None,
            }
        }
    };
    let dur = format_duration(seconds);
    let label: String = label_raw
        .replace(['\r', '\n'], " ")
        .chars()
        .take(MAX_LABEL_CHARS)
        .collect();
    if label.is_empty() {
        let rec = dur.clone();
        CommandOutput {
            reply: format!("⏱ Timer set: {dur} (countdown recorded)"),
            timer_record: Some(rec),
        }
    } else {
        let rec = format!("{dur}: {label}");
        CommandOutput {
            reply: format!("⏱ Timer set: {dur} — {label} (countdown recorded)"),
            timer_record: Some(rec),
        }
    }
}

/// Sanitizes a single history entry into one bounded line suitable for KV storage and UI display.
pub fn sanitize_line(s: &str, max_chars: usize) -> String {
    s.replace(['\r', '\n'], " ")
        .trim()
        .chars()
        .take(max_chars)
        .collect()
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn parse_command_filters_supported_commands() {
        assert_eq!(parse_command("/roll 2d6"), Some(("/roll".into(), "2d6")));
        assert_eq!(parse_command("  /TEAM 2 A B "), Some(("/team".into(), "2 A B")));
        assert_eq!(parse_command("/pick"), Some(("/pick".into(), "")));
        assert_eq!(parse_command("/timer 90 Break"), Some(("/timer".into(), "90 Break")));
        assert_eq!(parse_command("hello /roll"), None);
        assert_eq!(parse_command("/unknown foo"), None);
        assert_eq!(parse_command(""), None);
    }

    #[test]
    fn roll_default_and_expressions() {
        assert_eq!(parse_dice_expr(""), Ok((1, 100)));
        assert_eq!(parse_dice_expr("20"), Ok((1, 20)));
        assert_eq!(parse_dice_expr("d6"), Ok((1, 6)));
        assert_eq!(parse_dice_expr("3D6"), Ok((3, 6)));
        assert!(parse_dice_expr("0d6").is_err());
        assert!(parse_dice_expr("101d6").is_err());
        assert!(parse_dice_expr("1d0").is_err());
        assert!(parse_dice_expr("2d6d4").is_err());
        assert!(parse_dice_expr("abc").is_err());

        let r1 = handle_command("/roll", 1, 7).unwrap().reply;
        assert!(r1.starts_with("🎲 Roll 1d100: "));
        let val: u32 = r1.split(": ").nth(1).unwrap().parse().unwrap();
        assert!((1..=100).contains(&val));

        let r2 = handle_command("/roll 3d6", 2, 7).unwrap().reply;
        assert!(r2.starts_with("🎲 Roll 3d6: ["));
        assert!(r2.contains("] = "));
    }

    #[test]
    fn roll_changes_with_counter_and_is_deterministic() {
        let a = handle_command("/roll 100", 1, 9).unwrap().reply;
        let b = handle_command("/roll 100", 1, 9).unwrap().reply;
        let c = handle_command("/roll 100", 2, 9).unwrap().reply;
        assert_eq!(a, b);
        assert_ne!(a, c);
    }

    #[test]
    fn team_splits_balanced_and_preserves_members() {
        let out = handle_command("/team 2 Alice Bob Carol Dave Eve", 10, 3)
            .unwrap()
            .reply;
        assert!(out.starts_with("👥 Teams (2): Team 1: "));
        assert!(out.contains(" | Team 2: "));
        for name in ["Alice", "Bob", "Carol", "Dave", "Eve"] {
            assert!(out.contains(name), "missing {name} in {out}");
        }
        let body = out.strip_prefix("👥 Teams (2): ").unwrap();
        let mut parts = body.split(" | ");
        let t1 = parts.next().unwrap().strip_prefix("Team 1: ").unwrap();
        let t2 = parts.next().unwrap().strip_prefix("Team 2: ").unwrap();
        let c1 = t1.split(", ").count();
        let c2 = t2.split(", ").count();
        assert!((c1 as isize - c2 as isize).abs() <= 1);
    }

    #[test]
    fn team_handles_comma_lists_and_validation() {
        let ok = handle_command("/team 2 A, B, C, D", 1, 0).unwrap().reply;
        assert!(ok.starts_with("👥 Teams (2): "));
        assert!(handle_command("/team 1 A B", 1, 0).unwrap().reply.contains("between 2 and 20"));
        assert!(handle_command("/team 3 A B", 1, 0).unwrap().reply.contains("at least 3"));
    }

    #[test]
    fn pick_selects_one_option() {
        let opts = ["Dust2", "Mirage", "Inferno", "Nuke"];
        let out = handle_command("/pick Dust2 Mirage Inferno Nuke", 4, 1)
            .unwrap()
            .reply;
        assert!(out.starts_with("🎯 Pick: "));
        assert!(out.ends_with("(from 4 options)"));
        assert!(opts.iter().any(|o| out.contains(o)));
        assert!(handle_command("/pick", 1, 1).unwrap().reply.contains("Usage:"));
    }

    #[test]
    fn timer_records_and_formats_duration() {
        let out = handle_command("/timer 90 Next Match", 1, 0).unwrap();
        assert_eq!(out.reply, "⏱ Timer set: 1m 30s — Next Match (countdown recorded)");
        assert_eq!(out.timer_record.as_deref(), Some("1m 30s: Next Match"));

        let out2 = handle_command("/timer 60", 1, 0).unwrap();
        assert_eq!(out2.reply, "⏱ Timer set: 1m (countdown recorded)");
        assert_eq!(out2.timer_record.as_deref(), Some("1m"));

        assert_eq!(format_duration(3661), "1h 1m 1s");
        assert!(handle_command("/timer 0", 1, 0).unwrap().timer_record.is_none());
        assert!(handle_command("/timer 99999", 1, 0).unwrap().timer_record.is_none());
    }
}
