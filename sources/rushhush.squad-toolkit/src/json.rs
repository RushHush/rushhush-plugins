//! Minimal zero-dependency JSON helpers for RushHush Wasm ABI v1 payloads.

/// Appends `s` as a quoted JSON string literal to `out`.
pub fn push_json_string(out: &mut String, s: &str) {
    out.push('"');
    for ch in s.chars() {
        match ch {
            '"' => out.push_str("\\\""),
            '\\' => out.push_str("\\\\"),
            '\u{08}' => out.push_str("\\b"),
            '\u{0C}' => out.push_str("\\f"),
            '\n' => out.push_str("\\n"),
            '\r' => out.push_str("\\r"),
            '\t' => out.push_str("\\t"),
            c if (c as u32) < 0x20 => {
                let code = c as u32;
                let hex = b"0123456789abcdef";
                out.push_str("\\u00");
                out.push(hex[((code >> 4) & 0xf) as usize] as char);
                out.push(hex[(code & 0xf) as usize] as char);
            }
            c => out.push(c),
        }
    }
    out.push('"');
}

/// Extracts a top-level field's string value from a JSON object.
///
/// Handles escapes including `\uXXXX` and UTF-16 surrogate pairs.
/// Non-string primitive values (number/bool) are ignored unless `extract_scalar_field` is used.
pub fn extract_string_field(json: &str, target_key: &str) -> Option<String> {
    extract_field(json, target_key, false)
}

/// Extracts a top-level field as a string, converting JSON numbers/booleans to text if needed.
pub fn extract_scalar_field(json: &str, target_key: &str) -> Option<String> {
    extract_field(json, target_key, true)
}

fn extract_field(json: &str, target_key: &str, allow_scalar: bool) -> Option<String> {
    let bytes = json.as_bytes();
    let mut i = skip_ws(bytes, 0);
    if i >= bytes.len() || bytes[i] != b'{' {
        return None;
    }
    i += 1;

    loop {
        i = skip_ws(bytes, i);
        if i >= bytes.len() || bytes[i] == b'}' {
            return None;
        }
        if bytes[i] == b',' {
            i += 1;
            continue;
        }
        let (key, next) = parse_json_string(json, i)?;
        i = skip_ws(bytes, next);
        if i >= bytes.len() || bytes[i] != b':' {
            return None;
        }
        i = skip_ws(bytes, i + 1);
        if key == target_key {
            if i >= bytes.len() {
                return None;
            }
            if bytes[i] == b'"' {
                let (val, _) = parse_json_string(json, i)?;
                return Some(val);
            }
            if allow_scalar {
                let end = find_value_end(bytes, i)?;
                let raw = json[i..end].trim();
                return match raw {
                    "null" => None,
                    _ if !raw.starts_with('{') && !raw.starts_with('[') => Some(raw.to_string()),
                    _ => None,
                };
            }
            return None;
        }
        i = find_value_end(bytes, i)?;
    }
}

fn skip_ws(bytes: &[u8], mut i: usize) -> usize {
    while i < bytes.len() && matches!(bytes[i], b' ' | b'\t' | b'\r' | b'\n') {
        i += 1;
    }
    i
}

fn parse_hex4(bytes: &[u8], start: usize) -> Option<u16> {
    if start + 4 > bytes.len() {
        return None;
    }
    let mut val = 0u16;
    for &b in &bytes[start..start + 4] {
        let d = match b {
            b'0'..=b'9' => (b - b'0') as u16,
            b'a'..=b'f' => (b - b'a' + 10) as u16,
            b'A'..=b'F' => (b - b'A' + 10) as u16,
            _ => return None,
        };
        val = (val << 4) | d;
    }
    Some(val)
}

fn parse_json_string(s: &str, start: usize) -> Option<(String, usize)> {
    let bytes = s.as_bytes();
    if start >= bytes.len() || bytes[start] != b'"' {
        return None;
    }
    let mut out = String::new();
    let mut i = start + 1;
    let mut chunk_start = i;

    while i < bytes.len() {
        match bytes[i] {
            b'"' => {
                out.push_str(&s[chunk_start..i]);
                return Some((out, i + 1));
            }
            b'\\' => {
                out.push_str(&s[chunk_start..i]);
                i += 1;
                if i >= bytes.len() {
                    return None;
                }
                match bytes[i] {
                    b'"' => out.push('"'),
                    b'\\' => out.push('\\'),
                    b'/' => out.push('/'),
                    b'b' => out.push('\u{08}'),
                    b'f' => out.push('\u{0C}'),
                    b'n' => out.push('\n'),
                    b'r' => out.push('\r'),
                    b't' => out.push('\t'),
                    b'u' => {
                        let code = parse_hex4(bytes, i + 1)?;
                        i += 4;
                        if (0xD800..=0xDBFF).contains(&code) {
                            if i + 6 < bytes.len() && bytes[i + 1] == b'\\' && bytes[i + 2] == b'u' {
                                let low = parse_hex4(bytes, i + 3)?;
                                if (0xDC00..=0xDFFF).contains(&low) {
                                    i += 6;
                                    let combined = 0x10000
                                        + (((code as u32 - 0xD800) << 10)
                                            | (low as u32 - 0xDC00));
                                    if let Some(ch) = char::from_u32(combined) {
                                        out.push(ch);
                                    }
                                } else {
                                    out.push('\u{FFFD}');
                                }
                            } else {
                                out.push('\u{FFFD}');
                            }
                        } else if let Some(ch) = char::from_u32(code as u32) {
                            out.push(ch);
                        } else {
                            out.push('\u{FFFD}');
                        }
                    }
                    _ => return None,
                }
                i += 1;
                chunk_start = i;
            }
            _ => {
                i += 1;
            }
        }
    }
    None
}

fn find_value_end(bytes: &[u8], start: usize) -> Option<usize> {
    if start >= bytes.len() {
        return None;
    }
    match bytes[start] {
        b'"' => skip_string(bytes, start),
        b'{' | b'[' => {
            let mut depth = 0usize;
            let mut i = start;
            while i < bytes.len() {
                match bytes[i] {
                    b'"' => i = skip_string(bytes, i)?,
                    b'{' | b'[' => {
                        depth += 1;
                        i += 1;
                    }
                    b'}' | b']' => {
                        depth = depth.checked_sub(1)?;
                        i += 1;
                        if depth == 0 {
                            return Some(i);
                        }
                    }
                    _ => i += 1,
                }
            }
            None
        }
        _ => {
            let mut i = start;
            while i < bytes.len() && !matches!(bytes[i], b',' | b'}' | b']') {
                i += 1;
            }
            Some(i)
        }
    }
}

fn skip_string(bytes: &[u8], start: usize) -> Option<usize> {
    let mut i = start + 1;
    while i < bytes.len() {
        match bytes[i] {
            b'\\' => i += 2,
            b'"' => return Some(i + 1),
            _ => i += 1,
        }
    }
    None
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn extract_ignores_nested_keys() {
        let input = r#"{"type":"ui.action","value":{"controlId":"fake","nested":"x"},"controlId":"roll_d6","action":"click"}"#;
        assert_eq!(extract_string_field(input, "controlId").as_deref(), Some("roll_d6"));
        assert_eq!(extract_string_field(input, "action").as_deref(), Some("click"));
        assert_eq!(extract_scalar_field(input, "value"), None);
    }

    #[test]
    fn extract_handles_escapes_and_surrogates() {
        let input = r#"{"content":"/pick \"A\" B\\C \n\t\u0041\uD83C\uDFB2"}"#;
        let got = extract_string_field(input, "content").unwrap();
        assert_eq!(got, "/pick \"A\" B\\C \n\tA🎲");
    }

    #[test]
    fn extract_handles_scalar_values() {
        let input = r#"{"controlId":"n","value":42}"#;
        assert_eq!(extract_scalar_field(input, "value").as_deref(), Some("42"));
        let input_null = r#"{"controlId":"n","value":null}"#;
        assert_eq!(extract_scalar_field(input_null, "value"), None);
    }

    #[test]
    fn push_json_string_escapes_control_chars() {
        let mut out = String::new();
        push_json_string(&mut out, "hi\n\"\\ \u{01}\u{1f}");
        assert_eq!(out, r#""hi\n\"\\ \u0001\u001f""#);
    }
}
